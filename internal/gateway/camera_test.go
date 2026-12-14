package gateway

import (
	"context"
	"strings"
	"testing"

	"github.com/DIYgod/pinky/internal/screen"
)

func TestCameraTask(t *testing.T) {
	for _, title := range []string{"微信扫一扫", "Scan a QR code in WeChat", "写真を撮る"} {
		if !cameraTask(title) {
			t.Errorf("missed %q", title)
		}
	}
	if cameraTask("Open WeChat") || cameraControl("Scan history") || cameraControl("Camera permissions") {
		t.Fatal("unrelated action")
	}
	shortSwitchBack(t)
	p, _ := newTwoWayPhone()
	g := twoWayGateway(t, p)
	s, _ := connect(t, g, "用微信扫码")
	if backendOf(g) != wayHelper {
		t.Fatal("scan task stayed on CoreDevice")
	}
	mustStatus(t, s.Release(context.Background(), ReleaseRequest{}), StatusSettled)
	waitUntil(t, "back on CoreDevice", func() bool { return backendOf(g) == wayCoreDevice })
}

func TestCameraTarget(t *testing.T) {
	button := &screen.Element{Role: screen.RoleButton, Label: "Camera"}
	if cameraTarget(&screen.Screen{App: screen.App{ID: "com.apple.Preferences"}}, button) || cameraTarget(&screen.Screen{}, &screen.Element{Role: screen.RoleInput, Label: "扫一扫"}) {
		t.Fatal("settings or text input mistaken for a camera control")
	}
}

func TestCameraTap(t *testing.T) {
	for _, tc := range []struct {
		name           string
		missing, fixed bool
	}{{"installed", false, false}, {"missing", true, false}, {"pinned", false, true}} {
		t.Run(tc.name, func(t *testing.T) {
			p, dev := newTwoWayPhone()
			p.noHelper = tc.missing
			g := twoWayGateway(t, p)
			if tc.fixed {
				if err := g.SetConnection("iphone", wayCoreDevice); err != nil {
					t.Fatal(err)
				}
				waitUntil(t, "online", func() bool { return backendOf(g) == wayCoreDevice })
			}
			dev.Show("chats")
			dev.SetOverlay([]screen.Element{{Role: screen.RoleButton, Label: "扫一扫", Bounds: screen.Rect{X: 40, Y: 1700, W: 400, H: 60}}})
			s, first := connect(t, g, "Open WeChat")
			res := tap(s, ref(t, first, "扫一扫"))
			if len(dev.Inputs()) != 0 {
				t.Fatal("sent a tap on the old screen")
			}
			if tc.missing || tc.fixed {
				if res.Error != ErrUnsupported || !strings.Contains(res.Message, "pause the connection") || backendOf(g) != wayCoreDevice {
					t.Fatalf("fallback: %+v", res)
				}
				return
			}
			mustStatus(t, res, StatusStale)
			if backendOf(g) != wayHelper || res.Screen == nil {
				t.Fatalf("switch: %+v", res)
			}
			mustStatus(t, tap(s, ref(t, res, "扫一扫")), StatusSettled)
			if len(dev.Inputs()) != 1 {
				t.Fatal("expected one tap on the helper")
			}
		})
	}
}
