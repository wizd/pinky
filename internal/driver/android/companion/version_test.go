package companion

import (
	"archive/zip"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func writeAPK(t *testing.T, files map[string]string) string {
	t.Helper()
	p := filepath.Join(t.TempDir(), "app.apk")
	f, err := os.Create(p)
	if err != nil {
		t.Fatal(err)
	}
	z := zip.NewWriter(f)
	for name, body := range files {
		w, err := z.Create(name)
		if err != nil {
			t.Fatal(err)
		}
		w.Write([]byte(body))
	}
	if err := z.Close(); err != nil {
		t.Fatal(err)
	}
	f.Close()
	return p
}

func TestAPKVersion(t *testing.T) {
	apk := writeAPK(t, map[string]string{
		"AndroidManifest.xml": "binary",
		versionAsset:          `{"package":"app.pinky.companion","version_name":"0.1.0","version_code":69}` + "\n",
	})
	app, v, err := APKVersion(apk)
	// Not signed: no signer.
	if err != nil || app != Release || v != (Version{Name: "0.1.0", Code: 69}) {
		t.Errorf("APKVersion = %+v, %+v, %v", app, v, err)
	}
	dev := writeAPK(t, map[string]string{versionAsset: `{"package":"app.pinky.companion.dev","version_name":"0.0.0-dev","version_code":470}`})
	if app, v, err := APKVersion(dev); err != nil || app != Dev || v.Code != 470 {
		t.Errorf("development build: %+v, %+v, %v", app, v, err)
	}
	old := writeAPK(t, map[string]string{"AndroidManifest.xml": "binary"})
	if _, _, err := APKVersion(old); !errors.Is(err, ErrNoVersion) {
		t.Errorf("APK without the version file: %v, want ErrNoVersion", err)
	}
	other := writeAPK(t, map[string]string{versionAsset: `{"package":"com.example","version_name":"1","version_code":5}`})
	if _, _, err := APKVersion(other); err == nil {
		t.Error("another package's version file was accepted")
	}
	if _, _, err := APKVersion(filepath.Join(t.TempDir(), "missing.apk")); err == nil {
		t.Error("a missing APK gave no error")
	}
}

func TestParsePackageVersion(t *testing.T) {
	out := "Packages:\n  Package [app.pinky.companion] (1a2b3c):\n    userId=10190\n    versionCode=68 minSdk=29 targetSdk=36\n    versionName=0.1.0\n"
	if v, ok := parsePackageVersion(out); !ok || v != (Version{Name: "0.1.0", Code: 68}) {
		t.Errorf("parsePackageVersion = %+v, %v", v, ok)
	}
	if v, ok := parsePackageVersion(""); ok {
		t.Errorf("not installed = %+v, %v", v, ok)
	}
	// As the Mi 10 Pro (Android 17) prints it for release 2026.1108.3.
	mi := "Packages:\n  Package [app.pinky.companion] (5e1a2f0):\n    versionCode=384 minSdk=29 targetSdk=36\n    versionName=2026.1108.3\n" +
		"    signatures=PackageSignatures{97e501d version:2, signatures:[dd80ed25], past signatures:[]}\n"
	v, ok := parsePackageVersion(mi)
	if !ok || v != (Version{Name: "2026.1108.3", Code: 384, Signer: OldPublicSigner}) {
		t.Errorf("parsePackageVersion = %+v, %v", v, ok)
	}
	if !v.SignedElsewhere(Version{Signer: "1f2e3d4c"}) || v.SignedElsewhere(Version{Signer: OldPublicSigner}) || v.SignedElsewhere(Version{}) {
		t.Error("SignedElsewhere is wrong")
	}
}

// TestParseSignatures: the signer is the first current one, in the form
// Android names it, the hex of the certificate's Java hash code; any other
// form is unknown, and the signers a rotated key replaced never count,
// wherever they stand. The line itself is kept for the log.
func TestParseSignatures(t *testing.T) {
	digest := strings.Repeat("3f", 32) // a SHA-256 digest
	current := func(list string) string {
		return "signatures=PackageSignatures{97e501d version:2, signatures:[" + list + "], past signatures:[]}"
	}
	for _, c := range []struct{ name, line, want string }{
		{"short name", current(OldPublicSigner), OldPublicSigner},
		{"leading zeros dropped", current("1f2e3d"), "1f2e3d"},
		{"one digit", current("1"), "1"},
		{"digest", current(digest), ""},
		// As an Android 17 preview prints it (issue #279), which 2026.1206.4
		// took for a signer named by the first digit.
		{"digest in upper case", current(strings.ToUpper(digest)), ""},
		{"upper case", current(strings.ToUpper(OldPublicSigner)), ""},
		{"nine digits", current("1f2e3d4c5"), ""},
		{"not hex", current("5ca1ab1e-0"), ""},
		{"empty", current(""), ""},
		{"several", current("1f2e3d4c, 5ca1ab1e"), "1f2e3d4c"},
		{"several, a digest first", current(digest + ", 5ca1ab1e"), ""},
		{"rotated", "signatures=PackageSignatures{97e501d version:3, signatures:[5ca1ab1e], past signatures:[1f2e3d4c flags: 17, 5ca1ab1e flags: 1f]}", "5ca1ab1e"},
		{"past first", "signatures=PackageSignatures{97e501d version:3, past signatures:[1f2e3d4c flags: 17], signatures:[5ca1ab1e]}", "5ca1ab1e"},
		{"past only", "signatures=PackageSignatures{97e501d version:3, past signatures:[1f2e3d4c flags: 17]}", ""},
		{"another form", "signatures=SigningDetails{version:3, signers:[" + digest + "]}", ""},
	} {
		out := "Packages:\n  Package [app.pinky.companion] (5e1a2f0):\n    versionCode=384 minSdk=29 targetSdk=36\n    versionName=2026.1108.3\n" +
			"    lastUpdateTime=2026-11-08 21:04:51\n    " + c.line + "\n"
		b, ok := parseInstalledBuild(out)
		if !ok || b.Signer != c.want || b.Signatures != c.line || b.Updated != "2026-11-08 21:04:51" || b.Code != 384 || b.Name != "2026.1108.3" {
			t.Errorf("%s: %+v, %v; want signer %q", c.name, b, ok, c.want)
		}
	}
	// The first package entry wins, its signers as its version.
	two := "Packages:\n  Package [app.pinky.companion] (5e1a2f0):\n    versionCode=384 minSdk=29 targetSdk=36\n    versionName=2026.1108.3\n" +
		"    " + current("1f2e3d4c") + "\n  Package [app.pinky.companion] (77e1b0a):\n    versionCode=480 minSdk=29 targetSdk=36\n    versionName=2026.1206.1\n" +
		"    " + current("5ca1ab1e") + "\n"
	if b, ok := parseInstalledBuild(two); !ok || b.Code != 384 || b.Signer != "1f2e3d4c" || b.Updated != "" {
		t.Errorf("two entries: %+v, %v", b, ok)
	}
	if b, ok := parseInstalledBuild("    " + current("1f2e3d4c") + "\n"); ok || b != (InstalledBuild{}) {
		t.Errorf("signers without a package: %+v, %v", b, ok)
	}
}
