package ios

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"strings"

	"howett.net/plist"

	"github.com/DIYgod/pinky/internal/driver"
)

// Installing Pinky's iPhone app as WebDriverAgent's host, in place of
// Pinky Helper (docs/notes/iphone-app.md, "Hosting WebDriverAgent").
//
// Desktop Pinky has neither the app's Go toolchain for iOS nor its
// sources, so each release carries an iPhone app kit,
// pinky-iphone-<version>.tar.gz (ios/build.sh kit): the generated Xcode
// project, the Swift sources and the Go core already built for the phone.
// InstallHelper, once it has built WebDriverAgent's runner, builds the app
// from the kit with the person's team (bundle id pinky.<team id>, the shape
// policy knows for Pinky's own), puts WDA's test bundle into its PlugIns,
// marks it (wdaHostKey), signs it again and installs it by running WDA's
// test with the app as the runner, as it does with the helper. Anything
// that fails there leaves the app aside and installs Pinky Helper as
// before; a helper already on a phone goes on working either way, and
// Pinky prefers the app once it is there (pickRunnerApp).

// PinkyVersion is the version of this Pinky, whose iPhone app kit
// InstallHelper downloads; a development build has none to download.
var PinkyVersion = "0.0.0-dev"

// PinkyKitSHA256 is the SHA-256, in hex, of this release's iPhone app kit,
// which the release build writes in with PinkyVersion (main.iphoneKitSHA256):
// a kit downloaded, or found in the cache, that hashes otherwise is never
// built, so what reaches Xcode, and the phone, is the kit the release was
// built with. A build that doesn't know it takes the kit as before.
var PinkyKitSHA256 = ""

// iphoneKitEnv names a kit to use instead of the release's: the archive or
// an unpacked folder (ios/build.sh kit), for development builds.
const iphoneKitEnv = "PINKY_IPHONE_KIT"

// KitRepo and KitTagPrefix name the GitHub repository and tag prefix whose
// releases carry the iPhone app kit; overridden with -ldflags for fork builds.
// KitMirror, set the same way, is a copy of the releases that is asked first,
// for computers that cannot reach GitHub (update.Mirror); "" is none.
var (
	KitRepo      = "DIYgod/pinky"
	KitTagPrefix = "v"
	KitMirror    = ""
)

// iphoneKitURL is where a release's kit is; a var for tests.
var iphoneKitURL = func(version string) string {
	return "https://github.com/" + KitRepo + "/releases/download/" + KitTagPrefix + version + "/pinky-iphone-" + version + ".tar.gz"
}

// iphoneKitMax bounds an unpacked kit; the core alone is some 35 MB.
const iphoneKitMax = 256 << 20

// errNoKit: this Pinky has no iPhone app kit to build from.
var errNoKit = errors.New("this Pinky has no iPhone app kit")

// iphoneKit finds the kit and unpacks it into dir/kit, returning the
// folder with Pinky.xcodeproj. The release's is downloaded into cache once.
func iphoneKit(ctx context.Context, client *http.Client, cache, dir string) (string, error) {
	var f *os.File
	archive := os.Getenv(iphoneKitEnv)
	if archive != "" {
		if st, err := os.Stat(archive); err == nil && st.IsDir() {
			return archive, nil
		}
		var err error
		if f, err = os.Open(archive); err != nil {
			return "", err
		}
	} else {
		if strings.Contains(PinkyVersion, "dev") || PinkyVersion == "" {
			return "", errNoKit
		}
		archive = filepath.Join(cache, "pinky-iphone-"+PinkyVersion+".tar.gz")
		var err error
		if f, err = openKit(ctx, client, archive); err != nil {
			return "", err
		}
	}
	defer f.Close()
	kit := filepath.Join(dir, "kit")
	if _, err := untar(f, kit, iphoneKitMax); err != nil {
		os.RemoveAll(kit)
		if os.Getenv(iphoneKitEnv) == "" {
			os.Remove(archive) // fetched again next time
		}
		return "", fmt.Errorf("unpacking the iPhone app kit: %w", err)
	}
	if _, err := os.Stat(filepath.Join(kit, "Pinky.xcodeproj")); err != nil {
		return "", fmt.Errorf("the iPhone app kit has no Xcode project: %w", err)
	}
	return kit, nil
}

// openKit opens this release's kit in the cache, downloading it when it is
// not there. With PinkyKitSHA256 known, the file it returns has been read
// for its hash, and is unpacked as it is, so what is checked is what is
// built: a cached kit that hashes otherwise is fetched again, and a download
// that does never reaches the cache.
func openKit(ctx context.Context, client *http.Client, archive string) (*os.File, error) {
	for fetched := false; ; fetched = true {
		if _, err := os.Stat(archive); err != nil {
			if err := downloadKit(ctx, client, archive); err != nil {
				return nil, err
			}
		}
		f, err := os.Open(archive)
		if err != nil {
			return nil, err
		}
		sum, err := fileSHA256(f)
		if err != nil {
			f.Close()
			return nil, fmt.Errorf("reading the iPhone app kit: %w", err)
		}
		if PinkyKitSHA256 == "" || strings.EqualFold(sum, PinkyKitSHA256) {
			return f, nil
		}
		f.Close()
		os.Remove(archive)
		if fetched {
			return nil, errKitMismatch(sum)
		}
	}
}

// downloadKit fetches this release's kit into archive, from the mirror where
// there is one, else or when that fails from GitHub.
func downloadKit(ctx context.Context, client *http.Client, archive string) error {
	if KitMirror != "" {
		url := strings.TrimRight(KitMirror, "/") + "/" + PinkyVersion + "/pinky-iphone-" + PinkyVersion + ".tar.gz"
		if err := download(ctx, client, url, archive, PinkyKitSHA256); err == nil || ctx.Err() != nil {
			return err
		}
	}
	return download(ctx, client, iphoneKitURL(PinkyVersion), archive, PinkyKitSHA256)
}

// fileSHA256 is the file's SHA-256 in hex, read from its start; the file is
// left at its start again.
func fileSHA256(f *os.File) (string, error) {
	h := sha256.New()
	if _, err := io.Copy(h, f); err != nil {
		return "", err
	}
	if _, err := f.Seek(0, io.SeekStart); err != nil {
		return "", err
	}
	return hex.EncodeToString(h.Sum(nil)), nil
}

// errKitMismatch says a kit isn't the one this Pinky was released with.
func errKitMismatch(sum string) error {
	return fmt.Errorf("the iPhone app kit for Pinky %s is not the one it was released with (SHA-256 %s, want %s): try again later, or update Pinky",
		PinkyVersion, short(sum), short(strings.ToLower(PinkyKitSHA256)))
}

func short(sum string) string {
	if len(sum) > 12 {
		return sum[:12] + "…"
	}
	return sum
}

// download fetches url into path, through a temporary file of its own beside
// it, which takes path's place only once it is whole and, with want given,
// hashes to want.
func download(ctx context.Context, client *http.Client, url, path, want string) error {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, url, nil)
	if err != nil {
		return err
	}
	req.Header.Set("User-Agent", "Pinky")
	res, err := client.Do(req)
	if err != nil {
		return fmt.Errorf("downloading the iPhone app kit: %w", err)
	}
	defer res.Body.Close()
	if res.StatusCode != http.StatusOK {
		return fmt.Errorf("downloading the iPhone app kit: GitHub answered %s", res.Status)
	}
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		return err
	}
	out, err := os.CreateTemp(filepath.Dir(path), filepath.Base(path)+".*.part")
	if err != nil {
		return err
	}
	tmp := out.Name()
	h := sha256.New()
	_, err = io.Copy(io.MultiWriter(out, h), io.LimitReader(res.Body, iphoneKitMax))
	if cerr := out.Close(); err == nil {
		err = cerr
	}
	if sum := hex.EncodeToString(h.Sum(nil)); err == nil && want != "" && !strings.EqualFold(sum, want) {
		err = errKitMismatch(sum)
	}
	if err == nil {
		err = os.Rename(tmp, path)
	}
	if err != nil {
		os.Remove(tmp)
	}
	return err
}

// appBundleID is the bundle id desktop Pinky gives Pinky's app it builds
// with team, the shape policy knows (policy.iPhoneTeamApp). The build
// without a packet tunnel adds ".lite" (ios/app/project.yml).
func appBundleID(team string) string { return "pinky." + strings.ToLower(team) }

// appSchemes are the kit's schemes, in the order InstallHelper tries them:
// the app with its own packet tunnel, which needs a paid team (a personal
// team cannot sign the Network Extension capability), then the one without.
var appSchemes = []string{"Pinky", liteScheme}

// liteScheme is the kit's scheme without a packet tunnel: on the phone it
// needs LocalDevVPN to run tasks there (driver.HelperLite).
const liteScheme = "PinkyLite"

// The addresses to give LocalDevVPN, the app the lite build needs on the
// phone (docs/notes/iphone-app.md): its default Tunnel IP, 10.7.1.1/32,
// gets no answer from the phone. Apple removed LocalDevVPN from the App
// Store in December 2026 (#383); whoever downloaded it before can download
// it again from their purchases.
const (
	LocalDevVPNTunnelIP = "10.7.0.2/30"
	LocalDevVPNDeviceIP = "10.7.0.1/32"
)

// liteNextStep is what the person does on the phone after Pinky installed
// the lite build, for the command line; clients say it in their words.
func liteNextStep(phone string) string {
	return fmt.Sprintf("This is Pinky's lite build. Pinky on this computer can use %s as it is; "+
		"for Pinky on the iPhone to run tasks on the phone by itself, it needs the app LocalDevVPN. "+
		"LocalDevVPN is no longer in the App Store: if you downloaded it before, download it again "+
		"from the App Store's Purchased list (tap your account, then Purchased). "+
		"Then set Tunnel IP to %s and Device IP to %s in its Settings › Network Configuration, and tap Connect. "+
		"With a paid Apple Developer account, Pinky installs its full build instead, with its own VPN and no need for LocalDevVPN.\n",
		phone, LocalDevVPNTunnelIP, LocalDevVPNDeviceIP)
}

// appBuildArgs builds the kit's scheme for the phone, signed for team.
// updates lets Xcode ask Apple for profiles (and the App IDs with their
// capabilities) and register the phone.
func appBuildArgs(kit, dd, udid, team, scheme string, updates bool) []string {
	args := []string{"build",
		"-project", filepath.Join(kit, "Pinky.xcodeproj"),
		"-scheme", scheme,
		"-configuration", "Debug",
		"-destination", "id=" + udid,
		"-derivedDataPath", dd}
	if updates {
		args = append(args, "-allowProvisioningUpdates", "-allowProvisioningDeviceRegistration")
	}
	return append(args,
		"CODE_SIGN_STYLE=Automatic",
		"DEVELOPMENT_TEAM="+team,
		"PINKY_BUNDLE_ID="+appBundleID(team))
}

// hostApp makes app WebDriverAgent's host: the test bundle from the
// runner's PlugIns into the app's, the mark Pinky finds it by, and the
// background mode Xcode's runner has (ios/build.sh's embed_wda does the
// same for a build from source).
func hostApp(app, runner string) error {
	src := filepath.Join(runner, "PlugIns", wdaTestBundle)
	if _, err := os.Stat(src); err != nil {
		return fmt.Errorf("the runner has no test bundle: %w", err)
	}
	dst := filepath.Join(app, "PlugIns", wdaTestBundle)
	if err := os.RemoveAll(dst); err != nil {
		return err
	}
	if err := copyTree(src, dst); err != nil {
		return err
	}
	info, format, err := readInfo(app)
	if err != nil {
		return err
	}
	markHost(info)
	b, err := plist.Marshal(info, format)
	if err != nil {
		return err
	}
	return writeAtomic(filepath.Join(app, "Info.plist"), b)
}

// markHost gives an app's Info.plist the host's mark and the background
// mode "continuous", keeping the modes it has.
func markHost(info map[string]any) {
	info[wdaHostKey] = true
	modes, _ := info["UIBackgroundModes"].([]any)
	for _, m := range modes {
		if m == "continuous" {
			return
		}
	}
	info["UIBackgroundModes"] = append(modes, "continuous")
}

// copyTree copies a folder of regular files, folders and symbolic links
// (a framework's), keeping the executable bits.
func copyTree(src, dst string) error {
	return filepath.Walk(src, func(p string, fi os.FileInfo, err error) error {
		if err != nil {
			return err
		}
		rel, err := filepath.Rel(src, p)
		if err != nil {
			return err
		}
		target := filepath.Join(dst, rel)
		switch {
		case fi.Mode()&os.ModeSymlink != 0:
			l, err := os.Readlink(p)
			if err != nil {
				return err
			}
			return os.Symlink(l, target)
		case fi.IsDir():
			return os.MkdirAll(target, 0o755)
		}
		if err := copyFile(p, target); err != nil {
			return err
		}
		return os.Chmod(target, fi.Mode().Perm())
	})
}

// signHosted signs the test bundle in app and its frameworks with the
// identity whose certificate has this SHA-1, as Xcode signs a test bundle:
// no entitlements. resignApp then signs the app around them.
func signHosted(ctx context.Context, x xcode, identity, app string) error {
	test := filepath.Join(app, "PlugIns", wdaTestBundle)
	parts, _ := filepath.Glob(filepath.Join(test, "Frameworks", "*"))
	for _, p := range append(parts, test) {
		cmd := exec.CommandContext(ctx, "/usr/bin/codesign", "--force", "--sign", identity, "--timestamp=none", p)
		cmd.Env = x.env()
		if b, err := cmd.CombinedOutput(); err != nil {
			return fmt.Errorf("codesign %s: %v: %s", filepath.Base(p), err, strings.TrimSpace(string(b)))
		}
	}
	return nil
}

// hostXctestrun writes, from the runner's xctestrun, one that runs WDA's
// test with Pinky's app as its host: app, a folder in products, with
// bundle id id and executable exe. xcodebuild test-without-building
// installs the app with it and runs the test there.
func hostXctestrun(src, dst, appRel, id, exe string) error {
	b, err := os.ReadFile(src)
	if err != nil {
		return err
	}
	var doc map[string]any
	format, err := plist.Unmarshal(b, &doc)
	if err != nil {
		return fmt.Errorf("reading %s: %w", filepath.Base(src), err)
	}
	host := "__TESTROOT__/" + filepath.ToSlash(appRel)
	found := false
	for k, v := range doc {
		t, ok := v.(map[string]any)
		if !ok || strings.HasPrefix(k, "__") {
			continue
		}
		found = true
		t["TestHostPath"] = host
		t["TestHostBundleIdentifier"] = id
		t["DependentProductPaths"] = []any{host, host + "/PlugIns/" + wdaTestBundle}
		t["ProcessNamesForCrashReportCollection"] = []any{exe}
		t["BundleIdentifiersForCrashReportEmphasis"] = []any{id}
	}
	if !found {
		return fmt.Errorf("%s names no test", filepath.Base(src))
	}
	out, err := plist.Marshal(doc, format)
	if err != nil {
		return err
	}
	return os.WriteFile(dst, out, 0o644)
}

// certSHA1 is the SHA-1 of the certificate an app was signed with, which
// names the identity to sign it again with.
func certSHA1(ctx context.Context, x xcode, app string) (string, error) {
	tmp, err := os.MkdirTemp("", "pinky-cert-")
	if err != nil {
		return "", err
	}
	defer os.RemoveAll(tmp)
	der, err := extractCert(ctx, x, app, tmp)
	if err != nil {
		return "", err
	}
	return sha1Hex(der), nil
}

// pinkyAppIn is the app Xcode built for scheme in a derived data folder.
func pinkyAppIn(dd, scheme string) string {
	return filepath.Join(dd, "Build", "Products", "Debug-iphoneos", scheme+".app")
}

// appInstall is what installApp needs from InstallHelper.
type appInstall struct {
	x                xcode
	xr               xcodeRunner
	out              io.Writer
	client           *http.Client
	cache, tmp       string // Pinky's WebDriverAgent folder, a scratch folder
	udid, team       string
	runner, products string // the built and signed runner, its Products folder
	local            bool
	testArgs         func(xctestrun string) []string // also tells the person
	start            func(args []string) (string, error)
	// progress hears driver.HelperLite once Xcode built the lite build;
	// nil for none.
	progress func(driver.HelperStep)
}

// installApp builds Pinky's app from the kit, makes it WDA's host, signs
// it and installs it by starting WDA in it. It returns the app's bundle id
// and the profile that signs it. errNoKit and every other error leave the
// helper to InstallHelper.
func installApp(ctx context.Context, a appInstall) (string, provisioningProfile, error) {
	runnerRun := xctestrun(a.products)
	if runnerRun == "" {
		return "", provisioningProfile{}, errors.New("the runner's build has no xctestrun")
	}
	kit, err := iphoneKit(ctx, a.client, a.cache, a.tmp)
	if err != nil {
		return "", provisioningProfile{}, err
	}
	var app, scheme, tail string
	for _, s := range appSchemes {
		dd := filepath.Join(a.tmp, "app-"+s)
		fmt.Fprintf(a.out, "Building Pinky's iPhone app (%s) for team %s.\n", s, a.team)
		tail, err = a.xr.run(ctx, driver.HelperBuilding, appBuildArgs(kit, dd, a.udid, a.team, s, false), nil)
		if err != nil && ctx.Err() == nil && !a.local && needsProvisioning(tail) {
			tail, err = a.xr.run(ctx, driver.HelperBuilding, appBuildArgs(kit, dd, a.udid, a.team, s, true), nil)
		}
		if err == nil {
			app, scheme = pinkyAppIn(dd, s), s
			if s == liteScheme && a.progress != nil {
				a.progress(driver.HelperLite)
			}
			break
		}
		if ctx.Err() != nil {
			return "", provisioningProfile{}, ctx.Err()
		}
		fmt.Fprintf(a.out, "Xcode could not build %s: %s\n", s, xcodeErrors(tail))
	}
	if app == "" {
		return "", provisioningProfile{}, errors.New("Xcode could not build Pinky's iPhone app")
	}
	profile, err := embeddedProfile(app)
	if err != nil {
		return "", provisioningProfile{}, fmt.Errorf("reading the profile Xcode signed the app with: %w", err)
	}
	if !profile.runsOn(a.udid) {
		return "", provisioningProfile{}, fmt.Errorf("the profile Xcode signed the app with, %q, does not include the phone", profile.Name)
	}
	info, _, err := readInfo(app)
	if err != nil {
		return "", provisioningProfile{}, err
	}
	id, _ := info["CFBundleIdentifier"].(string)
	exe, _ := info["CFBundleExecutable"].(string)
	if id == "" || exe == "" {
		return "", provisioningProfile{}, errors.New("the app Xcode built has no bundle id")
	}
	cert, err := certSHA1(ctx, a.x, app)
	if err != nil {
		return "", provisioningProfile{}, err
	}
	if err := hostApp(app, a.runner); err != nil {
		return "", provisioningProfile{}, fmt.Errorf("putting WebDriverAgent into the app: %w", err)
	}
	if err := signHosted(ctx, a.x, cert, app); err != nil {
		return "", provisioningProfile{}, fmt.Errorf("signing WebDriverAgent in the app: %w", err)
	}
	if err := resignApp(ctx, a.x, app); err != nil {
		return "", provisioningProfile{}, fmt.Errorf("signing the app again: %w", err)
	}
	// The app beside the runner, so the xctestrun names both from
	// __TESTROOT__ (the Products folder).
	rel := filepath.Join("Debug-iphoneos", scheme+".app")
	dst := filepath.Join(a.products, rel)
	if err := os.RemoveAll(dst); err != nil {
		return "", provisioningProfile{}, err
	}
	if err := os.Rename(app, dst); err != nil {
		return "", provisioningProfile{}, err
	}
	// Beside the runner's xctestrun, read before this one is there: Xcode
	// resolves __TESTROOT__ to the folder an xctestrun is in.
	final := filepath.Join(a.products, "PinkyHost.xctestrun")
	if err := hostXctestrun(runnerRun, final, rel, id, exe); err != nil {
		return "", provisioningProfile{}, err
	}
	defer os.Remove(final)
	tail, err = a.start(a.testArgs(final))
	if errors.Is(err, errHelperUp) {
		return id, profile, nil
	}
	if err == nil {
		err = fmt.Errorf("the test ended before WebDriverAgent answered: %s", xcodeErrors(tail))
	}
	return "", provisioningProfile{}, err
}
