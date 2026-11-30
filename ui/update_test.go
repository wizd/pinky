package ui

import (
	"context"
	"crypto/sha256"
	hexenc "encoding/hex"
	"errors"
	"fmt"
	"image/png"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	mg "github.com/egoist/mygo/ui"

	"github.com/DIYgod/pinky/cmd/pinky/locales"
	"github.com/DIYgod/pinky/internal/driver"
	"github.com/DIYgod/pinky/internal/update"
	"github.com/DIYgod/pinky/ui/fakeapi"
)

// fakeInstaller stands in for Pinky.app's installer: it records what it
// staged and how the swap was asked to start the new version.
type fakeInstaller struct {
	mu     sync.Mutex
	staged [][]byte
	swaps  []update.StartOptions
}

func (f *fakeInstaller) Stage(_ context.Context, file string, r update.Release) (update.Staged, error) {
	data, err := os.ReadFile(file)
	if err != nil {
		return nil, err
	}
	f.mu.Lock()
	f.staged = append(f.staged, data)
	f.mu.Unlock()
	return fakeStaged{f}, nil
}

type fakeStaged struct{ f *fakeInstaller }

func (s fakeStaged) Swap(opt update.StartOptions) error {
	s.f.mu.Lock()
	s.f.swaps = append(s.f.swaps, opt)
	s.f.mu.Unlock()
	return nil
}
func (fakeStaged) Discard() {}

func (f *fakeInstaller) swapped() []update.StartOptions {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]update.StartOptions(nil), f.swaps...)
}

const (
	testNotes   = "- Faster mirroring\n- Pinky updates itself"
	testNotesZh = "- 镜像更快了\n- Pinky 会自己更新"
	// feedDate is when the feed's release came out: 7:30 on 7 November in
	// Asia/Shanghai, which is still 6 November by UTC and west of it.
	feedDate = "2026-11-06T23:30:00Z"
	// feedDay is the day its release notes give it, by every clock: its
	// version's, 2026.1107.2, as What's new gives the changelog's.
	feedDay = "November 7, 2026"
)

// feed serves latest.json for version and its zip.
func feed(t *testing.T, version string) (*httptest.Server, []byte) {
	t.Helper()
	asset := []byte("the zip of Pinky.app " + version)
	h := sha256.Sum256(asset)
	var srv *httptest.Server
	srv = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/latest.json":
			fmt.Fprintf(w, `{"version": %q, "tag": "v%s", "date": %q, "notes": %q, "localized_notes": {"zh-Hans": %q}, "assets": {%q: {"url": %q, "sha256": %q, "size": %d}}}`,
				version, version, feedDate, testNotes, testNotesZh, update.Platform(), srv.URL+"/Pinky.zip", hexenc.EncodeToString(h[:]), len(asset))
		case "/Pinky.zip":
			w.Write(asset)
		default:
			http.NotFound(w, r)
		}
	}))
	t.Cleanup(srv.Close)
	return srv, asset
}

type updateTest struct {
	*testApp
	u     *update.Updater
	in    *fakeInstaller
	quits int
}

// newUpdateTest is a client of version 2026.1107.1 with a feed that offers
// 2026.1107.2, and an installation that can replace itself.
func newUpdateTest(t *testing.T, s fakeapi.Scenario) *updateTest {
	t.Helper()
	srv, _ := feed(t, "2026.1107.2")
	ut := &updateTest{testApp: newTestApp(t, s), in: &fakeInstaller{}}
	dir := t.TempDir()
	ut.u = &update.Updater{
		Version: "2026.1107.1", Feed: srv.URL + "/latest.json",
		Location:  update.Location{Method: update.MethodSelf, App: filepath.Join(dir, "Pinky.app")},
		Installer: ut.in, Cache: filepath.Join(dir, "cache"), Downloads: filepath.Join(dir, "Downloads"),
		StatePath: filepath.Join(dir, "update.json"),
	}
	ut.opt.Updates, ut.opt.Version = ut.u, "2026.1107.1"
	ut.settings.AutoUpdate = true
	ut.upd.quit = func() { ut.quits++ }
	ut.upd.idleTime = func() time.Duration { return time.Hour }
	return ut
}

func (ut *updateTest) check(t *testing.T) {
	t.Helper()
	ut.checkUpdate(false)
	ut.waitFor(t, "the update check", func() bool { return !ut.upd.checking })
}

func TestUpdateCardThenUpdateNow(t *testing.T) {
	ut := newUpdateTest(t, fakeapi.Companion)
	ut.check(t)
	if ut.upd.rel == nil || ut.upd.rel.Version != "2026.1107.2" {
		t.Fatalf("no release after the check: %+v", ut.upd.rel)
	}
	tt := mg.NewTester(ut.view, 1280, 820)
	if !hasText(tt, "New version available") || !hasText(tt, "Pinky 2026.1107.2") {
		t.Fatalf("no update card: %q", tt.Texts())
	}
	if err := tt.Click("What's new in Pinky 2026.1107.2"); err != nil {
		t.Fatal(err)
	}
	tt.Frame()
	if !hasText(tt, "Faster mirroring") || !hasText(tt, feedDay) {
		t.Errorf("the release notes: %q, want the day %q", tt.Texts(), feedDay)
	}
	if err := tt.Click("Close"); err != nil {
		t.Fatal(err)
	}
	tt.Frame()
	if err := tt.Click("Update now Pinky 2026.1107.2"); err != nil {
		t.Fatal(err)
	}
	ut.waitFor(t, "the restart", func() bool { return ut.quits > 0 })
	swaps := ut.in.swapped()
	if len(swaps) != 1 || swaps[0].Background || slices.Contains(swaps[0].Args, "--background") {
		t.Errorf("swaps %+v: Update now brings Pinky back in front", swaps)
	}
	if len(ut.in.staged) != 1 || string(ut.in.staged[0]) != "the zip of Pinky.app 2026.1107.2" {
		t.Errorf("staged %q", ut.in.staged)
	}
	tt.Frame()
	if !hasText(tt, "Restarting Pinky") {
		t.Errorf("the card while restarting: %q", tt.Texts())
	}
}

// TestUpdateReleaseDay: the release notes give a release the day its
// version says, at midnight UTC as the changelog's days are, whatever the
// clock says of the feed's time; a version that says no day keeps the
// feed's time by the local clock.
func TestUpdateReleaseDay(t *testing.T) {
	morning := time.Date(2026, 11, 6, 23, 30, 0, 0, time.UTC) // 7:30 on 7 November in Shanghai
	day := func(y int, m time.Month, d int) time.Time { return time.Date(y, m, d, 0, 0, 0, 0, time.UTC) }
	for _, c := range []struct {
		version string
		want    time.Time
	}{
		{"2026.1107.2", day(2026, 11, 7)},
		{"v2026.1107.2", day(2026, 11, 7)},
		{"2027.105.1", day(2027, 1, 5)},
		{"2026.1231.12", day(2026, 12, 31)},
		{"2028.229.1", day(2028, 2, 29)},
		// No day in them: the feed's time.
		{"2027.229.1", morning.Local()},
		{"2026.1301.1", morning.Local()},
		{"2026.1100.1", morning.Local()},
		{"2026.7.1", morning.Local()},
		{"2026.1107", morning.Local()},
		{"0.1.0", morning.Local()},
		{update.DevVersion, morning.Local()},
	} {
		if got := releaseDay(c.version, morning); !got.Equal(c.want) || got.Location() != c.want.Location() {
			t.Errorf("releaseDay(%q) = %v, want %v", c.version, got, c.want)
		}
	}
	if got := releaseDay(update.DevVersion, time.Time{}); !got.IsZero() {
		t.Errorf("releaseDay with neither a day nor a time = %v, want none", got)
	}
}

// TestReleaseNotesInTheAppsLanguage: the update card's release notes are
// the feed's in the language the app shows.
func TestReleaseNotesInTheAppsLanguage(t *testing.T) {
	ut := newUpdateTest(t, fakeapi.Companion)
	ut.check(t)
	tt := mg.NewTester(ut.view, 1280, 820)
	inLanguage(t, "zh-Hans", tt)
	tt.Frame()
	if err := tt.Click(locales.UpdateWhatsNewIn("2026.1107.2")); err != nil {
		t.Fatalf("%v: %q", err, tt.Texts())
	}
	tt.Frame()
	if !hasText(tt, "镜像更快了") || hasText(tt, "Faster mirroring") {
		t.Errorf("the release notes in Chinese: %q", tt.Texts())
	}
}

func TestUpdateNowAsksWhileAnAgentWorks(t *testing.T) {
	ut := newUpdateTest(t, fakeapi.OnePhone)
	ut.waitFor(t, "the agent's task", func() bool { return ut.anyRunning() })
	ut.check(t)
	tt := mg.NewTester(ut.view, 1280, 820)
	if err := tt.Click("Update now Pinky 2026.1107.2"); err != nil {
		t.Fatal(err)
	}
	tt.Frame()
	if !hasText(tt, "Update Pinky now?") || !hasText(tt, "The agent task that runs now stops.") {
		t.Fatalf("no confirmation: %q", tt.Texts())
	}
	if err := tt.Click("Cancel"); err != nil {
		t.Fatal(err)
	}
	tt.Frame()
	if ut.upd.phase != updIdle || ut.quits != 0 {
		t.Errorf("Cancel went on: phase %v, quits %d", ut.upd.phase, ut.quits)
	}
}

func TestAutomaticUpdateWaitsUntilIdle(t *testing.T) {
	ut := newUpdateTest(t, fakeapi.OnePhone)
	ut.waitFor(t, "the agent's task", func() bool { return ut.anyRunning() })
	ut.check(t)
	ut.updateTick(time.Now())
	if ut.upd.phase != updIdle {
		t.Fatalf("installed while an agent works (phase %v)", ut.upd.phase)
	}

	ut2 := newUpdateTest(t, fakeapi.Companion)
	ut2.check(t)
	ut2.upd.lastInput = time.Now().Add(-time.Minute)
	ut2.updateTick(time.Now())
	if ut2.upd.phase != updIdle {
		t.Fatal("installed a minute after the person used Pinky")
	}
	ut2.settings.AutoUpdate = false
	ut2.upd.lastInput = time.Time{}
	ut2.updateTick(time.Now())
	if ut2.upd.phase != updIdle {
		t.Fatal("installed with automatic updates off")
	}
	ut2.settings.AutoUpdate = true
	ut2.updateTick(time.Now())
	ut2.waitFor(t, "the automatic update", func() bool { return ut2.quits > 0 })
	swaps := ut2.in.swapped()
	// No window was open: the new version starts in the menu bar, in the
	// background.
	if len(swaps) != 1 || !swaps[0].Background || !slices.Contains(swaps[0].Args, "--background") {
		t.Errorf("swaps %+v", swaps)
	}
}

// TestAutomaticUpdateWaitsForUnlockWindow: a restart ends unlock without
// asking, which the person turned on for as long as they chose, so an
// automatic update waits while a phone has it on, and Update now asks
// first and says it stops. Once it ends, the update installs by itself
// (DIYgod/pinky#251).
func TestAutomaticUpdateWaitsForUnlockWindow(t *testing.T) {
	ut := newUpdateTest(t, fakeapi.Companion)
	ut.check(t)
	ut.openWindowNow(t, time.Hour)
	ut.windowSettled(t, "the open window", true)
	ut.updateTick(time.Now())
	if ut.upd.phase != updIdle || ut.quits != 0 {
		t.Fatalf("installed while unlock without asking was on (phase %v, quits %d)", ut.upd.phase, ut.quits)
	}

	tt := mg.NewTester(ut.view, 1280, 820)
	if err := tt.Click("Update now Pinky 2026.1107.2"); err != nil {
		t.Fatal(err)
	}
	tt.Frame()
	want := locales.SentencePair(locales.UpdateConfirmMessage(), locales.UpdateConfirmBusy(locales.UpdateBusyUnlockWindow(uwName)))
	if !hasText(tt, "Update Pinky now?") || !hasText(tt, want) {
		t.Fatalf("no confirmation that says %q: %q", want, tt.Texts())
	}
	if err := tt.Click("Cancel"); err != nil {
		t.Fatal(err)
	}
	tt.Frame()
	if ut.upd.phase != updIdle || ut.quits != 0 {
		t.Fatalf("Cancel went on: phase %v, quits %d", ut.upd.phase, ut.quits)
	}

	if err := ut.api.EndUnlockWindow(uwPhone); err != nil {
		t.Fatal(err)
	}
	ut.windowSettled(t, "the ended window", false)
	ut.upd.lastInput = time.Time{} // the clicks above were the test's, not the person's
	ut.updateTick(time.Now())
	ut.waitFor(t, "the automatic update", func() bool { return ut.quits > 0 })
}

// TestUpdateOnWindows: a Pinky that its installer installed on Windows
// updates itself with the release's installer, which runs quietly: the card
// offers Update now, and Pinky installs it by itself while idle.
func TestUpdateOnWindows(t *testing.T) {
	ut := newUpdateTest(t, fakeapi.Companion)
	setup := []byte("MZ the installer of Pinky 2026.1107.2")
	h := sha256.Sum256(setup)
	var srv *httptest.Server
	srv = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/latest.json":
			fmt.Fprintf(w, `{"version": "2026.1107.2", "tag": "v2026.1107.2", "date": "2026-11-07T10:00:00Z", "notes": %q, "assets": {%q: {"url": %q, "sha256": %q, "size": %d}}}`,
				testNotes, update.Platform(), srv.URL+"/pinky-setup-2026.1107.2-amd64.exe", hexenc.EncodeToString(h[:]), len(setup))
		case "/pinky-setup-2026.1107.2-amd64.exe":
			w.Write(setup)
		default:
			http.NotFound(w, r)
		}
	}))
	t.Cleanup(srv.Close)
	ut.u.Feed = srv.URL + "/latest.json"
	ut.u.Location = update.Location{Method: update.MethodSelf, Setup: true,
		App: `C:\Users\x\AppData\Local\Programs\Pinky`, Exe: `C:\Users\x\AppData\Local\Programs\Pinky\Pinky.exe`}
	ut.check(t)
	tt := mg.NewTester(ut.view, 1280, 820)
	if !hasText(tt, "Update now") || hasText(tt, "Download and install") {
		t.Errorf("the card: %q", tt.Texts())
	}
	ut.updateTick(time.Now())
	ut.waitFor(t, "the automatic update", func() bool { return ut.quits > 0 })
	if len(ut.in.staged) != 1 || string(ut.in.staged[0]) != string(setup) {
		t.Errorf("staged %q", ut.in.staged)
	}
	if swaps := ut.in.swapped(); len(swaps) != 1 || !slices.Contains(swaps[0].Args, "--background") {
		t.Errorf("swaps %+v", swaps)
	}
}

func TestAutomaticUpdateDoesNotRetryAFailure(t *testing.T) {
	ut := newUpdateTest(t, fakeapi.Companion)
	ut.check(t)
	ut.u.Failed("2026.1107.2", fmt.Errorf("the new version did not start"))
	ut.updateTick(time.Now())
	if ut.upd.phase != updIdle {
		t.Fatal("tried a failed version again by itself")
	}
	tt := mg.NewTester(ut.view, 1280, 820)
	ut.page, ut.set.sec = pageSettings, secAdvanced
	tt.Frame()
	if !hasText(tt, "The last try failed: the new version did not start") {
		t.Errorf("Settings does not say why: %q", tt.Texts())
	}
}

func TestUpdateLater(t *testing.T) {
	ut := newUpdateTest(t, fakeapi.Companion)
	ut.check(t)
	tt := mg.NewTester(ut.view, 1280, 820)
	if err := tt.Click("Later"); err != nil {
		t.Fatal(err)
	}
	tt.Frame()
	if hasText(tt, "New version available") {
		t.Errorf("the card shows after Later: %q", tt.Texts())
	}
	if st := ut.u.State(); st.Later != "2026.1107.2" || !st.LaterUntil.After(time.Now().Add(23*time.Hour)) {
		t.Errorf("state %+v", st)
	}
}

func TestUpdateWhereItCannotReplaceItself(t *testing.T) {
	ut := newUpdateTest(t, fakeapi.Companion)
	ut.u.Location = update.Location{Method: update.MethodManager, Manager: "Homebrew", Command: "brew upgrade --cask pinky"}
	ut.check(t)
	tt := mg.NewTester(ut.view, 1280, 820)
	if !hasText(tt, "Homebrew installed Pinky; update it there:") || !hasText(tt, "brew upgrade --cask pinky") {
		t.Errorf("Homebrew: %q", tt.Texts())
	}
	if hasText(tt, "Update now") {
		t.Error("Homebrew's Pinky offers to replace itself")
	}

	ut2 := newUpdateTest(t, fakeapi.Companion)
	ut2.u.Location = update.Location{Method: update.MethodDownload, Problem: "Pinky runs from its disk image. Drag it to Applications and open it from there to get updates automatically."}
	var revealed string
	ut2.reveal = func(p string) { revealed = p }
	ut2.check(t)
	ut2.updateTick(time.Now())
	if ut2.upd.phase != updIdle {
		t.Fatal("an automatic update where Pinky cannot replace itself")
	}
	tt = mg.NewTester(ut2.view, 1280, 820)
	if !hasText(tt, "Pinky runs from its disk image") {
		t.Errorf("the problem: %q", tt.Texts())
	}
	if err := tt.Click("Download Pinky 2026.1107.2"); err != nil {
		t.Fatal(err)
	}
	ut2.waitFor(t, "the download", func() bool { return revealed != "" })
	if filepath.Dir(revealed) != ut2.u.Downloads || filepath.Base(revealed) != "Pinky.zip" {
		t.Errorf("revealed %s", revealed)
	}
	if ut2.quits != 0 {
		t.Error("quit after a download for the person")
	}

	// Windows with a release whose asset is a zip, not an installer:
	// download it rather than run it.
	ut3 := newUpdateTest(t, fakeapi.Companion)
	ut3.u.Location = update.Location{Method: update.MethodInstaller, App: `C:\Users\x\AppData\Local\Programs\Pinky\Pinky.exe`}
	ut3.check(t)
	tt = mg.NewTester(ut3.view, 1280, 820)
	if hasText(tt, "Download and install") || !hasText(tt, "Download") {
		t.Errorf("a zip on Windows: %q", tt.Texts())
	}
	if m := ut3.u.MethodFor(*ut3.upd.rel); m != update.MethodDownload {
		t.Errorf("MethodFor = %v", m)
	}
}

const testChangelog = `# Changelog

## 2026.1107.2 (2026-11-07)

- Faster mirroring
- Pinky updates itself

## 2026.1107.1 (2026-11-06)

- First release
`

func TestWhatsNewAfterAnUpdate(t *testing.T) {
	ut := newUpdateTest(t, fakeapi.Companion)
	ut.u.Version, ut.opt.Version, ut.opt.Changelog = "2026.1107.2", "2026.1107.2", testChangelog
	ut.u.Change(func(s *update.State) { s.Launched("2026.1107.1") })
	ut.u.Change(func(s *update.State) { s.Launched("2026.1107.2") }) // the update ran
	tt := mg.NewTester(ut.view, 1280, 820)
	if !hasText(tt, "Pinky was updated") || !hasText(tt, "Now 2026.1107.2") {
		t.Fatalf("no What's new card: %q", tt.Texts())
	}
	if err := tt.Click("See what's new"); err != nil {
		t.Fatal(err)
	}
	tt.Frame()
	if !hasText(tt, "What's new in Pinky 2026.1107.2") || !hasText(tt, "Pinky updates itself") {
		t.Errorf("the dialog: %q", tt.Texts())
	}
	if hasText(tt, "First release") {
		t.Errorf("the dialog shows the version that ran before: %q", tt.Texts())
	}
	if err := tt.Click("Close"); err != nil {
		t.Fatal(err)
	}
	tt.Frame()
	if hasText(tt, "Pinky was updated") {
		t.Errorf("the card stays after Close: %q", tt.Texts())
	}
	if st := ut.u.State(); st.NotesFrom != "" {
		t.Errorf("state %+v", st)
	}
	// Settings › Advanced shows this version's notes again.
	ut.page, ut.set.sec = pageSettings, secAdvanced
	tt.Frame()
	if err := tt.Click("Show what's new"); err != nil {
		t.Fatal(err)
	}
	tt.Frame()
	if !hasText(tt, "Pinky updates itself") {
		t.Errorf("Settings' What's new: %q", tt.Texts())
	}
}

// TestWhatsNewInTheAppsLanguage: What's new shows the changelog's
// translation into the app's language, with the dates in it, and the
// English notes of a version the translation lacks.
func TestWhatsNewInTheAppsLanguage(t *testing.T) {
	ut := newUpdateTest(t, fakeapi.Companion)
	ut.u.Version, ut.opt.Version = "2026.1107.3", "2026.1107.3"
	ut.opt.Changelog = strings.Replace(testChangelog, "## 2026.1107.2", "## 2026.1107.3 (2026-11-07)\n\n- Typing works\n\n## 2026.1107.2", 1)
	ut.opt.ChangelogTranslations = map[string]string{"zh-Hans": "# 更新日志\n\n## 2026.1107.3 (2026-11-07)\n\n- 打字正常了\n\n## 2026.1107.1 (2026-11-06)\n\n- 第一个版本\n"}
	ut.u.Change(func(s *update.State) { s.Launched("2026.1107.1") })
	ut.u.Change(func(s *update.State) { s.Launched("2026.1107.3") })
	tt := mg.NewTester(ut.view, 1280, 820)
	inLanguage(t, "zh-Hans", tt)
	tt.Frame()
	if err := tt.Click(locales.UpdateNewsSee()); err != nil {
		t.Fatalf("%v: %q", err, tt.Texts())
	}
	tt.Frame()
	day := locales.DayOtherYear(time.Date(2026, 11, 7, 0, 0, 0, 0, time.UTC))
	if !hasText(tt, "打字正常了") || !hasText(tt, "2026.1107.3 · "+day) || hasText(tt, "Typing works") {
		t.Errorf("What's new in Chinese: %q", tt.Texts())
	}
	if !hasText(tt, "Pinky updates itself") {
		t.Errorf("What's new leaves out the version without Chinese notes: %q", tt.Texts())
	}
	if hasText(tt, "第一个版本") {
		t.Errorf("What's new shows the version that ran before: %q", tt.Texts())
	}
	// In English, the English notes.
	inLanguage(t, "en", tt)
	tt.Frame()
	if !hasText(tt, "Typing works") || !hasText(tt, "2026.1107.3 · November 7, 2026") || hasText(tt, "打字正常了") {
		t.Errorf("What's new in English: %q", tt.Texts())
	}
	// In Japanese, which the changelog has no translation into, the
	// English notes with Japanese dates, not the Chinese notes.
	inLanguage(t, "ja", tt)
	tt.Frame()
	day = locales.DayOtherYear(time.Date(2026, 11, 7, 0, 0, 0, 0, time.UTC))
	if !hasText(tt, "Typing works") || !hasText(tt, "2026.1107.3 · "+day) || hasText(tt, "打字正常了") {
		t.Errorf("What's new in Japanese: %q", tt.Texts())
	}
}

func TestCompanionUpdatesWhenThePhoneIsFree(t *testing.T) {
	ut := newUpdateTest(t, fakeapi.Companion)
	ut.api.SetCompanion("pixel-9", driver.CompanionOutdated)
	ut.waitFor(t, "Pixel 9", func() bool { return ut.device("pixel-9") != nil })
	ut.updateTick(time.Now()) // looks the companion up
	ut.waitFor(t, "the companion's state", func() bool { return ut.comp.state["pixel-9"] == driver.CompanionOutdated })
	tt := mg.NewTester(ut.view, 1280, 820)
	if !hasText(tt, "Update Pinky on the phone") || !hasText(tt, "Pinky updates it by itself when the phone is free.") {
		t.Fatalf("the companion card: %q", tt.Texts())
	}
	ut.updateTick(time.Now())
	tt.Frame()
	if !hasText(tt, "Updating Pinky on the phone") {
		t.Errorf("the card while updating: %q", tt.Texts())
	}
	ut.waitFor(t, "the companion update", func() bool { return !ut.companionUpdating("pixel-9") })
	if got := ut.api.CompanionUpdates(); len(got) != 1 || got[0] != "pixel-9" {
		t.Fatalf("updates %v", got)
	}
	if len(ut.api.Installs()) != 0 {
		t.Error("the automatic update went through the person's install")
	}
	tt.Frame()
	if hasText(tt, "Update Pinky on the phone") {
		t.Errorf("the card stays: %q", tt.Texts())
	}
	if !hasText(tt, "Pinky on the phone was updated") || !hasText(tt, "On Pixel 9") {
		t.Errorf("no What's new for the companion: %q", tt.Texts())
	}
	st := ut.u.State()
	if len(st.Changes) != 1 || st.Changes[0].Device != "Pixel 9" || st.Changes[0].To != "0.1.0 (130)" {
		t.Errorf("changes %+v", st.Changes)
	}
	if err := tt.Click("See what's new"); err != nil {
		t.Fatal(err)
	}
	tt.Frame()
	if !hasText(tt, "Updated on Pixel 9 to 0.1.0 (130)") {
		t.Errorf("the dialog: %q", tt.Texts())
	}
}

// TestCompanionUpdateRefusedOverUSB: when a phone refuses the automatic
// update over USB, Pinky stops trying that build by itself, the sidebar
// says so, and the phone's card offers the person's Update and the APK to
// install by hand.
func TestCompanionUpdateRefusedOverUSB(t *testing.T) {
	ut := newUpdateTest(t, fakeapi.Companion)
	const apk = `C:\Program Files\Pinky\pinky-android.apk`
	ut.opt.CompanionAPK = func() (string, int, error) { return apk, 130, nil }
	ut.api.SetCompanion("pixel-9", driver.CompanionOutdated)
	ut.api.SetInstallError("pixel-9", errors.New("android: install pinky-android.apk: Failure [INSTALL_FAILED_USER_RESTRICTED: Install canceled by user]"))
	ut.waitFor(t, "Pixel 9", func() bool { return ut.device("pixel-9") != nil })
	ut.updateTick(time.Now()) // looks the companion up
	ut.waitFor(t, "the companion's state", func() bool { return ut.comp.state["pixel-9"] == driver.CompanionOutdated })
	ut.updateTick(time.Now())
	if !ut.companionUpdating("pixel-9") {
		t.Fatal("no automatic update")
	}
	ut.waitFor(t, "the refusal", func() bool { return !ut.companionUpdating("pixel-9") })
	if r := ut.comp.byHand["pixel-9"]; r != (update.CompanionByHand{Phone: "Pixel 9", Build: 130}) || ut.comp.apk != apk {
		t.Fatalf("by hand %+v, APK %q", r, ut.comp.apk)
	}
	tt := mg.NewTester(ut.view, 1280, 820)
	tt.Frame()
	if !hasText(tt, locales.UpdateCompanionByHand()) || !hasText(tt, locales.CompanionShowAPK()) || hasText(tt, locales.UpdateCompanionAuto()) {
		t.Errorf("the card: %q", tt.Texts())
	}
	if !hasText(tt, locales.UpdateCompanionByHandCard("Pixel 9")) {
		t.Errorf("no sidebar card: %q", tt.Texts())
	}
	// Hours later Pinky still leaves it to the person.
	ut.updateTick(time.Now().Add(7 * time.Hour))
	if ut.companionUpdating("pixel-9") {
		t.Error("Pinky tries again by itself")
	}
	// The person's Update fails the same way: its error says what to do,
	// and the line above it goes.
	if err := tt.Click(locales.CompanionUpdateLabel("Pixel 9")); err != nil {
		t.Fatal(err)
	}
	ut.waitFor(t, "the person's update", func() bool { return ut.comp.installing["pixel-9"].IsZero() })
	tt.Frame()
	if !hasText(tt, locales.CompanionErrRestricted()) || hasText(tt, locales.UpdateCompanionByHand()) || !hasText(tt, locales.CompanionShowAPK()) {
		t.Errorf("the card after the person's update: %q", tt.Texts())
	}
	if hasText(tt, locales.UpdateCompanionByHandCard("Pixel 9")) {
		t.Errorf("the sidebar tells again what the card just said: %q", tt.Texts())
	}
	// The person installs it by hand: once Pinky sees it, the next version
	// gets its automatic update again.
	ut.api.SetCompanion("pixel-9", driver.CompanionOn)
	ut.comp.checked["pixel-9"] = time.Time{}
	ut.updateTick(time.Now().Add(7 * time.Hour))
	ut.waitFor(t, "the hand install", func() bool { _, ok := ut.comp.byHand["pixel-9"]; return !ok })
	if r, ok := ut.u.State().CompanionByHand["pixel-9"]; ok {
		t.Errorf("update.json keeps %+v", r)
	}
}

// TestCompanionRefusedOncePerBuild: Pinky remembers across restarts which
// companion build a phone refused over USB. It tells the person once, in
// the sidebar, doesn't try that build again, and tries a newer build once.
func TestCompanionRefusedOncePerBuild(t *testing.T) {
	statePath := filepath.Join(t.TempDir(), "update.json")
	const apk = "/Applications/Pinky.app/Contents/Resources/pinky-android.apk"
	start := func(build int) *updateTest {
		ut := newUpdateTest(t, fakeapi.Companion)
		ut.u.StatePath = statePath // the same update.json at each start
		ut.opt.CompanionAPK = func() (string, int, error) { return apk, build, nil }
		ut.api.SetCompanion("pixel-9", driver.CompanionOutdated)
		ut.api.SetInstallError("pixel-9", errors.New("android: install pinky-android.apk: Failure [INSTALL_FAILED_USER_RESTRICTED: Install canceled by user]"))
		ut.waitFor(t, "Pixel 9", func() bool { return ut.device("pixel-9") != nil })
		return ut
	}
	// tried runs the minutes it takes to look up the companion and the
	// APK, and reports whether Pinky tried to update the companion.
	tried := func(ut *updateTest) bool {
		for range 4 {
			ut.updateTick(time.Now())
			if ut.companionUpdating("pixel-9") {
				ut.waitFor(t, "the refusal", func() bool { return !ut.companionUpdating("pixel-9") })
				return true
			}
			ut.waitFor(t, "the lookups", func() bool { return !ut.comp.loading["pixel-9"] && !ut.comp.apkReading })
		}
		return false
	}
	card := locales.UpdateCompanionByHandCard("Pixel 9")
	shows := func(ut *updateTest) bool {
		tt := mg.NewTester(ut.view, 1280, 820)
		tt.Frame()
		return hasText(tt, card)
	}

	ut := start(130)
	if !tried(ut) {
		t.Fatal("no automatic update")
	}
	if r := ut.u.State().CompanionByHand["pixel-9"]; r != (update.CompanionByHand{Phone: "Pixel 9", Build: 130}) {
		t.Fatalf("update.json has %+v", r)
	}
	if !shows(ut) {
		t.Error("no sidebar card")
	}

	// Restarted, with the same build: no new try, and the card stays until
	// the person closes it.
	ut = start(130)
	if tried(ut) {
		t.Error("Pinky tries the refused build again after a restart")
	}
	tt := mg.NewTester(ut.view, 1280, 820)
	tt.Frame()
	if !hasText(tt, card) || !hasText(tt, locales.CompanionShowAPK()) || !hasText(tt, locales.CompanionByHandHow()) {
		t.Fatalf("the sidebar after a restart: %q", tt.Texts())
	}
	if err := tt.Click(locales.UpdateCompanionByHandDismissLabel()); err != nil {
		t.Fatal(err)
	}
	tt.Frame()
	if hasText(tt, card) {
		t.Error("the card stays after Dismiss")
	}
	ut = start(130)
	if tried(ut) || shows(ut) {
		t.Error("the dismissed build comes back after a restart")
	}

	// A Pinky update brings a newer build: one try, and its refusal one
	// card.
	ut = start(140)
	if !tried(ut) {
		t.Fatal("Pinky doesn't try the newer build")
	}
	if r := ut.u.State().CompanionByHand["pixel-9"]; r != (update.CompanionByHand{Phone: "Pixel 9", Build: 140}) {
		t.Errorf("update.json has %+v", r)
	}
	if !shows(ut) {
		t.Error("no sidebar card for the newer build")
	}
	if tried(ut) {
		t.Error("Pinky tries the newer build twice")
	}
}

func TestCompanionSignedWithThePublicKeyIsReplaced(t *testing.T) {
	ut := newUpdateTest(t, fakeapi.Companion)
	ut.api.SetCompanionSignedElsewhere("pixel-9")
	ut.waitFor(t, "Pixel 9", func() bool { return ut.device("pixel-9") != nil })
	ut.updateTick(time.Now()) // looks the companion up
	ut.waitFor(t, "the companion's state", func() bool { return ut.comp.state["pixel-9"] == driver.CompanionPublicKey })
	ut.updateTick(time.Now())
	ut.waitFor(t, "the replacement", func() bool { return len(ut.api.CompanionUpdates()) == 1 && !ut.companionUpdating("pixel-9") })
	tt := mg.NewTester(ut.view, 1280, 820)
	tt.Frame()
	if !hasText(tt, "Reinstalled Pinky on Pixel 9 with Pinky's private signing key") {
		t.Errorf("no notice of the replacement: %q", tt.Texts())
	}
	if st := ut.u.State(); len(st.Changes) != 1 || st.Changes[0].Kind != "companion-replaced" {
		t.Fatalf("changes %+v", st.Changes)
	}
	if err := tt.Click("See what's new"); err != nil {
		t.Fatal(err)
	}
	tt.Frame()
	if !hasText(tt, "Reinstalled on Pixel 9 as 0.1.0 (130), signed with Pinky's private key.") {
		t.Errorf("the dialog: %q", tt.Texts())
	}
	if ut.comp.state["pixel-9"] != driver.CompanionReady {
		t.Errorf("state after the replacement: %q", ut.comp.state["pixel-9"])
	}
}

// TestCompanionCardSaysWhyForThePublicKey: on a phone that asks before
// installs over USB, Pinky cannot replace a companion signed with the old
// public key by itself, so its card says why the person should update, and
// the notice after their Update says what happened.
func TestCompanionCardSaysWhyForThePublicKey(t *testing.T) {
	ut := newUpdateTest(t, fakeapi.Companion)
	ut.api.SetCompanionSignedElsewhere("pixel-9")
	ut.api.SetCompanionUpdateAsks("pixel-9")
	ut.waitFor(t, "Pixel 9", func() bool { return ut.device("pixel-9") != nil })
	ut.updateTick(time.Now()) // looks the companion up
	ut.waitFor(t, "the companion's state", func() bool { return ut.comp.state["pixel-9"] == driver.CompanionPublicKey })
	ut.updateTick(time.Now())
	ut.waitFor(t, "the phone to say it asks", func() bool {
		ca := ut.upd.comp["pixel-9"]
		return ca != nil && ca.needsYou && !ca.running
	})
	if len(ut.api.CompanionUpdates()) != 0 {
		t.Fatal("updated a phone that asks before installs")
	}
	tt := mg.NewTester(ut.view, 1280, 820)
	tt.Frame()
	for _, want := range []string{
		"Update Pinky on the phone",
		"Pinky on this phone is signed with an old key that is public, so anyone could make a fake update of it.",
		"The new version is signed with Pinky's private key: once you update, it is safe.",
		"The phone asks before apps are installed over USB, so this update needs you.",
	} {
		if !hasText(tt, want) {
			t.Errorf("no %q on the card: %q", want, tt.Texts())
		}
	}
	if hasText(tt, "Updating keeps control fast and steady.") {
		t.Errorf("the usual update text is there too: %q", tt.Texts())
	}
	if err := tt.Click("Update Pinky on Pixel 9"); err != nil {
		t.Fatal(err)
	}
	ut.waitFor(t, "the person's update", func() bool { tt.Frame(); return ut.comp.state["pixel-9"] == driver.CompanionReady })
	tt.Frame()
	if !hasText(tt, "Reinstalled Pinky on Pixel 9 with Pinky's private signing key") {
		t.Errorf("no notice of the replacement: %q", tt.Texts())
	}
	if got := ut.api.Installs(); len(got) != 1 || got[0] != "pixel-9" {
		t.Errorf("installs %v", got)
	}
	if hasText(tt, "anyone could make a fake update") {
		t.Errorf("the card stays: %q", tt.Texts())
	}
}

func TestCompanionLineAndCheckupForThePublicKey(t *testing.T) {
	if got := companionLine(driver.CompanionPublicKey); got != "Pinky on the phone has a security update" {
		t.Errorf("companionLine = %q", got)
	}
	ta := newTestApp(t, fakeapi.Companion)
	ta.api.SetCompanionSignedElsewhere("pixel-9")
	ta.sync()
	tt := mg.NewTester(ta.view, 1280, 820)
	ta.waitFor(t, "the companion state", func() bool { tt.Frame(); return ta.comp.state["pixel-9"] == driver.CompanionPublicKey })
	if err := tt.Click("More phone controls"); err != nil {
		t.Fatal(err)
	}
	tt.Frame()
	if err := tt.Click("Checkup"); err != nil {
		t.Fatal(err)
	}
	ta.frameUntil(t, tt, "the checkup", func() bool { r := ta.checkupOf("pixel-9"); return r != nil && r.have })
	if !hasText(tt, locales.CheckCompanionPublicKey()) {
		t.Errorf("the checkup does not say why: %q", tt.Texts())
	}
	ta.page, ta.set.sec = pageSettings, secPhones
	tt.Frame()
	if !hasText(tt, "Pinky on the phone has a security update") {
		t.Errorf("Settings › Phones: %q", tt.Texts())
	}
}

func TestCompanionWaitsWhileAnAgentWorks(t *testing.T) {
	ut := newUpdateTest(t, fakeapi.OnePhone)
	ut.waitFor(t, "the agent's task", func() bool { return ut.anyRunning() })
	ut.api.SetCompanion("pixel-9", driver.CompanionOutdated)
	ut.updateTick(time.Now())
	ut.waitFor(t, "the companion's state", func() bool { return ut.comp.state["pixel-9"] == driver.CompanionOutdated })
	for i := 0; i < 3; i++ {
		ut.updateTick(time.Now())
		ut.sync()
	}
	if ut.companionUpdating("pixel-9") || len(ut.api.CompanionUpdates()) != 0 {
		t.Error("updated the companion while an agent works on the phone")
	}
	ut.settings.AutoUpdate = false
	ut2 := newUpdateTest(t, fakeapi.Companion)
	ut2.settings.AutoUpdate = false
	ut2.api.SetCompanion("pixel-9", driver.CompanionOutdated)
	ut2.updateTick(time.Now())
	ut2.sync()
	if ut2.companionUpdating("pixel-9") {
		t.Error("updated the companion with automatic updates off")
	}
}

func TestSettingsCheckNow(t *testing.T) {
	ut := newUpdateTest(t, fakeapi.Companion)
	var saved []Settings
	ut.opt.OnSettings = func(_, s Settings) { saved = append(saved, s) }
	ut.page, ut.set.sec = pageSettings, secAdvanced
	tt := mg.NewTester(ut.view, 1280, 820)
	if !hasText(tt, "Update automatically") || !hasText(tt, "Pinky 2026.1107.1") {
		t.Fatalf("Settings › Advanced: %q", tt.Texts())
	}
	if err := tt.Click("Check now"); err != nil {
		t.Fatal(err)
	}
	ut.waitFor(t, "the check", func() bool { return !ut.upd.checking })
	tt.Frame()
	if !hasText(tt, "Pinky 2026.1107.2 is available.") {
		t.Errorf("after Check now: %q", tt.Texts())
	}
	if err := tt.Click("Update automatically"); err != nil {
		t.Fatal(err)
	}
	if len(saved) != 1 || saved[0].AutoUpdate {
		t.Errorf("turning automatic updates off saved %+v", saved)
	}

	// The same version: up to date, said once.
	ut.u.Version = "2026.1107.2"
	ut.upd.rel = nil
	ut.checkUpdate(true)
	ut.waitFor(t, "the check", func() bool { return !ut.upd.checking })
	tt.Frame()
	if !hasText(tt, "Pinky is up to date") || !hasText(tt, "Up to date. Checked just now.") {
		t.Errorf("up to date: %q", tt.Texts())
	}
	// A development build.
	ut.u.Version, ut.opt.Version = update.DevVersion, update.DevVersion
	tt.Frame()
	if !hasText(tt, "Development builds don't update themselves.") {
		t.Errorf("a development build: %q", tt.Texts())
	}
}

func TestRelaunchArgs(t *testing.T) {
	for _, c := range []struct {
		in   []string
		bg   bool
		want []string
	}{
		{nil, false, nil},
		{nil, true, []string{"--background"}},
		{[]string{"app", "--background", "--fake"}, false, []string{"--fake"}},
		{[]string{"--theme", "dark", "-background=true"}, true, []string{"--theme", "dark", "--background"}},
	} {
		if got := relaunchArgs(c.in, c.bg); !slices.Equal(got, c.want) {
			t.Errorf("relaunchArgs(%q, %v) = %q, want %q", c.in, c.bg, got, c.want)
		}
	}
	env := relaunchEnv([]string{"HOME=/Users/x", "PINKY_HOME=/tmp/h", "PINKY_UPDATE_FEED=http://127.0.0.1:1/latest.json", "MYGO_AUTOMATION=/tmp/s", "PATH=/bin"})
	if !slices.Equal(env, []string{"PINKY_HOME=/tmp/h", "PINKY_UPDATE_FEED=http://127.0.0.1:1/latest.json", "MYGO_AUTOMATION=/tmp/s"}) {
		t.Errorf("relaunchEnv = %q", env)
	}
}

// TestUpdateScreenshots renders the update card, its notes and What's new
// in light and dark into $PINKY_SCREENSHOTS, for the notes.
func TestUpdateScreenshots(t *testing.T) {
	dir := os.Getenv("PINKY_SCREENSHOTS")
	if dir == "" {
		t.Skip("set PINKY_SCREENSHOTS to a folder to write the update screenshots")
	}
	ut := newUpdateTest(t, fakeapi.Companion)
	ut.check(t)
	shot := func(name string, dark bool) {
		t.Helper()
		tt := mg.NewTester(ut.view, 1280, 820)
		tt.SetScale(2)
		tt.SetDark(dark)
		tt.Frame()
		tt.Frame()
		if dark {
			name += "-dark"
		}
		f, err := os.Create(filepath.Join(dir, name+".png"))
		if err != nil {
			t.Fatal(err)
		}
		defer f.Close()
		if err := png.Encode(f, tt.Image()); err != nil {
			t.Fatal(err)
		}
	}
	for _, dark := range []bool{false, true} {
		shot("update-card", dark)
		ut.upd.notesOpen = true
		shot("update-notes", dark)
		ut.upd.notesOpen = false
	}
	ut.upd.phase, ut.upd.done, ut.upd.total = updDownloading, 18<<20, 41<<20
	shot("update-downloading", false)
	ut.upd.phase = updIdle
	// The companion's card: the update Pinky will make, then making it.
	ut.comp.state["pixel-9"], ut.comp.checked["pixel-9"] = driver.CompanionOutdated, time.Now()
	shot("companion-outdated", false)
	ut.upd.comp = map[string]*compAuto{"pixel-9": {running: true}}
	shot("companion-updating", false)
	ut.upd.comp = nil
	ut.comp.state["pixel-9"] = driver.CompanionOn
	ut.upd.rel = nil
	ut.u.Version, ut.opt.Version, ut.opt.Changelog = "2026.1107.2", "2026.1107.2", testChangelog
	ut.u.Change(func(s *update.State) { s.Launched("2026.1107.1"); s.Launched("2026.1107.2") })
	ut.u.Change(func(s *update.State) {
		s.Changes = []update.Change{{Kind: "companion", Device: "Pixel 9", From: "0.1.0 (75)", To: "0.1.0 (130)", At: time.Now()}}
	})
	for _, dark := range []bool{false, true} {
		shot("whats-new-card", dark)
		ut.upd.newsOpen = true
		shot("whats-new", dark)
		ut.upd.newsOpen = false
	}
}

func TestAutomaticUpdateBacksOffAfterAFailure(t *testing.T) {
	ut := newUpdateTest(t, fakeapi.Companion)
	ut.check(t)
	good := ut.upd.rel.Asset
	ut.upd.rel.Asset.SHA256 = hexenc.EncodeToString(make([]byte, 32)) // the download will not match
	now := time.Now()
	ut.updateTick(now)
	ut.waitFor(t, "the failed download", func() bool { return ut.upd.phase == updIdle && ut.upd.failures == 1 })
	if ut.quits != 0 || ut.u.State().Failed != "" {
		t.Fatalf("a damaged download: quits %d, state %+v", ut.quits, ut.u.State())
	}
	if d := ut.upd.retryAt.Sub(now); d < 59*time.Minute || d > 61*time.Minute {
		t.Errorf("retry in %v, want an hour", d)
	}
	ut.updateTick(now.Add(30 * time.Minute))
	if ut.upd.phase != updIdle {
		t.Fatal("tried again before the hour")
	}
	ut.upd.rel.Asset = good
	ut.updateTick(now.Add(61 * time.Minute))
	ut.waitFor(t, "the second try", func() bool { return ut.quits > 0 })
	if ut.upd.failures != 0 {
		t.Errorf("failures %d after a good install", ut.upd.failures)
	}
}

// TestCompanionOldAndroid: a phone older than Android 10 cannot take the
// app, so its page offers no install, and the checkup and Settings › Phones
// say it needs Android 10.
func TestCompanionOldAndroid(t *testing.T) {
	if got := companionLine(driver.CompanionOldAndroid); got != "Pinky on the phone needs Android 10 or later" {
		t.Errorf("companionLine = %q", got)
	}
	ta := newTestApp(t, fakeapi.Companion)
	ta.api.SetCompanion("pixel-9", driver.CompanionOldAndroid)
	ta.sync()
	tt := mg.NewTester(ta.view, 1280, 820)
	ta.waitFor(t, "the companion state", func() bool { tt.Frame(); return ta.comp.state["pixel-9"] == driver.CompanionOldAndroid })
	tt.Frame()
	if hasText(tt, locales.CompanionInstallTitle()) {
		t.Errorf("offers to install the app: %q", tt.Texts())
	}
	if err := tt.Click("More phone controls"); err != nil {
		t.Fatal(err)
	}
	tt.Frame()
	if err := tt.Click("Checkup"); err != nil {
		t.Fatal(err)
	}
	ta.frameUntil(t, tt, "the checkup", func() bool { r := ta.checkupOf("pixel-9"); return r != nil && r.have })
	found := false
	for _, s := range tt.Texts() {
		found = found || strings.HasPrefix(s, "Needs Android 10 or later (this phone has Android ")
	}
	if !found {
		t.Errorf("the checkup does not say it needs Android 10: %q", tt.Texts())
	}
	ta.page, ta.set.sec = pageSettings, secPhones
	tt.Frame()
	if !hasText(tt, "Pinky on the phone needs Android 10 or later") {
		t.Errorf("Settings › Phones: %q", tt.Texts())
	}
}
