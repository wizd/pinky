package companion

import (
	"archive/zip"
	"bytes"
	"context"
	"errors"
	"fmt"
	"math/rand/v2"
	"os"
	"strings"
	"testing"

	"github.com/DIYgod/pinky/internal/driver/android/companion/companiontest"
)

// apkPhone plays a phone's package manager and toybox for
// InstalledCertificate: pm path lists the installed APK and a split, and
// stat and dd read the APK.
type apkPhone struct {
	apk     []byte
	pathErr error
	short   bool     // dd sends a block less than it read
	cmds    []string // every shell command
	sent    int      // the bytes dd sent
}

const apkPhonePath = "/data/app/~~Zm9vYmFy==/app.pinky.companion-YmF6cXV4==/base.apk"

func (p *apkPhone) Shell(_ context.Context, cmd string) (string, error) {
	p.cmds = append(p.cmds, cmd)
	quoted := shellQuote(apkPhonePath)
	switch {
	case cmd == "pm path "+Release.Package:
		if p.pathErr != nil {
			return "", p.pathErr
		}
		return "package:/data/app/~~Zm9vYmFy==/app.pinky.companion-YmF6cXV4==/split_config.arm64_v8a.apk\npackage:" + apkPhonePath + "\n", nil
	case cmd == "stat -c %s "+quoted:
		return fmt.Sprintf("%d\n", len(p.apk)), nil
	case strings.HasPrefix(cmd, "dd if="+quoted+" "):
		var bs, skip, count int
		if _, err := fmt.Sscanf(strings.TrimPrefix(cmd, "dd if="+quoted+" "), "bs=%d skip=%d count=%d", &bs, &skip, &count); err != nil {
			return "", err
		}
		if bs != remoteBlock {
			return "", fmt.Errorf("dd with bs=%d", bs)
		}
		out := p.apk[min(skip*bs, len(p.apk)):min((skip+count)*bs, len(p.apk))]
		if p.short && len(out) > bs {
			out = out[:len(out)-bs]
		}
		p.sent += len(out)
		return string(out), nil
	}
	return "", fmt.Errorf("apkPhone: unexpected shell %q", cmd)
}

func (p *apkPhone) Forward(context.Context, string) (string, error) {
	return "", errors.New("no forward")
}
func (p *apkPhone) RemoveForward(context.Context, string) error { return nil }
func (p *apkPhone) Install(context.Context, string) error       { return errors.New("no install") }

// count is how many shell commands started with prefix.
func (p *apkPhone) count(prefix string) int {
	n := 0
	for _, c := range p.cmds {
		if strings.HasPrefix(c, prefix) {
			n++
		}
	}
	return n
}

// bigAPK is an APK of a few megabytes, with a file as large and so many
// small ones that its central directory is longer than the end of the APK
// that InstalledCertificate reads first; signed with cert when it is not
// nil.
func bigAPK(t *testing.T, cert []byte) []byte {
	t.Helper()
	r := rand.New(rand.NewPCG(1, 2))
	random := func(n int) []byte {
		b := make([]byte, n)
		for i := range b {
			b[i] = byte(r.Uint32())
		}
		return b
	}
	var buf bytes.Buffer
	z := zip.NewWriter(&buf)
	add := func(name string, body []byte) {
		w, err := z.CreateHeader(&zip.FileHeader{Name: name, Method: zip.Store})
		if err != nil {
			t.Fatal(err)
		}
		w.Write(body)
	}
	add("classes.dex", random(3<<20))
	for i := range 3000 {
		add(fmt.Sprintf("res/drawable-xxhdpi/pinky_icon_%05d.png", i), random(32))
	}
	if err := z.Close(); err != nil {
		t.Fatal(err)
	}
	if cert == nil {
		return buf.Bytes()
	}
	return companiontest.Sign(buf.Bytes(), cert)
}

// TestInstalledCertificate: the certificate of the installed APK is read
// on the phone with a few commands and kilobytes, whatever the APK's size,
// and is the one APKCertificate reads from the same file.
func TestInstalledCertificate(t *testing.T) {
	cert := []byte("Pinky's release certificate")
	small, err := os.ReadFile(companiontest.APK(t, Release.Package, "2026.1206.1", 480, cert))
	if err != nil {
		t.Fatal(err)
	}
	for _, c := range []struct {
		name string
		apk  []byte
		dd   int
	}{
		{"small", small, 1},                            // the end it reads first is the whole APK
		{"long central directory", bigAPK(t, cert), 2}, // the signing block comes with its footer
	} {
		t.Run(c.name, func(t *testing.T) {
			p := &apkPhone{apk: c.apk}
			got, err := NewFor(p, Release).InstalledCertificate(context.Background())
			if err != nil || !bytes.Equal(got, cert) {
				t.Fatalf("InstalledCertificate = %q, %v; want %q", got, err, cert)
			}
			if local, err := readCertificate(bytes.NewReader(c.apk), int64(len(c.apk))); err != nil || !bytes.Equal(local, got) {
				t.Errorf("the APK's own certificate = %q, %v", local, err)
			}
			if n := p.count("dd "); n != c.dd || p.count("pm path ") != 1 || p.count("stat ") != 1 || len(p.cmds) != c.dd+2 {
				t.Errorf("commands %q, want pm path, stat and %d dd", p.cmds, c.dd)
			}
			if p.sent > 128<<10 {
				t.Errorf("read %d bytes of the APK's %d", p.sent, len(c.apk))
			}
		})
	}
}

func TestInstalledCertificateFails(t *testing.T) {
	ctx := context.Background()
	notSigned := &apkPhone{apk: bigAPK(t, nil)}
	if _, err := NewFor(notSigned, Release).InstalledCertificate(ctx); !errors.Is(err, ErrNotSigned) {
		t.Errorf("an APK without a v2 or v3 signature: %v, want ErrNotSigned", err)
	}
	why := errors.New("adb shell pm: exit status 1: Failure calling service package")
	noPath := &apkPhone{apk: bigAPK(t, []byte("cert")), pathErr: why}
	if _, err := NewFor(noPath, Release).InstalledCertificate(ctx); !errors.Is(err, why) || len(noPath.cmds) != 1 {
		t.Errorf("pm path failed: %v after %q", err, noPath.cmds)
	}
	short := &apkPhone{apk: bigAPK(t, []byte("cert")), short: true}
	if _, err := NewFor(short, Release).InstalledCertificate(ctx); err == nil || !strings.Contains(err.Error(), "want") {
		t.Errorf("dd sent less than it read: %v", err)
	}
}
