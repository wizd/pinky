package gateway

import (
	"context"
	"errors"
	"log/slog"
	"strings"
	"sync"
	"testing"

	"github.com/DIYgod/pinky/internal/demo"
	"github.com/DIYgod/pinky/internal/driver"
)

// updateDev is a demo phone whose companion app the client updates by
// itself; it counts the updates that reach it.
type updateDev struct {
	*demo.Device
	mu  sync.Mutex
	ran int
}

func (d *updateDev) UpdateCompanion(context.Context) (driver.CompanionUpdate, error) {
	d.mu.Lock()
	defer d.mu.Unlock()
	d.ran++
	return driver.CompanionUpdate{From: "build 384", To: "build 480", Updated: true}, nil
}

var _ driver.CompanionUpdater = (*updateDev)(nil)

// An automatic update that never reaches the driver, as an agent holds the
// phone or the phone is gone, leaves a line in the log at the level that
// pinky.log keeps, with the reason, as the driver leaves one for each update
// it runs (GitHub issue #279). One that reaches the driver leaves the
// gateway's line out.
func TestUpdateCompanionLogsWhatNeverRan(t *testing.T) {
	ctx := context.Background()
	base := demo.NewDevice("pixel", "Pixel 9", driver.Android)
	dev := &updateDev{Device: base}
	var buf syncBuffer
	g := newDevGateway(t, base, dev, func(o *Options) {
		o.Logger = slog.New(slog.NewTextHandler(&buf, &slog.HandlerOptions{Level: slog.LevelInfo}))
	})
	s, _ := connect(t, g, "Order lunch")
	if _, err := g.UpdateCompanion(ctx, "pixel"); !errors.Is(err, ErrPhoneInUse) {
		t.Fatalf("UpdateCompanion while an agent holds the phone = %v, want ErrPhoneInUse", err)
	}
	if _, err := g.UpdateCompanion(ctx, "nope"); !errors.Is(err, ErrUnknownDevice) {
		t.Fatalf("UpdateCompanion of no phone = %v, want ErrUnknownDevice", err)
	}
	mustStatus(t, s.Release(ctx, ReleaseRequest{}), StatusSettled)
	if res, err := g.UpdateCompanion(ctx, "pixel"); err != nil || !res.Updated {
		t.Fatalf("UpdateCompanion once the phone is free = %+v, %v", res, err)
	}
	dev.mu.Lock()
	ran := dev.ran
	dev.mu.Unlock()
	if ran != 1 {
		t.Errorf("%d updates reached the phone, want only the one once it was free", ran)
	}

	var lines []string
	for _, l := range strings.Split(buf.String(), "\n") {
		if strings.Contains(l, "companion automatic update") {
			lines = append(lines, l)
		}
	}
	want := []string{`device=pixel err="an agent is using the phone"`, `device=nope err="unknown device"`}
	if len(lines) != len(want) {
		t.Fatalf("logged %q, want a line for each of %q", lines, want)
	}
	for i, w := range want {
		if !strings.Contains(lines[i], "level=INFO") || !strings.Contains(lines[i], "not tried") || !strings.Contains(lines[i], w) {
			t.Errorf("line %d = %q, want it to say at info level that the update was not tried, %s", i, lines[i], w)
		}
	}
}
