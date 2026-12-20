package android

import (
	"context"
	"errors"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/DIYgod/pinky/internal/driver"
)

// cabledPhone starts a server with a phone on a cable, and a provider that
// checks phones and keeps their marks.
func cabledPhone(t *testing.T) (*markServer, *markPhone, *Provider) {
	t.Helper()
	s := startMarkServer(t)
	ph := newMarkPhone(markSerial)
	s.add(&markConn{serial: markSerial, transport: "3", usb: true, phone: ph})
	return s, ph, s.provider(filepath.Join(t.TempDir(), "phone-identities.json"))
}

// askedFor returns the services the phone was asked for.
func (s *markServer) askedFor(ph *markPhone) []string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return slices.Clone(ph.got)
}

// TestNewPhoneHeld: with adding new phones automatically off, a phone Pinky
// has not used on a cable waits for the person: the driver reads its
// properties and nothing more, leaves no mark and does not open it.
func TestNewPhoneHeld(t *testing.T) {
	s, ph, p := cabledPhone(t)
	p.SetAutoAdd(false)
	in := listedAs(t, p, markSerial)
	if in.State != driver.StateNeedsSetup || in.Setup != driver.SetupConfirmNew || in.Connection != "usb" {
		t.Fatalf("a new phone: %s/%s over %s, want needs setup/%s over usb", in.State, in.Setup, in.Connection, driver.SetupConfirmNew)
	}
	if _, err := p.OpenDevice(context.Background(), markSerial); !errors.Is(err, driver.ErrOffline) {
		t.Fatalf("OpenDevice = %v, want ErrOffline", err)
	}
	if _, _, ok := s.mark(ph); ok {
		t.Fatal("a phone waiting for the person was marked")
	}
	got := s.askedFor(ph)
	if len(got) == 0 {
		t.Fatal("the phone's properties were not read")
	}
	for _, svc := range got {
		if !strings.HasPrefix(svc, "shell:getprop ") {
			t.Errorf("asked a phone waiting for the person for %q", svc)
		}
	}
	// Listed again, it still waits.
	if in := listedAs(t, p, markSerial); in.Setup != driver.SetupConfirmNew {
		t.Fatalf("listed again: %s/%s", in.State, in.Setup)
	}
}

// TestNewPhoneUse: the person's Use (the gateway's UseOverWiFi) makes the
// phone theirs: it is online and marked.
func TestNewPhoneUse(t *testing.T) {
	s, ph, p := cabledPhone(t)
	p.SetAutoAdd(false)
	if in := listedAs(t, p, markSerial); in.Setup != driver.SetupConfirmNew {
		t.Fatalf("a new phone: %s/%s", in.State, in.Setup)
	}
	p.UseOverWiFi(markSerial)
	if in := listedAs(t, p, markSerial); in.State != driver.StateOnline {
		t.Fatalf("after Use: %s/%s (%s)", in.State, in.Setup, in.Detail)
	}
	if _, _, ok := s.mark(ph); !ok {
		t.Fatal("not marked after Use")
	}
}

// TestNewPhoneKnownConnects: a phone Pinky used before connects as usual
// with the switch off.
func TestNewPhoneKnownConnects(t *testing.T) {
	s, ph, p := cabledPhone(t)
	p.UseOverWiFi(markSerial) // the gateway's history knows it
	p.SetAutoAdd(false)
	if in := listedAs(t, p, markSerial); in.State != driver.StateOnline {
		t.Fatalf("a known phone: %s/%s (%s)", in.State, in.Setup, in.Detail)
	}
	if _, _, ok := s.mark(ph); !ok {
		t.Fatal("a known phone was not marked")
	}
}

// TestNewPhoneSwitch: on, which is how the provider starts, a new phone is
// listed online; turning the switch off holds it, and back on lets it go.
func TestNewPhoneSwitch(t *testing.T) {
	_, _, p := cabledPhone(t)
	if in := listedAs(t, p, markSerial); in.State != driver.StateOnline {
		t.Fatalf("switch on: %s/%s", in.State, in.Setup)
	}
	p.SetAutoAdd(false)
	if in := listedAs(t, p, markSerial); in.Setup != driver.SetupConfirmNew {
		t.Fatalf("switch off: %s/%s", in.State, in.Setup)
	}
	p.SetAutoAdd(true)
	if in := listedAs(t, p, markSerial); in.State != driver.StateOnline {
		t.Fatalf("switch on again: %s/%s", in.State, in.Setup)
	}
}

// TestNewPhoneForgotten: a phone the person removed, or the gateway forgot
// by itself (Unuse), is new again.
func TestNewPhoneForgotten(t *testing.T) {
	for _, how := range []string{"forget", "unuse"} {
		t.Run(how, func(t *testing.T) {
			_, _, p := cabledPhone(t)
			p.SetAutoAdd(false)
			p.UseOverWiFi(markSerial)
			if in := listedAs(t, p, markSerial); in.State != driver.StateOnline {
				t.Fatalf("used: %s/%s", in.State, in.Setup)
			}
			if how == "forget" {
				p.Forget(markSerial)
			} else {
				p.Unuse(markSerial)
			}
			if in := listedAs(t, p, markSerial); in.Setup != driver.SetupConfirmNew {
				t.Fatalf("after %s: %s/%s", how, in.State, in.Setup)
			}
		})
	}
}

// TestNewEmulator: an emulator the person did not start from Pinky waits
// like a phone on a cable; choosing its AVD in Add phone makes it theirs,
// and so does starting one there.
func TestNewEmulator(t *testing.T) {
	f, p := newFakeADB(t)
	newAVDFixture(t, p)
	f.set(func(f *fakeADB) {
		f.devices = []string{"emulator-5554\tdevice product:sdk_gphone64_arm64 model:sdk_gphone64_arm64 device:emu64a transport_id:3"}
		f.props = map[string]string{"emulator-5554": "sdk_gphone64_arm64\n16\n36\nsdk_gphone64_arm64\nEMULATOR36X1X11X0\npinky-boot=\npinky-avd=pinky-api36\n"}
	})
	p.SetAutoAdd(false)
	ctx := context.Background()
	emu := func(serial string) driver.Info {
		t.Helper()
		infos, err := p.List(ctx)
		if err != nil {
			t.Fatal(err)
		}
		for _, in := range infos {
			if in.ID == serial {
				return in
			}
		}
		t.Fatalf("%s not listed: %+v", serial, infos)
		return driver.Info{}
	}
	if in := emu("emulator-5554"); in.Setup != driver.SetupConfirmNew || !in.Virtual {
		t.Fatalf("an emulator Pinky did not start: %s/%s", in.State, in.Setup)
	}
	if _, err := p.Open(ctx, "emulator-5554"); !errors.Is(err, driver.ErrOffline) {
		t.Fatalf("Open = %v, want ErrOffline", err)
	}
	// The person uses it from Add phone: it runs already.
	if err := p.StartVirtual(ctx, "pinky-api36"); err != nil {
		t.Fatal(err)
	}
	if in := emu("emulator-5554"); in.State != driver.StateOnline {
		t.Fatalf("after Add phone: %s/%s (%s)", in.State, in.Setup, in.Detail)
	}

	// The person starts another one from Add phone.
	if err := p.StartVirtual(ctx, "pinky-api29"); err != nil {
		t.Fatal(err)
	}
	f.set(func(f *fakeADB) {
		f.devices = append(f.devices, "emulator-5556\tdevice product:sdk_gphone64_arm64 model:sdk_gphone64_arm64 device:emu64a transport_id:4")
		f.props["emulator-5556"] = "sdk_gphone64_arm64\n10\n29\nnull\nEMULATOR29X1X11X0\npinky-boot=\npinky-avd=pinky-api29\npinky-booted=1\n"
	})
	if in := emu("emulator-5556"); in.State != driver.StateOnline {
		t.Fatalf("an emulator started from Add phone: %s/%s (%s)", in.State, in.Setup, in.Detail)
	}

	// Forgotten once it went away, the next emulator there is new.
	p.Unuse("emulator-5554")
	if in := emu("emulator-5554"); in.Setup != driver.SetupConfirmNew {
		t.Fatalf("after Unuse: %s/%s", in.State, in.Setup)
	}
}
