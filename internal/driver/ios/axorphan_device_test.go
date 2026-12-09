//go:build device

package ios

import (
	"context"
	"io"
	"log/slog"
	"strings"
	"testing"
	"time"
)

// TestDeviceEndsAXAuditd tries on a real iPhone what the fakes cannot tell
// (GitHub issue #283): that the phone ends a remoteAXService session as
// Pinky closes it, that DVT process control may end axauditd, and that a
// new session then reads the screen. It closes a session as Pinky does
// (freshAX) and checks that nothing was left; then it notes evidence for
// the axauditd that served it, as a lost goodbye would, so the next
// session ends that axauditd before it connects (endOrphan). Run it alone:
//
//	PINKY_DEVICE=<udid> scripts/devlock.sh <udid> go test -tags device -count=1 -run '^TestDeviceEndsAXAuditd$' -v ./internal/driver/ios/
//
// Ending axauditd disconnects the phone's other accessibility clients
// (Accessibility Inspector); launchd starts it again on demand.
func TestDeviceEndsAXAuditd(t *testing.T) {
	d := testDevice(t)
	udid := d.info.ID
	logs := &logBuffer{}
	raxLogTo(udid, slog.New(slog.NewTextHandler(io.MultiWriter(logs, testLog{t}), &slog.HandlerOptions{Level: slog.LevelDebug})))
	t.Cleanup(func() {
		axState.Lock()
		delete(axState.logs, udid)
		axState.Unlock()
	})
	ctx := ctxFor(t, 2*time.Minute)

	// A session, closed as Pinky closes one: the phone lets it go.
	s, err := d.raxReady(ctx)
	if err != nil {
		t.Fatal(err)
	}
	readScreenRAX(ctx, t, s)
	waitDaemonRead(t, s)
	s.mu.Lock()
	pid := s.daemon
	s.mu.Unlock()
	if pid <= 0 {
		t.Fatalf("axauditd's pid not read:\n%s", logs)
	}
	t.Logf("axauditd runs as pid %d", pid)
	start := time.Now()
	devicePower{d}.freshAX()
	t.Logf("the goodbye took %s", time.Since(start).Round(time.Millisecond))
	s.mu.Lock()
	left := s.left
	s.mu.Unlock()
	if left != "" {
		t.Fatalf("the phone did not let the session go (%s):\n%s", left, logs)
	}
	if o, ok := orphanOf(udid); ok {
		t.Fatalf("evidence after a goodbye: %+v", o)
	}

	// Evidence, as a goodbye the phone did not confirm leaves it: the next
	// session ends that axauditd first, then reads the screen.
	noteOrphan(udid, pid, "the device test", raxLog(udid))
	s, err = d.raxReady(ctx)
	if err != nil {
		t.Fatalf("the session after ending axauditd: %v\n%s", err, logs)
	}
	if !strings.Contains(logs.String(), "ended the axauditd holding a session left on the phone") {
		t.Fatalf("axauditd was not ended:\n%s", logs)
	}
	if o, ok := orphanOf(udid); ok {
		t.Fatalf("evidence outlived the cleanup: %+v", o)
	}
	procs, err := axProcesses(ctx, d.link().entry)
	if err != nil {
		t.Fatal(err)
	}
	if exe := procs[uint64(pid)]; isAXAuditd(exe) {
		t.Fatalf("axauditd still runs as pid %d", pid)
	}
	now, err := axauditdPID(ctx, d.link().entry, axProcesses)
	t.Logf("axauditd now runs as pid %d (%v)", now, err)
	readScreenRAX(ctx, t, s)
}

// readScreenRAX walks the screen over s, as a read does.
func readScreenRAX(ctx context.Context, t *testing.T, s *raxSession) {
	t.Helper()
	c, cancel := context.WithTimeout(ctx, raxLimits.Budget+raxRequestTimeout)
	defer cancel()
	els, _, err := s.walk(c, raxLimits)
	if err != nil {
		t.Fatalf("read the screen: %v", err)
	}
	if len(els) == 0 {
		t.Fatal("the screen read found nothing")
	}
	t.Logf("read %d elements", len(els))
}
