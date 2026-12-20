package vcorplink

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/DIYgod/pinky/internal/desktop"
	"github.com/DIYgod/pinky/internal/localops"
	"golang.org/x/net/websocket"
)

func TestDesktopAndLocalOpsOverVcorpLink(t *testing.T) {
	wsDir := t.TempDir()
	ws := localops.Workspace{ID: localops.WorkspaceID(wsDir), Name: "demo", Path: wsDir}
	machineID := "m_0123456789abcdef"
	deskID := DesktopID(machineID)

	p := newGrantPlatform(t)
	var helloDevs []map[string]any
	mux := http.NewServeMux()
	mux.Handle("/api/ext/ws", websocket.Handler(func(conn *websocket.Conn) {
		nonce := "n-desk"
		_ = websocket.JSON.Send(conn, map[string]any{"type": "challenge", "nonce": nonce, "v": 1})
		var m struct {
			Type    string           `json:"type"`
			Devices []map[string]any `json:"devices"`
		}
		if websocket.JSON.Receive(conn, &m) != nil || m.Type != "hello" {
			conn.Close()
			return
		}
		p.mu.Lock()
		p.hellos++
		p.ws = conn
		helloDevs = m.Devices
		p.mu.Unlock()
		_ = websocket.JSON.Send(conn, map[string]any{"type": "welcome", "account": "owner"})
		for {
			var raw string
			if websocket.Message.Receive(conn, &raw) != nil {
				return
			}
			var env map[string]any
			if json.Unmarshal([]byte(raw), &env) != nil {
				continue
			}
			switch env["type"] {
			case "config":
				p.mu.Lock()
				p.configs = append(p.configs, env)
				p.mu.Unlock()
			case "res":
				var r cmdResp
				if json.Unmarshal([]byte(raw), &r) == nil {
					p.mu.Lock()
					ch := p.pending[r.ID]
					delete(p.pending, r.ID)
					p.mu.Unlock()
					if ch != nil {
						ch <- r
					}
				}
			}
		}
	}))
	srv := httptest.NewServer(mux)
	defer srv.Close()

	key, err := NewKey()
	if err != nil {
		t.Fatal(err)
	}
	cfg := &Config{
		Origin:      srv.URL,
		DeviceID:    "pk_test_desktop",
		Account:     "owner",
		Key:         key,
		Name:        "Pinky · DevPC",
		MachineID:   machineID,
		DesktopOK:   true,
		DesktopAuto: true,
		ShellMode:   localops.ModeWorkspace,
		FileMode:    localops.ModeWorkspace,
		Workspaces:  []localops.Workspace{ws},
	}

	deskSvc := desktop.NewService(desktop.Options{
		AutoApprove: func() bool { return true },
		Run: func(_ context.Context, argv []string, _ time.Duration) map[string]any {
			if argv[0] == "list-apps" {
				return map[string]any{"ok": true, "data": map[string]any{"apps": []any{map[string]any{"name": "Notepad.exe"}}}}
			}
			return map[string]any{"ok": true, "data": map[string]any{}}
		},
	})

	link := &Link{
		Cfg:         cfg,
		Desktop:     deskSvc,
		MachineID:   machineID,
		DesktopName: "DevPC 桌面",
		Version:     "1.0.0",
		Platform:    "windows",
	}

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	go link.Run(ctx)

	waitUntil(t, "connected with desktop", func() bool {
		p.mu.Lock()
		defer p.mu.Unlock()
		return p.ws != nil && len(helloDevs) == 1
	})

	p.mu.Lock()
	d0 := helloDevs[0]
	p.mu.Unlock()
	if d0["kind"] != "desktop" || d0["id"] != deskID || d0["machine"] != machineID {
		t.Fatalf("unexpected hello desktop: %+v", d0)
	}

	// 1. Desktop GUI command works directly through Pinky
	res := p.call(t, "d1", "job-desk-1", nil, deskID, "desktop", map[string]any{"cmd": "list-apps"})
	if !res.OK || !strings.Contains(string(res.Data), "Notepad.exe") {
		t.Fatalf("desktop list-apps failed: %+v %s", res, string(res.Data))
	}

	// 2. Workspace-scoped file write + read + shell work
	res = p.call(t, "f1", "job-desk-1", nil, deskID, "file", map[string]any{
		"action": "write", "path": ws.ID + "/hello.txt", "content": "from-cloud",
	})
	if !res.OK {
		t.Fatalf("file write failed: %+v", res)
	}
	res = p.call(t, "f2", "job-desk-1", nil, deskID, "file", map[string]any{
		"action": "read", "path": ws.ID + "/hello.txt",
	})
	if !res.OK || !strings.Contains(string(res.Data), "from-cloud") {
		t.Fatalf("file read failed: %+v %s", res, string(res.Data))
	}
	res = p.call(t, "s1", "job-desk-1", nil, deskID, "shell", map[string]any{
		"command": "echo desk-shell-ok", "cwd": ws.ID,
	})
	if !res.OK || !strings.Contains(string(res.Data), "desk-shell-ok") {
		t.Fatalf("shell failed: %+v %s", res, string(res.Data))
	}

	// 3. Grant tasks are ALWAYS refused shell/file
	alice := &jobGrant{ID: "gr_1", For: "alice"}
	res = p.call(t, "s2", "job-grant-1", alice, deskID, "shell", map[string]any{"command": "echo no"})
	if res.OK || res.Error == nil || res.Error.Code != "GRANT_SCOPE" {
		t.Fatalf("expected GRANT_SCOPE for grant shell, got %+v", res)
	}

	// 4. SyncConfig pushes live config update without reconnecting
	updated := *cfg
	updated.ShellMode = localops.ModeOff
	link.SyncConfig(&updated)
	waitUntil(t, "config pushed", func() bool {
		p.mu.Lock()
		defer p.mu.Unlock()
		return len(p.configs) >= 1
	})
	p.mu.Lock()
	hellos := p.hellos
	p.mu.Unlock()
	if hellos != 1 {
		t.Fatalf("SyncConfig should not reconnect, got hellos=%d", hellos)
	}
	res = p.call(t, "s3", "job-desk-1", nil, deskID, "shell", map[string]any{"command": "echo blocked", "cwd": ws.ID})
	if res.OK || res.Error == nil || res.Error.Code != "FULL_OFF" {
		t.Fatalf("expected FULL_OFF after turning shell off, got %+v", res)
	}
}
