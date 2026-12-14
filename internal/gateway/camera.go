package gateway

import (
	"context"
	"strings"

	"github.com/DIYgod/pinky/internal/driver"
	"github.com/DIYgod/pinky/internal/screen"
)

// Settings has Camera rows and switches that manage permissions.
func cameraTarget(cur *screen.Screen, target *screen.Element) bool {
	if target == nil || cur == nil || strings.EqualFold(cur.App.ID, "com.apple.Preferences") {
		return false
	}
	switch target.Role {
	case screen.RoleInput, screen.RoleSwitch, screen.RoleCheckbox:
		return false
	}
	return cameraControl(target.Label)
}

// Match the whole control. A caption such as "Scan history" or "Camera
// permissions" does not open a camera. For unlabeled buttons the agent
// can request connection=helper at connect time.
func cameraControl(label string) bool {
	switch strings.ToLower(strings.TrimSpace(label)) {
	case "扫一扫", "掃一掃", "扫码", "掃碼", "扫描二维码", "掃描二維碼", "拍照", "拍摄照片", "相机", "相機",
		"scan qr code", "scan a qr code", "scan barcode", "qr code scanner", "take photo", "take a photo", "open camera", "camera",
		"qrコードを読み取る", "qrコードをスキャン", "カメラ", "写真を撮る":
		return true
	}
	return false
}

// Prefer explicit camera actions over inferring intent from the app name.
func cameraTask(title string) bool {
	title = strings.ToLower(title)
	for _, phrase := range []string{"扫一扫", "掃一掃", "扫码", "掃碼", "扫描二维码", "掃描二維碼", "拍照",
		"scan a qr code", "scan the qr code", "scan qr code", "scan a barcode", "take a photo", "take a picture",
		"qrコードを読み取", "qrコードをスキャン", "写真を撮"} {
		if strings.Contains(title, phrase) {
			return true
		}
	}
	return false
}

const cameraFallback = "CoreDevice screen sharing blocks the camera. Use Pinky on the iPhone (WebDriverAgent) in Settings › Phones. For manual scanning or photos, ask the person to pause the connection, which ends this task, then resume it afterwards."

func cameraUnavailable(note string) *Result {
	return errResult(ErrUnsupported, "%s Nothing was done.", joinNote(note, cameraFallback))
}

func (g *Gateway) onCoreDevice(l *lease) bool {
	g.mu.Lock()
	defer g.mu.Unlock()
	return l.dev.info.Platform == driver.IOS && l.dev.info.Backend == wayCoreDevice
}

// After policy and approval, as for launching Camera. Never replay a tap
// after a reconnect: the helper's screen can have different refs and bounds.
func (g *Gateway) cameraTap(ctx context.Context, l *lease) *Result {
	if !g.onCoreDevice(l) {
		return nil
	}
	if res := g.preflight(ctx, l, windowStale); res != nil {
		return res
	}
	res, note := g.useConnection(ctx, l, wayHelper, helperNeed{app: camera})
	if res != nil {
		return res
	}
	if g.onCoreDevice(l) {
		return cameraUnavailable(note)
	}
	g.mu.Lock()
	l.after = nil
	g.mu.Unlock()
	res = statusResult(StatusStale, "%s Nothing was tapped. Check the new screen and tap the camera control again using its current ref.", note)
	if cur, err := g.observe(ctx, l.dev, false); err == nil {
		return g.attachScreen(l, res, cur)
	}
	return res
}
