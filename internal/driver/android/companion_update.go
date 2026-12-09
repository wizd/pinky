package android

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/DIYgod/pinky/internal/driver"
	"github.com/DIYgod/pinky/internal/driver/android/companion"
)

// UpdateCompanion implements driver.CompanionUpdater: it installs the
// bundled companion APK over an older installed build, as `pm install -r`
// does, without asking anyone. A build signed with another key, such as
// one signed with the public key every build had until 2026-11-08, cannot
// be updated in place: it is left as it is, with driver.ErrNeedsReplace,
// before anything happens when the certificate of its APK on the phone
// shows the key (checkSigner), else once the install refuses it
// (refusedInPlace). Only a reinstall the person
// confirms replaces it (ReplaceCompanion), as that deletes the app's data;
// one that is newer than the bundled build too is left with
// driver.ErrNewerElsewhere, which not even that replaces (newerElsewhere).
// The service is off afterwards, as after any task: Pinky turns it on
// while an agent works on the phone, and the person may be using the phone
// now. It stays on where the end of a task would leave it on: Pinky on the
// phone keeps it on (on-phone mode), another client uses it, or the person
// turned it on on a phone where only they can (manual). It refuses with
// driver.ErrNeedsPerson when the phone would show a dialog (Google Play
// Protect checks adb installs), and does nothing while the driver has the
// service on. pinky.log gets a line about what it did (logCompanionRun).
func (d *Device) UpdateCompanion(ctx context.Context) (res driver.CompanionUpdate, err error) {
	run := &companionRun{path: "automatic update", start: time.Now()}
	defer func() { d.logCompanionRun(run, updateOutcome(res, err)) }()
	c := d.newCompanion()
	defer c.Close()
	b, installed, err := c.InstalledPackage(ctx)
	if err != nil {
		return res, wrapErr(err)
	}
	run.read, run.installed, run.before = true, installed, b
	if !installed {
		return res, fmt.Errorf("the companion app is not installed: %w", driver.ErrUnsupported)
	}
	apk, err := FindCompanionAPK()
	if err != nil {
		run.apkErr = err
		return res, fmt.Errorf("%w: %w", err, driver.ErrUnsupported)
	}
	_, bundled, err := apkVersion(apk)
	if err != nil {
		run.apkErr = err
		return res, err
	}
	run.bundled = bundled
	before, chk := d.checkSigner(ctx, c, b, bundled)
	run.check = chk
	res.From, res.To = versionLine(before), versionLine(bundled)
	if d.signedElsewhere(before, bundled) {
		res.To = res.From
		if d.newerElsewhere(before, bundled) {
			return res, fmt.Errorf("android: the installed companion is newer than the bundled one and signed with %s: %w", signerLine(before.Signer), driver.ErrNewerElsewhere)
		}
		return res, fmt.Errorf("android: the installed companion is signed with %s: %w", signerLine(before.Signer), driver.ErrNeedsReplace)
	}
	if before.Code <= 0 || before.Code >= bundled.Code {
		res.To = res.From
		res.ServiceOn, _ = c.Enabled(ctx)
		return res, nil
	}
	if d.companionInUse() {
		return res, errCompanionBusy
	}
	if asks, why := installAsks(ctx, d.companionRunner()); asks {
		return res, fmt.Errorf("%s: %w", why, driver.ErrNeedsPerson)
	}
	// The app's process goes away during the install: close the driver's
	// link to it first, so its reads fall back cleanly, and look at the
	// app afresh afterwards.
	d.companionOff("updating the app")
	if err := c.Install(ctx, apk); err != nil {
		if incompatible(err) {
			// Signed with another key that Android did not show: the
			// app is as it was, and its card asks the person now.
			d.noteRefusedInPlace(before, bundled)
			res.To = res.From
			return res, fmt.Errorf("%w: %w", err, driver.ErrNeedsReplace)
		}
		return res, wrapErr(err)
	}
	res.Updated = true
	d.forgetSigner()
	k := &d.comp
	k.mu.Lock()
	k.checked = false
	k.retryAt = time.Time{}
	k.mu.Unlock()
	// Android keeps a service listed across an update of the same package
	// and binds the new build, which reads on-phone mode back before it
	// answers. One that an older Pinky kept on for good goes off, unless
	// it stays on as at the end of a task (companionKept): Pinky on the
	// phone keeps it on (on-phone mode, which turning it off would turn off
	// too), or another client uses it. The new build answers before Pinky
	// on the phone's core connects to it again, so only on-phone mode
	// itself tells that it is on. On a phone where only the person can
	// turn it on (manual), one they turned on stays on.
	if listed, err := c.Enabled(ctx); err == nil && listed {
		if d.companionManualPhone() {
			if answers(ctx, c, 10*time.Second) {
				d.keepOn(ctx, c)
			}
			res.ServiceOn = true
			d.cfg.logf("android: %s: leaving on the updated companion's service, which the person turned on on a phone where only they can", d.info.ID)
		} else if why := d.keptAfterUpdate(ctx, c); why != "" {
			res.ServiceOn = true
			d.cfg.logf("android: %s: %s; leaving the updated companion's service on", d.info.ID, why)
		} else if err := c.ForceDisable(ctx); err != nil {
			d.cfg.logf("android: %s: turning the updated companion's service off: %v", d.info.ID, err)
			res.ServiceOn = true
		}
	}
	return res, nil
}

// keptAfterUpdate waits up to 10 s for the updated app's service to answer
// and says why it stays on (companionKept), or "" when it goes off.
func (d *Device) keptAfterUpdate(ctx context.Context, c *companion.Client) string {
	if !answers(ctx, c, 10*time.Second) {
		return ""
	}
	return d.companionKept(ctx, c)
}

// answers waits up to max for the companion app's service to answer.
func answers(ctx context.Context, c *companion.Client, max time.Duration) bool {
	deadline := time.Now().Add(max)
	for {
		pctx, cancel := context.WithTimeout(ctx, 2*time.Second)
		_, err := c.Ping(pctx)
		cancel()
		if err == nil {
			return true
		}
		if ctx.Err() != nil || time.Now().After(deadline) {
			return false
		}
		time.Sleep(300 * time.Millisecond)
	}
}

// versionLine is a companion version as people read it: "0.1.0 (75)".
func versionLine(v companion.Version) string {
	switch {
	case v.Name != "" && v.Code > 0:
		return fmt.Sprintf("%s (%d)", v.Name, v.Code)
	case v.Code > 0:
		return fmt.Sprintf("build %d", v.Code)
	}
	return v.Name
}

// installAsks reports whether an install over adb may show the person a
// dialog on the phone: Google Play Protect checks such installs where
// Google Play services are installed, unless verifier_verify_adb_installs
// or package_verifier_enable is 0 (unset means on). Reading the settings
// changes nothing.
func installAsks(ctx context.Context, run companion.Runner) (bool, string) {
	out, err := run.Shell(ctx, "if pm path com.google.android.gms >/dev/null 2>&1; then echo gms=1; else echo gms=0; fi; "+
		"echo adb=$(settings get global verifier_verify_adb_installs); echo verifier=$(settings get global package_verifier_enable)")
	if err != nil {
		return true, "could not read the phone's install checks"
	}
	v := map[string]string{}
	for _, line := range strings.Split(out, "\n") {
		if k, val, ok := strings.Cut(strings.TrimSpace(line), "="); ok {
			v[k] = strings.TrimSpace(val)
		}
	}
	if v["gms"] != "1" || v["adb"] == "0" || v["verifier"] == "0" {
		return false, ""
	}
	return true, "Google Play Protect checks installs over USB on this phone"
}

// errCompanionBusy: the driver has the service on for a task's reads, which
// end within seconds of the task; the update waits for that.
var errCompanionBusy = errors.New("android: the driver is using the companion app; try again in a minute")

var _ driver.CompanionUpdater = (*Device)(nil)
