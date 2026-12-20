package desktop

import (
	"context"
	"os"
	"strings"
	"testing"
	"time"
)

type fakeApprover struct {
	allowApps   bool
	allowAction bool
	appsCalls   int
	actionCalls int
}

func (f *fakeApprover) ApproveApps(_ context.Context, _ AppApprovalRequest) (bool, error) {
	f.appsCalls++
	return f.allowApps, nil
}

func (f *fakeApprover) ApproveAction(_ context.Context, _ ActionApprovalRequest) (bool, error) {
	f.actionCalls++
	return f.allowAction, nil
}

func TestPolicyBlocksSecretAndCloudDeniedApps(t *testing.T) {
	if msg := DeniedApp("1Password.exe", "cloud"); msg == "" {
		t.Fatal("expected 1Password to be denied")
	}
	if msg := DeniedApp("C:\\Windows\\System32\\powershell.exe", "cloud"); msg == "" {
		t.Fatal("expected powershell with full path to be denied on cloud")
	}
	if msg := DeniedApp("Weixin.exe", "cloud"); msg != "" {
		t.Fatalf("unexpected denial for Weixin.exe: %s", msg)
	}
	apps, bad, overflow := CleanApps([]string{"Weixin.exe", "chrome", "1Password", "notepad.exe", "powershell"})
	if len(apps) != 2 || apps[0] != "weixin" || apps[1] != "notepad" {
		t.Fatalf("unexpected cleaned apps: %v", apps)
	}
	if len(bad) != 3 || len(overflow) != 0 {
		t.Fatalf("unexpected bad/overflow: %v / %v", bad, overflow)
	}
}

func TestServiceAppApprovalSnapshotAndSensitiveGuards(t *testing.T) {
	approver := &fakeApprover{allowApps: true, allowAction: false}
	var lastArgv []string
	svc := NewService(Options{
		Approver: approver,
		Run: func(_ context.Context, argv []string, _ time.Duration) map[string]any {
			lastArgv = append([]string(nil), argv...)
			switch argv[0] {
			case "snapshot":
				return map[string]any{
					"ok": true,
					"data": map[string]any{
						"app":         "Weixin.exe",
						"snapshot_id": "s1234567",
						"ref_count":   2,
						"window":      map[string]any{"id": "w-100", "title": "微信"},
						"tree": map[string]any{
							"role": "window",
							"name": "微信",
							"children": []any{
								map[string]any{"ref_id": "@s1234567:e1", "role": "button", "name": "发送"},
								map[string]any{"ref_id": "@s1234567:e2", "role": "button", "name": "立即付款"},
								map[string]any{"ref_id": "@s1234567:e3", "role": "button", "name": "确定"},
							},
						},
					},
				}
			case "screenshot":
				// Write a tiny PNG signature to the target path (last arg)
				_ = os.WriteFile(argv[len(argv)-1], []byte("\x89PNG\r\n\x1a\nfake"), 0o600)
				return map[string]any{"ok": true, "data": map[string]any{"width": 100, "height": 80}}
			default:
				return map[string]any{
					"ok": true,
					"data": map[string]any{
						"disposition": map[string]any{"delivery": "delivered_verified"},
					},
				}
			}
		},
	})

	ctx := context.Background()
	// 1. Before apps approval, snapshot is rejected with APP_NOT_APPROVED
	if _, err := svc.Run(ctx, "job-1", "发微信", nil, map[string]any{"cmd": "snapshot", "app": "Weixin.exe"}); err == nil || err.(*Error).Code != "APP_NOT_APPROVED" {
		t.Fatalf("expected APP_NOT_APPROVED, got %v", err)
	}

	// 2. Request app approval -> allowed by approver
	res, err := svc.RequestApps(ctx, "job-1", "发微信", nil, map[string]any{"add": []any{"Weixin.exe"}, "reason": "发消息"})
	if err != nil {
		t.Fatalf("RequestApps failed: %v", err)
	}
	if approver.appsCalls != 1 || !strings.Contains(res["text"].(string), "weixin") {
		t.Fatalf("unexpected RequestApps result: %v (calls=%d)", res, approver.appsCalls)
	}

	// 3. Snapshot succeeds and records refs
	snap, err := svc.Run(ctx, "job-1", "发微信", nil, map[string]any{"cmd": "snapshot", "app": "Weixin.exe"})
	if err != nil || !strings.Contains(snap["text"].(string), "@s1234567:e1") {
		t.Fatalf("snapshot failed: %v %v", snap, err)
	}

	// 4. Payment button is ALWAYS refused
	if _, err := svc.Run(ctx, "job-1", "发微信", nil, map[string]any{"cmd": "click", "ref": "@s1234567:e2"}); err == nil || err.(*Error).Code != "PAY_REFUSED" {
		t.Fatalf("expected PAY_REFUSED, got %v", err)
	}

	// 5. Sensitive button ("发送") triggers approval and fails when approver denies
	if _, err := svc.Run(ctx, "job-1", "发微信", nil, map[string]any{"cmd": "click", "ref": "@s1234567:e1"}); err == nil || err.(*Error).Code != "CONFIRM_DECLINED" {
		t.Fatalf("expected CONFIRM_DECLINED, got %v", err)
	}
	if approver.actionCalls != 1 {
		t.Fatalf("expected 1 action approval call, got %d", approver.actionCalls)
	}

	// 6. Normal button ("确定") succeeds without asking
	okRes, err := svc.Run(ctx, "job-1", "发微信", nil, map[string]any{"cmd": "click", "ref": "@s1234567:e3"})
	if err != nil || !strings.Contains(okRes["text"].(string), "已读回验证") {
		t.Fatalf("expected click ok, got %v %v", okRes, err)
	}
	if len(lastArgv) < 2 || lastArgv[0] != "click" || lastArgv[1] != "@s1234567:e3" {
		t.Fatalf("unexpected argv: %v", lastArgv)
	}

	// 7. Native screenshot works for cloud tasks (no 1MB Chrome Native Messaging limit)
	shot, err := svc.Run(ctx, "job-1", "发微信", nil, map[string]any{"cmd": "screenshot", "app": "Weixin.exe"})
	if err != nil || !strings.HasPrefix(shot["dataUrl"].(string), "data:image/png;base64,") {
		t.Fatalf("expected screenshot dataUrl, got %v %v", shot, err)
	}

	// 8. EndJob clears approved apps and snapshots
	svc.EndJob("job-1")
	if _, err := svc.Run(ctx, "job-1", "发微信", nil, map[string]any{"cmd": "snapshot", "app": "Weixin.exe"}); err == nil || err.(*Error).Code != "APP_NOT_APPROVED" {
		t.Fatalf("expected APP_NOT_APPROVED after EndJob, got %v", err)
	}
}
