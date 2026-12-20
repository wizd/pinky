package localops

import (
	"context"
	"encoding/base64"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestWorkspacePathIsolationAndFileOps(t *testing.T) {
	wsDir := t.TempDir()
	outsideDir := t.TempDir()
	outsideFile := filepath.Join(outsideDir, "secret.txt")
	if err := os.WriteFile(outsideFile, []byte("top-secret"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(wsDir, ".env"), []byte("API_KEY=secret"), 0o600); err != nil {
		t.Fatal(err)
	}

	ws := Workspace{ID: WorkspaceID(wsDir), Name: "demo", Path: wsDir}
	svc := NewService(func() Config {
		return Config{ShellMode: ModeWorkspace, FileMode: ModeWorkspace, Workspaces: []Workspace{ws}}
	})
	ctx := context.Background()

	// Write & read inside workspace by workspace ID prefix
	if _, err := svc.FileOp(ctx, map[string]any{"action": "write", "path": ws.ID + "/notes/hello.txt", "content": "hello pinky"}); err != nil {
		t.Fatalf("write failed: %v", err)
	}
	readRes, err := svc.FileOp(ctx, map[string]any{"action": "read", "path": ws.ID + "/notes/hello.txt"})
	if err != nil || readRes["text"] != "hello pinky" {
		t.Fatalf("read failed: %v %v", readRes, err)
	}

	// Base64 read works cleanly
	b64Res, err := svc.FileOp(ctx, map[string]any{"action": "read", "path": "demo/notes/hello.txt", "encoding": "base64"})
	if err != nil {
		t.Fatalf("base64 read failed: %v", err)
	}
	dec, _ := base64.StdEncoding.DecodeString(b64Res["content"].(string))
	if string(dec) != "hello pinky" {
		t.Fatalf("unexpected decoded content: %q", string(dec))
	}

	// Path traversal out of workspace is blocked
	if _, err := svc.FileOp(ctx, map[string]any{"action": "read", "path": ws.ID + "/../secret.txt"}); err == nil {
		t.Fatal("expected traversal read to fail")
	}

	// Reading outside file by absolute path is blocked
	if _, err := svc.FileOp(ctx, map[string]any{"action": "read", "path": outsideFile}); err == nil || err.(*Error).Code != "PERM_DENIED" {
		t.Fatalf("expected PERM_DENIED for outside file, got %v", err)
	}

	// Reading .env inside workspace is blocked
	if _, err := svc.FileOp(ctx, map[string]any{"action": "read", "path": ws.ID + "/.env"}); err == nil || err.(*Error).Code != "PERM_DENIED" {
		t.Fatalf("expected PERM_DENIED for .env, got %v", err)
	}

	// Deleting workspace root itself is blocked
	if _, err := svc.FileOp(ctx, map[string]any{"action": "delete", "path": ws.ID, "recursive": true}); err == nil || err.(*Error).Code != "PERM_DENIED" {
		t.Fatalf("expected PERM_DENIED deleting workspace root, got %v", err)
	}
}

func TestShellWorkspaceAndOffModes(t *testing.T) {
	wsDir := t.TempDir()
	ws := Workspace{ID: WorkspaceID(wsDir), Name: "demo", Path: wsDir}
	mode := ModeOff
	svc := NewService(func() Config {
		return Config{ShellMode: mode, FileMode: mode, Workspaces: []Workspace{ws}}
	})
	ctx := context.Background()

	// ModeOff rejects shell
	if _, err := svc.RunShell(ctx, "job-1", map[string]any{"command": "echo hi"}); err == nil || err.(*Error).Code != "FULL_OFF" {
		t.Fatalf("expected FULL_OFF, got %v", err)
	}

	// ModeWorkspace runs inside workspace and rejects outside cwd
	mode = ModeWorkspace
	res, err := svc.RunShell(ctx, "job-1", map[string]any{"command": "echo pinky-ok", "cwd": ws.ID})
	if err != nil {
		t.Fatalf("RunShell failed: %v", err)
	}
	if !strings.Contains(res["text"].(string), "pinky-ok") || res["exitCode"] != 0 {
		t.Fatalf("unexpected RunShell result: %v", res)
	}
	outside := t.TempDir()
	if _, err := svc.RunShell(ctx, "job-1", map[string]any{"command": "echo nope", "cwd": outside}); err == nil || err.(*Error).Code != "PERM_DENIED" {
		t.Fatalf("expected PERM_DENIED for outside cwd, got %v", err)
	}
}
