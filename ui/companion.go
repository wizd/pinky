package ui

import (
	"context"
	"errors"
	"maps"
	"strings"
	"time"

	"github.com/egoist/mygo/i18n"
	mg "github.com/egoist/mygo/ui"

	"github.com/DIYgod/pinky/cmd/pinky/locales"
	"github.com/DIYgod/pinky/internal/driver"
	"github.com/DIYgod/pinky/internal/gateway"
	"github.com/DIYgod/pinky/internal/update"
)

// Pinky on the phone (Pinky Companion before November 2026; the package is
// still app.pinky.companion) is the Android app that reads the screen and
// types for Pinky. It ships inside Pinky; a phone without it, or with an
// older one, gets an Install card on its page. Nothing is installed without
// the person's click, except that with Update automatically on Pinky
// updates an older one by itself while the phone is free (companionTick in
// update.go). One signed with another key only a reinstall replaces, which
// deletes the app's data on the phone: Pinky does that only once the person
// confirmed it (companionDialog). Its accessibility service is on only
// while an agent works on the phone: the phone's apps can see it then, and
// banking apps refuse to sign in next to one.

// companionState is what the client knows of each phone's companion app.
type companionState struct {
	state      map[string]driver.CompanionState
	checked    map[string]time.Time // when CompanionState last answered, by phone
	loading    map[string]bool
	installing map[string]time.Time // installs under way, by when they began
	err        map[string]string    // why the last install failed
	// failure is the driver's own words for it, in English, for the
	// diagnostics of Send Feedback: err is the person's language, and
	// pinky.log's line about it may have scrolled out of the last lines.
	failure map[string]string
	later   map[string]bool // phones whose card the person put off
	// confirm is the phone whose reinstall companionDialog asks the person
	// to confirm, "" for none; confirmOpen keeps the dialog open.
	confirm     string
	confirmOpen bool
	// reinstalled: phones whose app Pinky reinstalled, which deleted its
	// data on the phone; their card says so until the person closes it.
	// removed: phones whose app Pinky removed for a reinstall, its data
	// with it, and the new one then did not install; their card says so
	// until an app is back.
	reinstalled, removed map[string]bool
	// byHand: phones that refused a companion build over USB, which Pinky
	// leaves to the person, with the APK to install by hand
	// (companionByHand); kept in update.json, so Pinky doesn't try the
	// same build again after a restart. nil until refusals reads it.
	byHand map[string]update.CompanionByHand
	// apk and build are the APK Pinky installs and its versionCode (0 when
	// unknown), as Options.CompanionAPK found them; apkRead once it ran.
	apk                 string
	build               int
	apkRead, apkReading bool
}

// companionByHandDocs is how to install the companion app by hand, in the
// README, and companionByHandDocsZh in its Chinese version.
const (
	companionByHandDocs   = "https://github.com/DIYgod/pinky#install-companion-by-hand"
	companionByHandDocsZh = "https://github.com/DIYgod/pinky/blob/main/README.zh-CN.md#install-companion-by-hand"
)

// refusedOverUSB reports whether an install failed because the phone
// refuses installs over USB, or nobody allowed it on the phone in time:
// Xiaomi's Install via USB, for one, which some phones cannot turn on.
func refusedOverUSB(err error) bool {
	return err != nil && strings.Contains(err.Error(), "INSTALL_FAILED_USER_RESTRICTED")
}

// findCompanionAPK is the APK to show for an install by hand, "" when
// there is none, and its build; it reads the disk, so it runs off the main
// thread.
func (a *app) findCompanionAPK() (string, int) {
	if a.opt.CompanionAPK == nil {
		return "", 0
	}
	p, build, err := a.opt.CompanionAPK()
	if err != nil {
		return "", 0
	}
	return p, build
}

// companionAPK reports whether Pinky knows which companion APK it has,
// reading it in the background the first time.
func (a *app) companionAPK() bool {
	st := &a.comp
	if st.apkRead || a.opt.CompanionAPK == nil {
		return true
	}
	if !st.apkReading {
		st.apkReading = true
		go func() {
			p, build := a.findCompanionAPK()
			a.post(func() { st.apk, st.build, st.apkRead, st.apkReading = p, build, true, false })
		}()
	}
	return false
}

// refusals are the phones that refused a companion build over USB, read
// from update.json the first time.
func (a *app) refusals() map[string]update.CompanionByHand {
	st := &a.comp
	if st.byHand == nil {
		st.byHand = map[string]update.CompanionByHand{}
		if a.opt.Updates != nil {
			maps.Copy(st.byHand, a.opt.Updates.State().CompanionByHand)
		}
	}
	return st.byHand
}

// refusedUSB reports whether a phone refused the companion build Pinky has
// over USB, so Pinky leaves it to the person. A newer build gets one try:
// the person may have allowed installs over USB since.
func (a *app) refusedUSB(id string) bool {
	r, ok := a.refusals()[id]
	return ok && (a.comp.build == 0 || r.Build >= a.comp.build)
}

// noteRefused remembers that a phone refused the companion build over USB,
// in update.json too; seen when the person was there to see it (their own
// Update failed), else the sidebar tells them once (companionByHandCards).
func (a *app) noteRefused(id, name string, seen bool, apk string, build int) {
	st := &a.comp
	if apk != "" {
		st.apk, st.build, st.apkRead = apk, build, true
	}
	r := update.CompanionByHand{Phone: name, Build: st.build, Seen: seen}
	if old, ok := a.refusals()[id]; ok && old.Build == r.Build && old.Seen {
		r.Seen = true // told before about this build
	}
	a.saveRefusal(id, r)
}

// seenRefusal notes that the person dismissed a phone's sidebar card.
func (a *app) seenRefusal(id string) {
	if r, ok := a.refusals()[id]; ok {
		r.Seen = true
		a.saveRefusal(id, r)
	}
}

func (a *app) saveRefusal(id string, r update.CompanionByHand) {
	a.refusals()[id] = r
	if a.opt.Updates != nil {
		a.opt.Updates.Change(func(s *update.State) {
			if s.CompanionByHand == nil {
				s.CompanionByHand = map[string]update.CompanionByHand{}
			}
			s.CompanionByHand[id] = r
		})
	}
}

// forgetRefused drops a phone's refusal: it has a current companion, so
// the next build may install over USB, or the person removed the phone.
func (a *app) forgetRefused(id string) {
	if _, ok := a.refusals()[id]; !ok {
		return
	}
	delete(a.comp.byHand, id)
	if a.opt.Updates != nil {
		a.opt.Updates.Change(func(s *update.State) { delete(s.CompanionByHand, id) })
	}
}

// setCompanionState notes what CompanionState answered for a phone.
func (a *app) setCompanionState(id string, cs driver.CompanionState) {
	a.comp.state[id], a.comp.checked[id] = cs, time.Now()
	switch cs {
	case driver.CompanionOn, driver.CompanionOff, driver.CompanionReady, driver.CompanionManual, driver.CompanionManualOn:
		a.forgetRefused(id) // installed by hand, or the phone allows installs over USB now
	}
	switch cs {
	case driver.CompanionMissing, driver.CompanionNoAPK:
	default:
		delete(a.comp.removed, id) // an app is back, installed by hand say
	}
}

// companionByHand offers a phone that refused an install over USB, or
// whose app Pinky removed for a reinstall that then did not install, the
// way to install the app by hand: the APK on this computer, and the
// README's steps.
func (a *app) companionByHand(c *mg.Context, d gateway.DeviceView) {
	if a.refusedUSB(d.Info.ID) || a.comp.removed[d.Info.ID] {
		a.companionByHandLinks(c)
	}
}

// companionByHandLinks are the links to the APK and to the README's steps.
func (a *app) companionByHandLinks(c *mg.Context) {
	a.companionAPK()
	apk := a.comp.apk
	mg.Row(c).Gap(16).Wrap().AlignItems(mg.Center).Children(func() {
		if apk != "" {
			if linkButton(c, locales.CompanionShowAPK()).Tooltip(tildePath(apk)).Clicked() {
				a.reveal(apk)
			}
		}
		if linkButton(c, locales.CompanionByHandHow()).Clicked() {
			openURL(c, companionByHandLink(), func(error) {})
		}
	})
}

// companionByHandLink is the README's steps in the app's language: the
// Chinese README in Chinese, else the English one.
func companionByHandLink() string {
	if _, lang, ok := locales.Catalog.Message(i18n.Locale(), "companionByHandHow"); ok && strings.HasPrefix(lang, "zh") {
		return companionByHandDocsZh
	}
	return companionByHandDocs
}

// companionEvery is how often the client asks again while a phone's page
// shows, as the person may install or turn on the app on the phone.
const companionEvery = 30 * time.Second

// companionFor returns a phone's companion state, asking the gateway in the
// background when it is unknown or old; "" while unknown.
func (a *app) companionFor(d gateway.DeviceView) driver.CompanionState {
	ci, ok := a.api.(companionInstaller)
	if !ok || !d.Features.Companion {
		return ""
	}
	st := &a.comp
	id := d.Info.ID
	if !st.loading[id] && st.installing[id].IsZero() && time.Since(st.checked[id]) > companionEvery {
		st.loading[id] = true
		go func() {
			ctx, cancel := context.WithTimeout(a.ctx, 15*time.Second)
			defer cancel()
			cs, err := ci.CompanionState(ctx, id)
			a.post(func() {
				st.loading[id] = false
				st.checked[id] = time.Now()
				if err == nil {
					a.setCompanionState(id, cs)
				}
			})
		}()
	}
	return st.state[id]
}

// installCompanion installs or updates the phone's companion app and checks
// that its service comes on. The phone may ask the person to allow the
// install, so it can take a while. One signed with another key stays as it
// is, and the person is asked to reinstall it (askReinstall).
func (a *app) installCompanion(d gateway.DeviceView) { a.setUpCompanion(d, false) }

// replaceCompanion is installCompanion for the reinstall the person
// confirmed (companionDialog): one signed with another key is removed, all
// of its data on the phone with it, and the bundled one installed, once
// the phone took the bundled one over USB (driver.CompanionReplacer).
func (a *app) replaceCompanion(d gateway.DeviceView) { a.setUpCompanion(d, true) }

// setUpCompanion is installCompanion, and with replace replaceCompanion.
func (a *app) setUpCompanion(d gateway.DeviceView, replace bool) {
	ci, ok := a.api.(companionInstaller)
	cr, canReplace := a.api.(companionReplacer)
	st := &a.comp
	id, name := d.Info.ID, d.Info.Name
	if !ok || replace && !canReplace || !st.installing[id].IsZero() {
		return
	}
	st.installing[id] = time.Now()
	delete(st.err, id)
	delete(st.failure, id)
	// The app Pinky removed for a reinstall that did not install had its
	// data deleted then: installing it now completes that reinstall.
	removed := st.removed[id]
	go func() {
		ctx, cancel := context.WithTimeout(a.ctx, 5*time.Minute)
		defer cancel()
		var res driver.CompanionReplace
		var err error
		if replace {
			res, err = cr.ReplaceCompanion(ctx, id)
		} else {
			err = ci.InstallCompanion(ctx, id)
		}
		// Only this wait running out means the install did not finish: a
		// shorter wait inside it (the service's) says so itself.
		timedOut := errors.Is(ctx.Err(), context.DeadlineExceeded)
		cs, serr := ci.CompanionState(ctx, id)
		byHand, apk, build := refusedOverUSB(err), "", 0
		if byHand {
			apk, build = a.findCompanionAPK()
		}
		a.post(func() {
			delete(st.installing, id)
			if byHand {
				a.noteRefused(id, name, true, apk, build) // the card shows why
			}
			if serr == nil {
				a.setCompanionState(id, cs)
			}
			// A checkup that showed the app missing or off is stale now.
			if a.checkupOf(id) != nil {
				if dv := a.device(id); dv != nil {
					a.runCheckup(*dv)
				}
			}
			// The data went with the old app: the phone's card says so until
			// the person closes it, in place of a toast they might miss.
			reinstalled := res.Replaced || removed && err == nil
			switch {
			case res.Removed:
				st.removed[id] = true
			case reinstalled:
				delete(st.removed, id)
				st.reinstalled[id] = true
			}
			switch {
			case errors.Is(err, driver.ErrNewerElsewhere):
				// Newer than the bundled build and signed with another key:
				// nothing replaces it, and Pinky removed nothing. Its card
				// says how the person switches (companionCard), also where
				// the state read before the install was older.
				if serr != nil {
					a.setCompanionState(id, driver.CompanionNewerElsewhere)
				}
			case errors.Is(err, driver.ErrNeedsReplace):
				// Signed with another key: only a reinstall, which deletes
				// the app's data, replaces it, so the person decides. The
				// driver put that in pinky.log, as it does for every
				// install.
				a.askReinstall(id)
			case err != nil:
				st.err[id] = companionError(err, a.chk.family[id], timedOut)
				st.failure[id] = err.Error()
			case !reinstalled && replace && res.From != "":
				// The person confirmed a reinstall, which would have deleted
				// the app's data, and the app took the bundled build in place
				// after all (its certificate showed the bundled key), or had
				// it already: nothing was removed, which the toast says.
				a.toasts = append(a.toasts, locales.CompanionKeptToast(name))
			case !reinstalled:
				a.toasts = append(a.toasts, locales.CompanionOnToast(name))
			}
		})
	}()
}

// needsReinstall reports whether a phone's companion app is signed with
// another key than the bundled one, which only a reinstall replaces.
func (a *app) needsReinstall(id string) bool {
	cs := a.comp.state[id]
	return cs == driver.CompanionPublicKey || cs == driver.CompanionSignedElsewhere
}

// canReinstall reports whether Pinky offers to reinstall a phone's
// companion app. Not on a phone that refused an install over USB: the
// new app might not install once the old one is gone, so Pinky removes
// nothing there, and the person reinstalls it by hand.
func (a *app) canReinstall(id string) bool {
	_, ok := a.api.(companionReplacer)
	return ok && !a.refusedUSB(id)
}

// askReinstall asks the person to confirm the reinstall of a phone's
// companion app (companionDialog), where Pinky offers it.
func (a *app) askReinstall(id string) {
	if a.canReinstall(id) {
		a.comp.confirm, a.comp.confirmOpen = id, true
	}
}

// companionDialog asks the person to confirm a reinstall of the companion
// app, which deletes its data on the phone.
func (a *app) companionDialog(c *mg.Context) {
	st := &a.comp
	if st.confirm == "" {
		return
	}
	d := a.device(st.confirm)
	if d == nil {
		st.confirm, st.confirmOpen = "", false // the phone went meanwhile
		return
	}
	if mg.AlertDialog(c.Key("companion-reinstall"), &st.confirmOpen, locales.CompanionReinstallConfirmTitle(d.Info.Name),
		locales.CompanionReinstallConfirmMessage(), locales.CompanionReinstallCancel(), locales.CompanionReinstall()) == 1 {
		a.replaceCompanion(*d)
	}
	if !st.confirmOpen {
		st.confirm = ""
	}
}

// companionError says why installing the companion app failed and what to
// do, in the steps of the phone's maker (family, as its checkup read it;
// "" when unknown). timedOut: the install's own wait ran out, while the
// phone may have been asking the person to allow it.
func companionError(err error, family string, timedOut bool) string {
	msg := err.Error()
	var start *driver.CompanionStartError
	switch {
	case timedOut:
		return locales.CompanionErrTimeout()
	case strings.Contains(msg, "INSTALL_FAILED_USER_RESTRICTED") && family == "xiaomi":
		return locales.CompanionErrRestrictedXiaomi()
	case strings.Contains(msg, "INSTALL_FAILED_USER_RESTRICTED"):
		return locales.CompanionErrRestricted()
	case strings.Contains(msg, "INSTALL_FAILED_ABORTED"):
		return locales.CompanionErrDeclined()
	// Turning the app's service on writes a secure setting, which Xiaomi
	// phones refuse without USB debugging (Security settings) and ColorOS
	// with permission monitoring on.
	case strings.Contains(msg, "WRITE_SECURE_SETTINGS") && family == "xiaomi":
		return locales.CompanionErrSettingsXiaomi()
	case strings.Contains(msg, "WRITE_SECURE_SETTINGS") && family == "oppo":
		return locales.CompanionErrSettingsOppo()
	case strings.Contains(msg, "WRITE_SECURE_SETTINGS"):
		return locales.CompanionErrSettings(msg)
	case strings.Contains(msg, "INSTALL_FAILED_VERIFICATION_FAILURE") || strings.Contains(msg, "Play Protect"):
		return locales.CompanionErrPlayProtect()
	case strings.Contains(msg, "INSTALL_FAILED_INSUFFICIENT_STORAGE"):
		return locales.CompanionErrStorage()
	case errors.Is(err, driver.ErrOffline):
		return locales.CompanionErrOffline()
	// The app is installed, and its service did not come on.
	case errors.As(err, &start) && start.Reason == driver.CompanionStartUIAutomation:
		return locales.CompanionErrUIAutomation()
	case errors.As(err, &start) && start.Reason == driver.CompanionStartNotUnlocked:
		return locales.CompanionErrNotUnlocked()
	// The phone took the change to its accessibility settings and kept
	// nothing of it (vivo's OriginOS 6): only the person can turn it on.
	case errors.As(err, &start) && start.Reason == driver.CompanionStartSettingIgnored:
		return locales.CompanionErrSettingIgnored()
	case errors.As(err, &start):
		return locales.CompanionErrNoAnswer(start.Detail)
	}
	return locales.CompanionErrOther(msg)
}

// companionCard offers to install, update, reinstall or turn on the
// companion app on a phone's page.
func (a *app) companionCard(c *mg.Context, d gateway.DeviceView) {
	st := &a.comp
	id := d.Info.ID
	cs := a.companionFor(d)
	// auto: Pinky updates the app by itself (companionTick), without the
	// phone asking anything.
	auto := a.companionUpdating(id)
	busy := !st.installing[id].IsZero() || auto
	if st.reinstalled[id] && !busy {
		a.companionReinstalledCard(c, d)
	}
	if st.later[id] && !busy {
		return
	}
	title, body, action, actionLabel := "", "", "", ""
	var extra []string
	reinstall, showErr := false, true
	switch cs {
	case driver.CompanionMissing:
		title, action = locales.CompanionInstallTitle(), locales.CompanionInstall()
		actionLabel = locales.CompanionInstallLabel(d.Info.Name)
		body = locales.CompanionInstallBody(d.Info.Name)
		if st.removed[id] {
			// Pinky removed it for a reinstall, and the new one did not
			// install: the error below says why.
			title, body = locales.CompanionRemovedTitle(), locales.CompanionRemovedBody()
		}
	case driver.CompanionOutdated:
		title, action = locales.CompanionUpdateTitle(), locales.CompanionUpdate()
		actionLabel = locales.CompanionUpdateLabel(d.Info.Name)
		body = locales.CompanionUpdateBody()
		if line := a.companionAutoLine(id); line != "" {
			extra = append(extra, line)
		}
	case driver.CompanionPublicKey, driver.CompanionSignedElsewhere:
		// Signed with another key: only a reinstall, which deletes the
		// app's data, replaces it, once the person confirms it.
		title, body = locales.CompanionReinstallTitle(), locales.CompanionSignedElsewhereBody()
		if cs == driver.CompanionPublicKey {
			// Why it matters: anyone could sign an update of the old one.
			body = locales.CompanionPublicKeyBody()
		}
		extra = append(extra, locales.CompanionReinstallDeletes())
		if a.canReinstall(id) {
			reinstall, action, actionLabel = true, locales.CompanionReinstall(), locales.CompanionReinstallLabel(d.Info.Name)
		} else if a.refusedUSB(id) {
			// Its error would say to try again, which Pinky does not
			// offer here: this says what to do instead.
			extra, showErr = append(extra, locales.CompanionReinstallRefusedUSB()), false
		}
	case driver.CompanionNewerElsewhere:
		// Signed with another key and newer than the bundled build: Android
		// refuses an older build before any other check, so not even a
		// reinstall can show that the phone takes Pinky's, and Pinky removes
		// nothing. The body says how the person switches; an Install that
		// ended here would only say the same again.
		title, body, showErr = locales.CompanionNewerElsewhereTitle(), locales.CompanionNewerElsewhereBody(), false
	case driver.CompanionOff:
		title, action = locales.CompanionTurnOnTitle(), locales.CompanionTurnOn()
		actionLabel = locales.CompanionTurnOnLabel(d.Info.Name)
		body = locales.CompanionTurnOnBody()
	case driver.CompanionManual:
		// No Turn on: the phone ignores Pinky's change, so only the person
		// can, on the phone. The body says why, which the error of an
		// Install that ended here would say again.
		title, body = locales.CompanionManualTitle(), locales.CompanionManualBody()
		extra, showErr = []string{companionManualWhere(a.chk.family[id])}, false
	default:
		if !busy {
			return // on, ready, unknown, or no app to install (or none this Android can take)
		}
		title = locales.CompanionInstallingTitle()
	}
	if auto {
		title = locales.CompanionUpdatingTitle()
	}
	p := pal(c)
	mg.Column(c.Key("companion-"+id)).Padding(14).Radius(12).Background(p.bg2).Border(1, p.line).Gap(8).
		Label(locales.CompanionCardLabel(d.Info.Name)).Children(func() {
		mg.Row(c).Gap(8).AlignItems(mg.Center).Children(func() {
			mg.Icon(c, icAndroid).FontSize(iconBody).TextColor(p.ink2)
			mg.Text(c, title).FontSize(fsHeadline).FontWeight(fwSemibold).Grow(1).MinWidth(0)
		})
		if body != "" && !busy {
			mg.Text(c, body).FontSize(fsSmall).TextColor(p.ink2).LineHeight(1.4)
		}
		if !busy {
			for _, line := range extra {
				mg.Text(c, line).FontSize(fsSmall).TextColor(p.ink2).LineHeight(1.4)
			}
		}
		if auto {
			mg.Progress(c, -1).FillWidth().Label(locales.CompanionUpdatingLabel())
			mg.Text(c, locales.CompanionUpdatingHint()).FontSize(fsSmall).TextColor(p.ink2)
			c.After(time.Second)
			return
		}
		if busy {
			mg.Progress(c, -1).FillWidth().Label(locales.CompanionInstalling())
			mg.Text(c, a.allowHint(id)).FontSize(fsBody).FontWeight(fwSemibold)
			c.After(time.Second)
			if time.Since(st.installing[id]) > 20*time.Second {
				mg.Text(c, locales.CompanionStillWaiting()).FontSize(fsSmall).TextColor(p.ink2)
			}
			return
		}
		if msg := st.err[id]; msg != "" && showErr {
			mg.Text(c, msg).FontSize(fsSmall).TextColor(p.red).Role(mg.RoleStatus)
		}
		a.companionByHand(c, d)
		mg.Row(c).Gap(12).AlignItems(mg.Center).Margin(4, 0, 0, 0).Children(func() {
			if action != "" && button(c, action, btnOpt{kind: btnPrimary}).Label(actionLabel).Clicked() {
				if reinstall {
					a.askReinstall(id)
				} else {
					a.installCompanion(d)
				}
			}
			if quietButton(c, locales.CompanionNotNow()).Clicked() {
				st.later[id] = true
			}
		})
		if action != "" {
			mg.Text(c, a.allowHint(id)).FontSize(fsCaption).TextColor(p.ink3)
		}
	})
}

// companionReinstalledCard says that Pinky reinstalled the app on a phone,
// which deleted its data there, until the person closes it.
func (a *app) companionReinstalledCard(c *mg.Context, d gateway.DeviceView) {
	id := d.Info.ID
	p := pal(c)
	title := locales.CompanionReplacedTitle()
	mg.Column(c.Key("companion-reinstalled-"+id)).Padding(14).Radius(12).Background(p.bg2).Border(1, p.line).Gap(8).
		Label(title).Children(func() {
		mg.Row(c).Gap(8).AlignItems(mg.Center).Children(func() {
			mg.Icon(c, icAndroid).FontSize(iconBody).TextColor(p.ink2)
			mg.Text(c, title).FontSize(fsHeadline).FontWeight(fwSemibold).Grow(1).MinWidth(0)
		})
		mg.Text(c, locales.CompanionReplacedBody()).FontSize(fsSmall).TextColor(p.ink2).LineHeight(1.4).Role(mg.RoleStatus)
		mg.Row(c).Margin(4, 0, 0, 0).Children(func() {
			if button(c, locales.CompanionReplacedDismiss(), btnOpt{}).Clicked() {
				delete(a.comp.reinstalled, id)
			}
		})
	})
}

// companionManualWhere says where a phone that does not let Pinky turn the
// app's service on has its switch, for the maker's system (family, as the
// checkup read it). OriginOS 6's menus could not be checked, so its words
// describe the way rather than quote it.
func companionManualWhere(family string) string {
	if family == "vivo" {
		return locales.CheckCompanionManualVivo()
	}
	return locales.CheckCompanionManualOther()
}

// allowHint says what to do on the phone while Pinky installs its app:
// Xiaomi's phones ask for each install and give up after 10 seconds.
func (a *app) allowHint(id string) string {
	switch a.chk.family[id] {
	case "xiaomi":
		return locales.CompanionAllowHintXiaomi()
	case "oppo":
		return locales.CompanionAllowHintOppo()
	}
	return locales.CompanionAllowHint()
}

// companionLine is a phone's companion app in Settings › Phones.
func companionLine(cs driver.CompanionState) string {
	switch cs {
	case driver.CompanionOn:
		return locales.CompanionLineOn()
	case driver.CompanionReady:
		return locales.CompanionLineReady()
	case driver.CompanionOff:
		return locales.CompanionLineOff()
	case driver.CompanionManual:
		return locales.CompanionLineManual()
	case driver.CompanionManualOn:
		// The person turned it on, and Pinky leaves it on (issue #94).
		return locales.CompanionLineManualOn()
	case driver.CompanionMissing:
		return locales.CompanionLineMissing()
	case driver.CompanionOutdated:
		return locales.CompanionLineOutdated()
	case driver.CompanionPublicKey:
		return locales.CompanionLinePublicKey()
	case driver.CompanionSignedElsewhere:
		return locales.CompanionLineSignedElsewhere()
	case driver.CompanionNewerElsewhere:
		return locales.CompanionLineNewerElsewhere()
	case driver.CompanionNoAPK:
		return locales.CompanionLineNoAPK()
	case driver.CompanionOldAndroid:
		return locales.CompanionLineOldAndroid()
	}
	return ""
}
