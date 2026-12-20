package android

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"net"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/DIYgod/pinky/internal/driver"
	"github.com/DIYgod/pinky/internal/driver/android/adb"
	"github.com/DIYgod/pinky/internal/driver/android/companion"
)

// adbRunner lets the companion client use the driver's adb client instead
// of the adb command-line tool.
type adbRunner struct {
	c      *adb.Client
	serial string
}

// Shell implements companion.Runner; a non-zero exit status is an error.
func (r adbRunner) Shell(ctx context.Context, cmd string) (string, error) {
	res, err := r.c.Run(ctx, r.serial, cmd)
	if err != nil {
		return "", wrapErr(err)
	}
	if res.ExitCode != 0 {
		msg := strings.TrimSpace(string(res.Stderr))
		if msg == "" {
			msg = strings.TrimSpace(string(res.Stdout))
		}
		return string(res.Stdout), fmt.Errorf("adb shell %s: exit status %d: %s", firstWord(cmd), res.ExitCode, msg)
	}
	return string(res.Stdout), nil
}

// Forward implements companion.Runner.
func (r adbRunner) Forward(ctx context.Context, remote string) (string, error) {
	local, err := r.c.Forward(ctx, r.serial, "tcp:0", remote, false)
	if err != nil {
		return "", wrapErr(err)
	}
	return net.JoinHostPort("127.0.0.1", strings.TrimPrefix(local, "tcp:")), nil
}

// RemoveForward implements companion.Runner.
func (r adbRunner) RemoveForward(ctx context.Context, local string) error {
	_, port, err := net.SplitHostPort(local)
	if err != nil {
		return err
	}
	return wrapErr(r.c.RemoveForward(ctx, r.serial, "tcp:"+port))
}

// Install implements companion.Runner like `adb install -r`: it pushes the
// APK to a temporary file and installs it with the package manager.
func (r adbRunner) Install(ctx context.Context, apk string) error {
	f, err := os.Open(apk)
	if err != nil {
		return err
	}
	defer f.Close()
	_, _ = r.c.Shell(ctx, r.serial, staleAPKs)
	var b [6]byte
	_, _ = rand.Read(b[:])
	remote := "/data/local/tmp/pinky-companion-" + hex.EncodeToString(b[:]) + ".apk"
	if err := r.c.Push(ctx, r.serial, f, remote, 0o644, time.Now()); err != nil {
		return wrapErr(err)
	}
	res, err := r.c.Run(ctx, r.serial, "pm install -r -t "+remote+"; status=$?; rm -f "+remote+"; exit $status")
	if err != nil {
		return wrapErr(err)
	}
	out := strings.TrimSpace(string(res.Stdout) + " " + string(res.Stderr))
	if res.ExitCode != 0 || !strings.Contains(out, "Success") {
		return fmt.Errorf("android: install %s: %s", filepath.Base(apk), out)
	}
	return nil
}

func firstWord(s string) string {
	if i := strings.IndexByte(s, ' '); i >= 0 {
		return s[:i]
	}
	return s
}

// errNoCompanionAPK means FindCompanionAPK looked everywhere and found none.
var errNoCompanionAPK = errors.New("android: no companion APK found")

// companionAPKCandidates lists where FindCompanionAPK looks, in order.
func companionAPKCandidates() []string {
	var c []string
	if p := os.Getenv("PINKY_COMPANION_APK"); p != "" {
		c = append(c, p)
	}
	if exe, err := os.Executable(); err == nil {
		if real, err := filepath.EvalSymlinks(exe); err == nil {
			exe = real
		}
		dir := filepath.Dir(exe)
		c = append(c,
			filepath.Join(dir, "pinky-android.apk"),
			// Pinky.app/Contents/MacOS/pinky -> Pinky.app/Contents/Resources
			filepath.Join(dir, "..", "Resources", "pinky-android.apk"),
		)
	}
	if wd, err := os.Getwd(); err == nil {
		c = append(c, filepath.Join(wd, "android", "companion", "app", "build", "outputs", "apk", "debug", "app-debug.apk"))
	}
	return c
}

// FindCompanionAPK returns the companion APK to install: $PINKY_COMPANION_APK,
// then pinky-android.apk next to the executable, then
// ../Resources/pinky-android.apk relative to it (a macOS app bundle),
// then the debug build under the working directory
// (android/companion/app/build/outputs/apk/debug/app-debug.apk).
func FindCompanionAPK() (string, error) {
	cands := companionAPKCandidates()
	for _, p := range cands {
		if fi, err := os.Stat(p); err == nil && fi.Mode().IsRegular() {
			return filepath.Clean(p), nil
		}
	}
	return "", fmt.Errorf("%w; looked in %s", errNoCompanionAPK, strings.Join(cands, ", "))
}

// CompanionInstall says what SetUpCompanion or ReplaceCompanion did.
type CompanionInstall struct {
	APK       string            // the bundled APK compared or installed
	Bundled   companion.Version // its version; zero when it has no version file
	Before    companion.Version // the installed version before; zero when it was missing
	Installed bool              // the APK was installed
	// Replaced: an installed build signed with another key was removed,
	// all of its data with it, and the APK installed (ReplaceCompanion
	// only: SetUpCompanion never removes anything). OldPublicKey: that
	// build was signed with the old public key. Removed: the build was
	// removed, and the APK then did not install, so the phone has none.
	Replaced, OldPublicKey, Removed bool
}

// CompanionState implements driver.CompanionInstaller: missing (or no_apk
// when Pinky has no APK to install either, or old_android when the phone's
// Android is too old for it); newer_elsewhere when the
// installed build is signed with another key, as below, and newer than the
// bundled APK (newerElsewhere); public_key when the installed
// build is signed with the public key of the builds until 2026-11-08 and
// the bundled APK with another; signed_elsewhere when it is signed with
// another key, as the certificate of its APK on the phone shows where
// dumpsys does not show the bundled APK's signer (checkSigner), or refused
// an update in place as signed with one where that certificate could not
// be read (refusedInPlace); outdated when the
// installed versionCode is lower than the bundled APK's; on when its
// accessibility service is on now (an agent works, or the person turned
// it on), manual_on instead on a phone where only the person can turn it
// on, which then stays on until they turn it off; manual when it is off
// and the phone did not keep the driver's last change to its accessibility
// settings, so only the person can turn it on; off when it is off and did
// not come on the last time the driver tried; ready otherwise: Pinky turns
// it on while an agent works.
func (d *Device) CompanionState(ctx context.Context) (driver.CompanionState, error) {
	c := d.newCompanion()
	defer c.Close()
	b, installed, err := c.InstalledPackage(ctx)
	if err != nil {
		return "", wrapErr(err)
	}
	apk, apkErr := FindCompanionAPK()
	if !installed {
		if apkErr != nil {
			return driver.CompanionNoAPK, nil
		}
		if d.tooOldForCompanion() {
			return driver.CompanionOldAndroid, nil
		}
		return driver.CompanionMissing, nil
	}
	if apkErr == nil {
		if _, bundled, err := apkVersion(apk); err == nil {
			inst, _ := d.checkSigner(ctx, c, b, bundled)
			switch {
			case d.newerElsewhere(inst, bundled):
				return driver.CompanionNewerElsewhere, nil
			case inst.SignedElsewhere(bundled) && inst.Signer == companion.OldPublicSigner:
				return driver.CompanionPublicKey, nil
			case d.signedElsewhere(inst, bundled):
				return driver.CompanionSignedElsewhere, nil
			case inst.Code > 0 && inst.Code < bundled.Code:
				return driver.CompanionOutdated, nil
			}
		}
	}
	manual := d.companionManualPhone()
	on := driver.CompanionOn
	if manual {
		on = driver.CompanionManualOn
	}
	if d.companionInUse() {
		return on, nil
	}
	listed, err := c.Enabled(ctx)
	if err != nil {
		return "", wrapErr(err)
	}
	if listed {
		pctx, cancel := context.WithTimeout(ctx, 2*time.Second)
		defer cancel()
		if _, err := c.Ping(pctx); err == nil {
			if manual {
				// The person just turned it on, maybe with no task in
				// sight: keep the app's backstop from turning it off a
				// minute after the last computer left.
				d.keepOn(pctx, c)
			}
			return on, nil
		}
		if ctx.Err() != nil {
			return "", ctx.Err()
		}
	}
	if d.companionManual() {
		return driver.CompanionManual, nil
	}
	if d.companionFailure() != nil {
		return driver.CompanionOff, nil
	}
	return driver.CompanionReady, nil
}

// InstallCompanion implements driver.CompanionInstaller with SetUpCompanion.
func (d *Device) InstallCompanion(ctx context.Context) error {
	_, err := d.SetUpCompanion(ctx, false)
	return err
}

// ReplaceCompanion implements driver.CompanionReplacer: SetUpCompanion,
// except that a build signed with another key is removed, all of the app's
// data with it, and the APK installed in its place, once the phone took
// the APK over USB (installCompanionAPK). The client calls it only once
// the person confirmed that. A newer build signed with another key it
// leaves as it is, with driver.ErrNewerElsewhere (newerElsewhere).
func (d *Device) ReplaceCompanion(ctx context.Context) (driver.CompanionReplace, error) {
	res, err := d.setUpCompanion(ctx, false, true)
	r := driver.CompanionReplace{From: versionLine(res.Before), Replaced: res.Replaced, OldPublicKey: res.OldPublicKey, Removed: res.Removed}
	switch {
	case res.Installed:
		r.To = versionLine(res.Bundled)
	case !res.Removed:
		r.To = r.From
	}
	return r, err
}

// SetUpCompanion installs the bundled companion APK when the phone has none
// or an older build (or, with force, any build that differs from it), and
// checks that its accessibility service comes on, keeping the person's
// other services. It is for setup only, when the person asks: the driver
// never installs anything by itself. It never removes an installed build:
// one signed with another key, which Android does not update in place, is
// left as it is, with driver.ErrNeedsReplace (ReplaceCompanion replaces
// it), or driver.ErrNewerElsewhere when it is newer than the APK too. On
// phones whose Google Play Protect checks adb installs, the phone
// asks the person to allow the app, and the install waits for the answer,
// up to ctx. The service goes off again a few seconds later, unless an
// agent works on the phone (Pinky turns it on only while one does) or it
// stays on as after a task (companionKept), for Pinky on the phone, say.
func (d *Device) SetUpCompanion(ctx context.Context, force bool) (CompanionInstall, error) {
	return d.setUpCompanion(ctx, force, false)
}

// setUpCompanion is SetUpCompanion, and with replace ReplaceCompanion.
// pinky.log gets a line about what it did (logCompanionRun): the person's
// Install, Update or Reinstall, from the app or `pinky companion install`.
func (d *Device) setUpCompanion(ctx context.Context, force, replace bool) (res CompanionInstall, err error) {
	run := &companionRun{path: "install", start: time.Now()}
	if replace {
		run.path = "reinstall"
	}
	defer func() { d.logCompanionRun(run, setUpOutcome(run, res, err)) }()
	c := d.newCompanion()
	defer c.Close()
	b, installed, err := c.InstalledPackage(ctx)
	if err != nil {
		return res, wrapErr(err)
	}
	run.read, run.installed, run.before = true, installed, b
	if installed && !replace {
		run.path = "update"
	}
	apk, apkErr := FindCompanionAPK()
	res.APK = apk
	run.apkErr = apkErr
	if apkErr == nil {
		_, res.Bundled, run.apkErr = apkVersion(apk)
	}
	run.bundled = res.Bundled
	if installed {
		res.Before, run.check = d.checkSigner(ctx, c, b, res.Bundled)
	}
	need := !installed || res.Bundled.Code > 0 && res.Before.Code < res.Bundled.Code || d.signedElsewhere(res.Before, res.Bundled)
	if !need && force && apkErr == nil {
		local, err := fileSHA256(apk)
		if err != nil {
			return res, err
		}
		remote, err := c.InstalledSHA256(ctx)
		need = err != nil || remote != local
	}
	if need {
		if apkErr != nil {
			return res, fmt.Errorf("%w: %w", apkErr, driver.ErrUnsupported)
		}
		if !installed && d.tooOldForCompanion() {
			return res, fmt.Errorf("android: Pinky on the phone needs Android 10 or later; this phone runs Android %s: %w",
				d.info.OSVersion, driver.ErrUnsupported)
		}
		if err := d.installCompanionAPK(ctx, c, apk, installed, replace, &res); err != nil {
			return res, err
		}
	}
	run.service = true
	return res, d.tryCompanion(ctx)
}

// tooOldForCompanion says whether the phone's Android is older than the
// companion app needs, so installing it would fail (INSTALL_FAILED_OLDER_SDK).
// An unknown level (0) is not too old.
func (d *Device) tooOldForCompanion() bool {
	return d.props.SDK > 0 && d.props.SDK < companion.MinSDK
}

// tryCompanion turns the service on through the driver's own link, as a
// task would, so that a phone that refuses (settings changes over USB)
// says so now; it goes off again a few seconds later unless an agent works.
func (d *Device) tryCompanion(ctx context.Context) error {
	k := &d.comp
	k.mu.Lock()
	defer k.mu.Unlock()
	k.checked, k.retryAt = false, time.Time{}
	if k.on {
		k.evMu.Lock()
		live := k.live
		k.evMu.Unlock()
		if live {
			return nil
		}
		d.companionOffLocked("its event stream ended")
	}
	if err := d.companionOnLocked(ctx); err != nil {
		if ctx.Err() == nil {
			d.cfg.logf("android: %s: setting up the companion: %v", d.info.ID, err)
		}
		var cause error = err
		if f := k.failed; f != nil {
			cause = f
		}
		return wrapErr(cause)
	}
	return nil
}

// installCompanionAPK installs the APK, over the installed build if there
// is one (installed, res.Before). A build signed with another key, known
// to be or found so by the install (INSTALL_FAILED_UPDATE_INCOMPATIBLE), is
// left as it is, with driver.ErrNeedsReplace, unless replace: then the
// install over it is the check that the phone takes the APK over USB, as
// Android refuses an update for its key only after the install's other
// checks (Google Play Protect's, and the phone's own rules for installs
// over USB, such as Xiaomi's Install via USB). Any other refusal ends it
// with nothing removed; only that one has replaceCompanion remove the
// build and install the APK. A newer build signed with another key
// (newerElsewhere) is left as it is, with driver.ErrNewerElsewhere: before
// the install where Pinky knows it, else once the install over it says
// INSTALL_FAILED_VERSION_DOWNGRADE, which Android checks first.
func (d *Device) installCompanionAPK(ctx context.Context, c *companion.Client, apk string, installed, replace bool, res *CompanionInstall) error {
	before, bundled := res.Before, res.Bundled
	if installed && d.newerElsewhere(before, bundled) {
		return fmt.Errorf("android: the installed companion %s is newer than the bundled %s and signed with %s: %w",
			versionLine(before), versionLine(bundled), signerLine(before.Signer), driver.ErrNewerElsewhere)
	}
	elsewhere := installed && d.signedElsewhere(before, bundled)
	if elsewhere && !replace {
		return fmt.Errorf("android: the installed companion is signed with %s: %w", signerLine(before.Signer), driver.ErrNeedsReplace)
	}
	if elsewhere {
		// Not a reason to stop: the person is at the phone, having just
		// confirmed, and the check is whether the install below passes.
		if asks, why := installAsks(ctx, d.companionRunner()); asks {
			d.cfg.logf("android: %s: %s; the phone may ask the person to allow the install, before Pinky removes anything", d.info.ID, why)
		}
	}
	// The app's process goes away during the install: close the driver's
	// link to it first, as UpdateCompanion does, while the app still
	// answers. Closed afterwards, with the new process still starting,
	// nobody would answer that Pinky on the phone keeps the service on, and
	// the service would go off, and on-phone mode with it.
	d.companionOff("updating the app")
	err := c.Install(ctx, apk)
	if installed && replace && downgrade(err) {
		// Newer than dumpsys showed, installed meanwhile say: Android
		// refused it before its other checks, so the install did not show
		// that the phone takes the APK, and nothing is removed.
		return fmt.Errorf("%w: %w", err, driver.ErrNewerElsewhere)
	}
	if installed && incompatible(err) {
		d.noteRefusedInPlace(before, bundled)
		if !replace {
			return fmt.Errorf("%w: %w", err, driver.ErrNeedsReplace)
		}
		// In pinky.log before the uninstall, should Pinky stop while it
		// runs: the line about the reinstall comes once it ended.
		d.cfg.infof("android: %s: the phone takes the companion APK but not over the installed one, signed with %s: removing that, and its data, as the person confirmed", d.info.ID, signerLine(before.Signer))
		if err := d.replaceCompanion(ctx, c, apk, res); err != nil {
			return err
		}
		res.Replaced = true
		res.OldPublicKey = before.Signer == companion.OldPublicSigner
		err = nil
	}
	if err != nil {
		return wrapErr(err)
	}
	res.Installed = true
	d.forgetSigner()
	return nil
}

// incompatible reports whether an install failed because the installed
// build is signed with another key, which Android updates only with a
// build signed with the same.
func incompatible(err error) bool {
	return err != nil && strings.Contains(err.Error(), "INSTALL_FAILED_UPDATE_INCOMPATIBLE")
}

// downgrade reports whether an install failed because the installed build
// is newer than the APK.
func downgrade(err error) bool {
	return err != nil && strings.Contains(err.Error(), "INSTALL_FAILED_VERSION_DOWNGRADE")
}

// newerElsewhere reports whether the installed build inst, with the signer
// checkSigner gives, is signed with another key than the bundled one
// (signedElsewhere) and is newer than it, as a build from newer source is
// (driver.CompanionNewerElsewhere). Android checks an install for a
// downgrade before anything else (in AOSP, verifyReplacingVersionCode at
// the start of the install's copy stage, before the verifier, Google Play
// Protect's among them, and before the signatures), so an install over it
// says INSTALL_FAILED_VERSION_DOWNGRADE whatever else the phone would
// refuse, and cannot show that the phone takes the APK: Pinky removes
// nothing. pm install -d lets a downgrade through only on debuggable
// builds of Android or over a debuggable app, which leaves the phones
// people use, so Pinky does not try it.
func (d *Device) newerElsewhere(inst, bundled companion.Version) bool {
	return bundled.Code > 0 && inst.Code > bundled.Code && d.signedElsewhere(inst, bundled)
}

// signedElsewhere reports whether the installed build inst, with the signer
// checkSigner gives, is signed with another key than the bundled one: as
// its certificate shows, or as an update in place found where that could
// not be read (refusedInPlace).
func (d *Device) signedElsewhere(inst, bundled companion.Version) bool {
	return inst.SignedElsewhere(bundled) || d.refusedInPlace(inst, bundled)
}

// refusedInPlace reports whether the installed build inst refused an
// update in place to the bundled build as signed with another key, which
// Android did not show (noteRefusedInPlace). A build installed since, by
// hand say, or another bundled APK, starts afresh.
func (d *Device) refusedInPlace(inst, bundled companion.Version) bool {
	k := &d.comp
	k.mu.Lock()
	defer k.mu.Unlock()
	return k.incompatibleWith != (companion.Version{}) && k.incompatible == inst && k.incompatibleWith == bundled
}

// noteRefusedInPlace remembers that the installed build inst refused an
// update in place to the bundled build as signed with another key.
func (d *Device) noteRefusedInPlace(inst, bundled companion.Version) {
	if bundled == (companion.Version{}) {
		return
	}
	k := &d.comp
	k.mu.Lock()
	k.incompatible, k.incompatibleWith = inst, bundled
	k.mu.Unlock()
}

// signerCheck is what the certificate of the installed build's APK on the
// phone said, for the build dumpsys showed (code, updated, and sigs, its
// signatures= line).
type signerCheck struct {
	code          int
	updated, sigs string
	at            time.Time
	signer        string // the certificate's signer (companion.SignerName); "" when it could not be read
	err           error  // why it could not be read
}

// signerRetry is how long a check that could not read the certificate
// stands before the next one tries again.
const signerRetry = 10 * time.Minute

// checkSigner returns the installed build inst's version with the signer
// the driver goes by, and the check of its certificate behind that, nil
// when there was none. Where dumpsys shows the bundled APK's signer, that
// one. Where it shows another, or none in the form Pinky reads, the
// certificate of the installed APK on the phone decides
// (companion.InstalledCertificate): an Android preview printed its signer
// in another form (issue #279), and taking that for another key offers a
// reinstall, which deletes the app's data, where an update in place keeps
// it. When the certificate cannot be read, the signer is unknown (""), not
// another key: an update or install then tries in place, and Android's
// refusal for the key tells (refusedInPlace). The check stands for the
// build it read until dumpsys shows another or the app is installed or
// removed (forgetSigner), and one that could not read for signerRetry.
func (d *Device) checkSigner(ctx context.Context, c *companion.Client, inst companion.InstalledBuild, bundled companion.Version) (companion.Version, *signerCheck) {
	v := inst.Version
	if bundled.Signer == "" || v.Signer == bundled.Signer {
		return v, nil
	}
	k := &d.comp
	k.signerMu.Lock()
	defer k.signerMu.Unlock()
	chk := k.signer
	if chk == nil || chk.code != inst.Code || chk.updated != inst.Updated || chk.sigs != inst.Signatures ||
		chk.err != nil && time.Since(chk.at) > signerRetry {
		cert, err := c.InstalledCertificate(ctx)
		chk = &signerCheck{code: inst.Code, updated: inst.Updated, sigs: inst.Signatures, at: time.Now(), err: err}
		if err == nil {
			chk.signer = companion.SignerName(cert)
		}
		if err == nil || ctx.Err() == nil {
			k.signer = chk
			d.logSignerCheck(inst, bundled, chk)
		}
	}
	v.Signer = chk.signer
	return v, chk
}

// logSignerCheck logs what a new check of the installed build's
// certificate found, with dumpsys's signatures= line as it printed it, in
// pinky.log at any level (Config.Infof): what decides between an update in
// place and a reinstall that deletes the app's data belongs there.
func (d *Device) logSignerCheck(inst companion.InstalledBuild, bundled companion.Version, chk *signerCheck) {
	switch {
	case chk.err != nil:
		d.cfg.infof("android: %s: could not read the certificate of the installed companion %s on the phone (%v); dumpsys shows %s; trying updates in place, which Android refuses for another key",
			d.info.ID, versionLine(inst.Version), chk.err, sigsLine(inst.Signatures))
	case chk.signer == bundled.Signer:
		d.cfg.infof("android: %s: warning: dumpsys shows %s for the installed companion %s, but its APK is signed with %s, as the bundled build is: updating it in place",
			d.info.ID, sigsLine(inst.Signatures), versionLine(inst.Version), signerLine(chk.signer))
	default:
		d.cfg.infof("android: %s: the installed companion %s is signed with %s (dumpsys shows %s), the bundled build with %s",
			d.info.ID, versionLine(inst.Version), signerLine(chk.signer), sigsLine(inst.Signatures), signerLine(bundled.Signer))
	}
}

// forgetSigner drops the check of the installed build's certificate, once
// the app was installed or removed.
func (d *Device) forgetSigner() {
	k := &d.comp
	k.signerMu.Lock()
	k.signer = nil
	k.signerMu.Unlock()
}

// sigsLine is dumpsys's signatures= line for the log, cut short.
func sigsLine(s string) string {
	switch {
	case s == "":
		return "no signatures line"
	case len(s) > 300:
		return strconv.Quote(s[:300] + "...")
	}
	return strconv.Quote(s)
}

// replaceCompanion removes the installed build and installs the APK, once
// the person confirmed it (ReplaceCompanion) and the phone took the APK
// over USB (installCompanionAPK). The service goes off first, so that
// Android does not rewrite the person's accessibility setting when the
// package goes. The uninstall deletes all of the app's data, and nothing
// brings it back (the app allows no backups): the model keys the person
// saved, their schedules, past tasks, the notes Pinky keeps across tasks
// and the rest of what they set on the phone, on-phone mode among it. An
// update in place keeps all of it. When the build is gone and the APK
// then does not install, res.Removed says so: the phone has no app now.
func (d *Device) replaceCompanion(ctx context.Context, c *companion.Client, apk string, res *CompanionInstall) error {
	d.companionOff("replacing the app")
	if err := c.ForceDisable(ctx); err != nil {
		return wrapErr(err)
	}
	err := c.Uninstall(ctx)
	d.forgetSigner()
	if err != nil {
		// It may have gone all the same, as when the connection dropped
		// before pm answered.
		if _, still, verr := c.InstalledVersion(ctx); verr == nil && !still {
			res.Removed = true
		}
		return wrapErr(err)
	}
	if err := c.Install(ctx, apk); err != nil {
		res.Removed = true
		return wrapErr(err)
	}
	k := &d.comp
	k.mu.Lock()
	k.checked, k.retryAt = false, time.Time{}
	k.incompatible, k.incompatibleWith = companion.Version{}, companion.Version{}
	k.mu.Unlock()
	return nil
}

// signerLine names a signer for the log.
func signerLine(s string) string {
	switch s {
	case "":
		return "unknown key"
	case companion.OldPublicSigner:
		return "the old public key"
	}
	return "key " + s
}

// companionRun is one install, update or reinstall of the companion app,
// as far as it got, for the line pinky.log keeps about it
// (logCompanionRun).
type companionRun struct {
	path      string // "install", "update" or "reinstall" (the person's), or "automatic update"
	start     time.Time
	read      bool // dumpsys answered
	installed bool // and showed a build installed, before
	before    companion.InstalledBuild
	check     *signerCheck // the check of its certificate; nil when none was made
	bundled   companion.Version
	apkErr    error // why there is no bundled APK, or no version of it
	service   bool  // the install was done or needless, and the service's check followed
}

// What an install, update or reinstall of the companion app did, as
// pinky.log says it; ranFailed says how one failed otherwise.
const (
	ranInstalled   = "installed afresh"
	ranUpdated     = "updated in place, keeping its data"
	ranReplaced    = "replaced: removed the installed build, signed with another key, and its data with it, and installed the bundled one"
	ranLeft        = "left as it is: signed with another key, so only a reinstall, which deletes its data, replaces it"
	ranNewer       = "left as it is: a newer build signed with another key, which Android does not replace with an older one, so Pinky removes nothing"
	ranRemoved     = "removed the installed build, and its data with it, and the bundled one did not install"
	ranUpToDate    = "nothing to install: the phone has this build or a newer one"
	ranNoAPK       = "nothing installed: Pinky has no bundled build to install"
	ranNeedsPerson = "not tried: the phone may ask the person to allow the install"
	ranBusy        = "not tried: the driver is using the app"
)

// installCodeRE is Android's code for an install it refused, as pm prints
// it: "Failure [INSTALL_FAILED_USER_RESTRICTED: Install canceled by user]".
var installCodeRE = regexp.MustCompile(`\bINSTALL_[A-Z0-9_]+`)

// ranFailed says how an install, update or reinstall failed: refused by
// the phone, with Android's code for it, or another error, in its words.
func ranFailed(err error) string {
	if code := installCodeRE.FindString(err.Error()); code != "" {
		return fmt.Sprintf("refused by the phone (%s): %v", code, err)
	}
	return fmt.Sprintf("failed: %v", err)
}

// leftLine is what a run that left the installed build as it is did (s),
// with the phone's refusal where an install over it told: Android's code.
func leftLine(s string, err error) string {
	if code := installCodeRE.FindString(err.Error()); code != "" {
		return fmt.Sprintf("%s (the phone refused the install: %s)", s, code)
	}
	return s
}

// setUpOutcome says what setUpCompanion did; err is its error, which comes
// from the service's check once the install was done or needless.
func setUpOutcome(run *companionRun, res CompanionInstall, err error) string {
	var s string
	switch {
	case res.Removed:
		return fmt.Sprintf("%s: %v", ranRemoved, err)
	case res.Replaced:
		s = ranReplaced
	case res.Installed && !run.installed:
		s = ranInstalled
	case res.Installed:
		s = ranUpdated
	case !run.service && errors.Is(err, driver.ErrNewerElsewhere):
		return leftLine(ranNewer, err)
	case !run.service && errors.Is(err, driver.ErrNeedsReplace):
		return leftLine(ranLeft, err)
	case !run.service && err != nil:
		return ranFailed(err)
	case run.apkErr != nil:
		s = ranNoAPK
	default:
		s = ranUpToDate
	}
	if err != nil {
		s += fmt.Sprintf("; its service then did not come on: %v", err)
	}
	return s
}

// updateOutcome says what UpdateCompanion did.
func updateOutcome(res driver.CompanionUpdate, err error) string {
	switch {
	case res.Updated:
		return ranUpdated
	case errors.Is(err, driver.ErrNewerElsewhere):
		return leftLine(ranNewer, err)
	case errors.Is(err, driver.ErrNeedsReplace):
		return leftLine(ranLeft, err)
	case errors.Is(err, driver.ErrNeedsPerson):
		return ranNeedsPerson
	case errors.Is(err, errCompanionBusy):
		return ranBusy
	case err != nil:
		return ranFailed(err)
	}
	return ranUpToDate
}

// logCompanionRun puts in pinky.log, at any level (Config.Infof), what an
// install, update or reinstall of the companion app did and how long it
// took, with the installed build before (its version, the signer dumpsys
// shows, and its certificate's when Pinky read it) and the bundled one.
// Only Pinky's own app: nothing of the phone's other apps or settings.
func (d *Device) logCompanionRun(run *companionRun, outcome string) {
	took := time.Since(run.start)
	if took >= time.Second {
		took = took.Round(100 * time.Millisecond)
	} else {
		took = took.Round(time.Millisecond)
	}
	d.cfg.infof("android: %s: companion %s in %s: %s; installed before: %s; bundled: %s",
		d.info.ID, run.path, took, outcome, run.beforeLine(), run.bundledLine())
}

// beforeLine is the installed build before, for logCompanionRun: its
// version, the signer dumpsys shows (its signatures= line where Pinky reads
// no signer in it), and what its certificate showed when Pinky read it.
func (run *companionRun) beforeLine() string {
	switch {
	case !run.read:
		return "unknown"
	case !run.installed:
		return "none"
	}
	s := versionLine(run.before.Version) + ", dumpsys: "
	if run.before.Signer != "" {
		s += signerLine(run.before.Signer)
	} else {
		s += sigsLine(run.before.Signatures)
	}
	switch chk := run.check; {
	case chk == nil:
	case chk.err != nil:
		s += fmt.Sprintf(", certificate unreadable (%v)", chk.err)
	default:
		s += ", certificate: " + signerLine(chk.signer)
	}
	return s
}

// bundledLine is the bundled build, for logCompanionRun.
func (run *companionRun) bundledLine() string {
	switch {
	case errors.Is(run.apkErr, errNoCompanionAPK):
		return "none found" // not the folders Pinky looked in: an install that needed it fails with them
	case run.apkErr != nil:
		return fmt.Sprintf("unknown (%v)", run.apkErr)
	case run.bundled == (companion.Version{}):
		return "unknown"
	}
	return versionLine(run.bundled) + ", " + signerLine(run.bundled.Signer)
}

// companionApp is the build of the companion app this Pinky uses: the one
// it carries (the release build in releases, the development build in
// builds from the source), else the release build.
func companionApp() companion.App {
	apk, err := FindCompanionAPK()
	if err != nil {
		return companion.Release
	}
	app, _, err := apkVersion(apk)
	if err != nil {
		return companion.Release
	}
	return app
}

// apkVersion reads a bundled APK's build and version, cached by path, size
// and time.
func apkVersion(apk string) (companion.App, companion.Version, error) {
	fi, err := os.Stat(apk)
	if err != nil {
		return companion.App{}, companion.Version{}, err
	}
	key := fmt.Sprintf("%s|%d|%d", apk, fi.Size(), fi.ModTime().UnixNano())
	apkVersionMu.Lock()
	defer apkVersionMu.Unlock()
	if v, ok := apkVersions[key]; ok {
		return v.app, v.ver, nil
	}
	app, ver, err := companion.APKVersion(apk)
	if err != nil {
		return app, ver, err
	}
	apkVersions[key] = bundledAPK{app, ver}
	return app, ver, nil
}

type bundledAPK struct {
	app companion.App
	ver companion.Version
}

var (
	apkVersionMu sync.Mutex
	apkVersions  = map[string]bundledAPK{}
)

func fileSHA256(path string) (string, error) {
	f, err := os.Open(path)
	if err != nil {
		return "", err
	}
	defer f.Close()
	h := sha256.New()
	if _, err := io.Copy(h, f); err != nil {
		return "", err
	}
	return hex.EncodeToString(h.Sum(nil)), nil
}

var (
	_ driver.CompanionInstaller = (*Device)(nil)
	_ driver.CompanionReplacer  = (*Device)(nil)
)
