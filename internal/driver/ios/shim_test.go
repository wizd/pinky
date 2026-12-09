package ios

import (
	"net"
	"strings"
	"testing"

	goios "github.com/danielpaulus/go-ios/ios"
)

// installProxy plays the installation proxy on phone: it answers a Browse
// that asks for the keys the app list reads (appAttributes) with chunks,
// and closes the connection on any other request.
func installProxy(phone net.Conn, chunks []map[string]any) {
	defer phone.Close()
	codec := goios.NewPlistCodecReadWriter(phone, phone)
	var req map[string]any
	if err := codec.Read(&req); err != nil || req["Command"] != "Browse" {
		return
	}
	// Only the keys the app list reads: every key is megabytes.
	opts, _ := req["ClientOptions"].(map[string]any)
	attrs, _ := opts["ReturnAttributes"].([]any)
	if len(attrs) != len(appAttributes) || attrs[0] != "CFBundleIdentifier" {
		return
	}
	for _, c := range chunks {
		if codec.Write(c) != nil {
			return
		}
	}
}

// The installation proxy answers a Browse in chunks until one says
// Complete; an error in a chunk ends the read.
func TestBrowseAppInfos(t *testing.T) {
	for _, tc := range []struct {
		name   string
		chunks []map[string]any
		want   []string
		err    string
	}{
		{name: "chunks", chunks: []map[string]any{
			{"Status": "BrowsingApplications", "CurrentList": []any{map[string]any{"CFBundleIdentifier": "com.apple.calculator"}}},
			{"Status": "BrowsingApplications", "CurrentList": []any{map[string]any{"CFBundleIdentifier": "cc.diygod.pinky"}}},
			{"Status": "Complete"},
		}, want: []string{"com.apple.calculator", "cc.diygod.pinky"}},
		{name: "error", chunks: []map[string]any{{"Error": "APIInternalError"}}, err: "APIInternalError"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			phone, us := net.Pipe()
			defer us.Close()
			go installProxy(phone, tc.chunks)
			infos, err := browseAppInfos(us, us)
			if tc.err != "" {
				if err == nil || !strings.Contains(err.Error(), tc.err) {
					t.Fatalf("err = %v, want %q", err, tc.err)
				}
				return
			}
			if err != nil {
				t.Fatal(err)
			}
			var got []string
			for _, a := range infos {
				got = append(got, a.CFBundleIdentifier())
			}
			if strings.Join(got, ",") != strings.Join(tc.want, ",") {
				t.Fatalf("apps = %v, want %v", got, tc.want)
			}
		})
	}
}

// TestAppInfosThroughUSBMuxd: through usbmuxd (the computer's path, by
// cable or over Wi-Fi) the app list asks the installation proxy for the
// keys it reads alone, as through the tunnel; it asked for every key of
// every app, megabytes for each read of the list.
func TestAppInfosThroughUSBMuxd(t *testing.T) {
	phone, us := net.Pipe()
	go installProxy(phone, []map[string]any{
		{"Status": "BrowsingApplications", "CurrentList": []any{map[string]any{"CFBundleIdentifier": "com.apple.calculator"}}},
		{"Status": "Complete"},
	})
	var services []string
	l := &link{connect: func(_ goios.DeviceEntry, service string) (goios.DeviceConnectionInterface, error) {
		services = append(services, service)
		return goios.NewDeviceConnectionWithConn(us), nil
	}}
	infos, err := l.appInfos()
	if err != nil {
		t.Fatal(err)
	}
	if len(infos) != 1 || infos[0].CFBundleIdentifier() != "com.apple.calculator" {
		t.Errorf("apps = %v", infos)
	}
	if len(services) != 1 || services[0] != installProxyService {
		t.Errorf("connected to %v; want the installation proxy, once", services)
	}
}
