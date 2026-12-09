package telemetry

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/DIYgod/pinky/internal/demo"
	"github.com/DIYgod/pinky/internal/driver"
	"github.com/DIYgod/pinky/internal/gateway"
)

// companionScript is what installs, reinstalls and automatic updates of a
// companionPhone's companion app do.
type companionScript struct {
	mu         sync.Mutex
	installErr error
	res        driver.CompanionReplace
	replaceErr error
	update     driver.CompanionUpdate
	updateErr  error
}

func (s *companionScript) set(installErr error, res driver.CompanionReplace, replaceErr error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.installErr, s.res, s.replaceErr = installErr, res, replaceErr
}

func (s *companionScript) setUpdate(res driver.CompanionUpdate, err error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.update, s.updateErr = res, err
}

// companionPhone is a demo Android phone whose companion app installs,
// reinstalls and updates as its script says.
type companionPhone struct {
	driver.Device
	s *companionScript
}

func (p companionPhone) CompanionState(context.Context) (driver.CompanionState, error) {
	return driver.CompanionReady, nil
}

func (p companionPhone) InstallCompanion(context.Context) error {
	p.s.mu.Lock()
	defer p.s.mu.Unlock()
	return p.s.installErr
}

func (p companionPhone) ReplaceCompanion(context.Context) (driver.CompanionReplace, error) {
	p.s.mu.Lock()
	defer p.s.mu.Unlock()
	return p.s.res, p.s.replaceErr
}

func (p companionPhone) UpdateCompanion(context.Context) (driver.CompanionUpdate, error) {
	p.s.mu.Lock()
	defer p.s.mu.Unlock()
	return p.s.update, p.s.updateErr
}

// companionProvider serves demo phones as companionPhones.
type companionProvider struct {
	*demo.Provider
	s *companionScript
}

func (p companionProvider) Open(ctx context.Context, id string) (driver.Device, error) {
	d, err := p.Provider.Open(ctx, id)
	if err != nil {
		return nil, err
	}
	return companionPhone{Device: d, s: p.s}, nil
}

// companionGateway is a real gateway on one demo Android phone, "pixel",
// whose companion app does what s says, wrapped for the desktop client
// and counting into the returned client.
func companionGateway(t *testing.T, s *companionScript) (*gateway.Gateway, *Gateway, *Client) {
	t.Helper()
	prov := companionProvider{Provider: demo.NewProvider(driver.Android, demo.NewDevice("pixel", "Pixel 9", driver.Android)), s: s}
	g, err := gateway.New(gateway.Options{Providers: []driver.Provider{prov}, NoScreenshots: true, TrustNewAgents: true,
		PollInterval: 5 * time.Millisecond, DiscoverEvery: 20 * time.Millisecond})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { g.Close() })
	c := openTest(t, t.TempDir(), &fakeBackend{}, newClock(), true)
	wg := WrapGateway(g, c)
	for deadline := time.Now().Add(5 * time.Second); ; time.Sleep(5 * time.Millisecond) {
		if _, err := wg.CompanionState(context.Background(), "pixel"); err == nil {
			break
		} else if time.Now().After(deadline) {
			t.Fatalf("the phone did not open: %v", err)
		}
	}
	return g, wg, c
}

// wantCounts checks that c counted exactly want, and that no counter holds
// any of words.
func wantCounts(t *testing.T, c *Client, want map[string]int64, words ...string) {
	t.Helper()
	got := c.Report().Counts
	for k, n := range want {
		if got[k] != n {
			t.Errorf("%s = %d, want %d", k, got[k], n)
		}
	}
	if len(got) != len(want) {
		t.Errorf("counted %v, want only %v", got, want)
	}
	for k := range got {
		for _, w := range words {
			if strings.Contains(k, w) {
				t.Errorf("a counter holds %q: %s", w, k)
			}
		}
	}
}

// TestCountsCompanionInstalls: installs and reinstalls of the companion app
// the person asks for count by what they did, through a real gateway. An app
// signed with another key counts apart from other failures, a newer one
// apart from one that only a reinstall replaces, and so does an install the
// phone refused over USB; a reinstall counts by whether it deleted the app's
// data (also where the new app's service then did not come on), kept it, or
// removed the app and installed nothing. Each passes its result and error
// on as they were, and no counter holds a version, a key, Android's error
// or the phone.
func TestCountsCompanionInstalls(t *testing.T) {
	s := &companionScript{}
	_, wg, c := companionGateway(t, s)
	ctx := context.Background()

	for _, err := range []error{
		nil,
		fmt.Errorf("android: the installed companion is signed with key ab12cd34: %w", driver.ErrNeedsReplace),
		fmt.Errorf("android: the installed companion 2026.1108.510 (510) is newer than the bundled 2026.1206.1 (480): %w", driver.ErrNewerElsewhere),
		errors.New("android: install: Failure [INSTALL_FAILED_USER_RESTRICTED: Install canceled by user]"),
		errors.New("android: install: Failure [INSTALL_FAILED_INSUFFICIENT_STORAGE]"),
	} {
		s.set(err, driver.CompanionReplace{}, nil)
		if got := wg.InstallCompanion(ctx, "pixel"); got != err {
			t.Errorf("InstallCompanion = %v, want %v as it was", got, err)
		}
	}

	unverified := errors.New("android: install: Failure [INSTALL_FAILED_VERIFICATION_FAILURE]")
	for _, r := range []struct {
		res driver.CompanionReplace
		err error
	}{
		{driver.CompanionReplace{From: "2026.1101.1 (75)", To: "2026.1206.1 (480)", Replaced: true}, nil},
		{driver.CompanionReplace{From: "2026.1101.1 (75)", To: "2026.1206.1 (480)", Replaced: true, OldPublicKey: true}, nil},
		// Replaced, and then the new app's service did not come on: its
		// data is gone all the same.
		{driver.CompanionReplace{From: "2026.1101.1 (75)", To: "2026.1206.1 (480)", Replaced: true},
			&driver.CompanionStartError{Reason: driver.CompanionStartNotUnlocked, Detail: "the phone was not unlocked since it started"}},
		// In place, and then its service did not come on: nothing was
		// removed, so it counts as a failure.
		{driver.CompanionReplace{From: "2026.1101.1 (75)", To: "2026.1206.1 (480)"},
			&driver.CompanionStartError{Detail: "no answer within 10s"}},
		{driver.CompanionReplace{From: "2026.1101.1 (75)", To: "2026.1206.1 (480)"}, nil},  // in place after all
		{driver.CompanionReplace{From: "2026.1206.1 (480)", To: "2026.1206.1 (480)"}, nil}, // up to date
		{driver.CompanionReplace{To: "2026.1206.1 (480)"}, nil},                            // none was installed
		{driver.CompanionReplace{From: "2026.1101.1 (75)", Removed: true}, errors.New("android: install: Failure [INSTALL_FAILED_INSUFFICIENT_STORAGE]")},
		{driver.CompanionReplace{From: "2026.1108.510 (510)", To: "2026.1108.510 (510)"},
			fmt.Errorf("android: the installed companion is newer than the bundled one: %w", driver.ErrNewerElsewhere)},
		{driver.CompanionReplace{From: "2026.1101.1 (75)", To: "2026.1101.1 (75)"}, unverified},
		// The phone refused the check's install over USB: nothing removed.
		{driver.CompanionReplace{From: "2026.1101.1 (75)", To: "2026.1101.1 (75)"},
			errors.New("android: install: Failure [INSTALL_FAILED_USER_RESTRICTED: Install canceled by user]")},
		{driver.CompanionReplace{From: "2026.1101.1 (75)", To: "2026.1101.1 (75)"}, context.DeadlineExceeded},
	} {
		s.set(nil, r.res, r.err)
		res, err := wg.ReplaceCompanion(ctx, "pixel")
		if res != r.res || err != r.err {
			t.Errorf("ReplaceCompanion = %+v, %v, want %+v, %v as they were", res, err, r.res, r.err)
		}
	}
	if _, err := wg.ReplaceCompanion(ctx, "nope"); !errors.Is(err, gateway.ErrUnknownDevice) {
		t.Errorf("ReplaceCompanion of no phone: %v", err)
	}

	wantCounts(t, c, map[string]int64{
		"companion.installed": 1, "companion.install.needs_replace": 1,
		"companion.install.newer_elsewhere": 1, "companion.install.refused": 1, "companion.install.failed": 1,
		"companion.replaced": 3, "companion.replace.in_place": 2, "companion.replace.installed": 1,
		"companion.replace.removed": 1, "companion.replace.newer_elsewhere": 1, "companion.replace.refused": 1,
		"companion.replace.failed": 2, "companion.replace.timeout": 1, "companion.replace.not_found": 1,
	}, "pixel", "2026", "480", "ab12", "install_failed", "verification", "storage", "restricted", "service", "unlock")
	// A newer app signed with another key, which nothing replaces, never
	// counts as one that only a reinstall replaces.
	if got := errorName(fmt.Errorf("%w: %w", driver.ErrNeedsReplace, driver.ErrNewerElsewhere)); got != "newer_elsewhere" {
		t.Errorf("errorName of both = %q, want newer_elsewhere", got)
	}
}

// TestCountsCompanionUpdates: the client's automatic updates of the
// companion app count by what they did, through a real gateway: updated in
// place, or by why not, with a phone that would ask its owner, one that
// refused the install over USB, an agent holding the phone and an app
// signed with another key apart from other failures. One that found the
// app up to date did nothing and counts as nothing. Each passes its result
// and error on as they were, and no counter holds a version, a key,
// Android's error or the phone.
func TestCountsCompanionUpdates(t *testing.T) {
	s := &companionScript{}
	g, wg, c := companionGateway(t, s)
	ctx := context.Background()
	// The client finds the update as it finds any of the gateway's optional
	// methods, on the gateway.API it was given (ui.companionUpdater): the
	// wrapper's, which counts, not the embedded gateway's.
	var api gateway.API = wg
	cu, ok := api.(interface {
		UpdateCompanion(ctx context.Context, deviceID string) (driver.CompanionUpdate, error)
	})
	if !ok {
		t.Fatal("the client finds no UpdateCompanion")
	}
	for _, u := range []struct {
		res driver.CompanionUpdate
		err error
	}{
		{driver.CompanionUpdate{From: "2026.1101.1 (75)", To: "2026.1206.1 (480)", Updated: true}, nil},
		{driver.CompanionUpdate{From: "2026.1101.1 (75)", To: "2026.1206.1 (480)", Updated: true, ServiceOn: true}, nil},
		{driver.CompanionUpdate{From: "2026.1206.1 (480)", To: "2026.1206.1 (480)"}, nil}, // up to date
		{driver.CompanionUpdate{From: "2026.1101.1 (75)", To: "2026.1206.1 (480)"},
			fmt.Errorf("Google Play Protect checks apps installed over USB: %w", driver.ErrNeedsPerson)},
		{driver.CompanionUpdate{From: "2026.1101.1 (75)", To: "2026.1101.1 (75)"},
			fmt.Errorf("android: the installed companion is signed with key ab12cd34: %w", driver.ErrNeedsReplace)},
		{driver.CompanionUpdate{From: "2026.1108.510 (510)", To: "2026.1108.510 (510)"},
			fmt.Errorf("android: the installed companion is newer than the bundled one and signed with key ab12cd34: %w", driver.ErrNewerElsewhere)},
		{driver.CompanionUpdate{From: "2026.1101.1 (75)", To: "2026.1206.1 (480)"},
			errors.New("android: install: Failure [INSTALL_FAILED_USER_RESTRICTED: Install canceled by user]")},
		{driver.CompanionUpdate{From: "2026.1101.1 (75)", To: "2026.1206.1 (480)"},
			errors.New("android: install: Failure [INSTALL_FAILED_INSUFFICIENT_STORAGE]")},
		{driver.CompanionUpdate{From: "2026.1101.1 (75)", To: "2026.1206.1 (480)"}, context.DeadlineExceeded},
	} {
		s.setUpdate(u.res, u.err)
		if res, err := cu.UpdateCompanion(ctx, "pixel"); res != u.res || err != u.err {
			t.Errorf("UpdateCompanion = %+v, %v, want %+v, %v as they were", res, err, u.res, u.err)
		}
	}
	// While an agent holds the phone, the gateway does not try.
	sess := g.OpenSession(gateway.AgentInfo{Name: "Claude Code", Client: "claude-code 2.1"})
	defer sess.Close()
	if res := sess.Connect(ctx, gateway.ConnectRequest{Task: "Order lunch"}); res.IsError() || res.Status != gateway.StatusSettled {
		t.Fatalf("connect: %+v", res)
	}
	if _, err := cu.UpdateCompanion(ctx, "pixel"); !errors.Is(err, gateway.ErrPhoneInUse) {
		t.Errorf("UpdateCompanion while an agent holds the phone = %v, want ErrPhoneInUse", err)
	}
	if _, err := cu.UpdateCompanion(ctx, "nope"); !errors.Is(err, gateway.ErrUnknownDevice) {
		t.Errorf("UpdateCompanion of no phone: %v", err)
	}

	wantCounts(t, c, map[string]int64{
		"companion.updated": 2, "companion.update.needs_person": 1, "companion.update.needs_replace": 1,
		"companion.update.newer_elsewhere": 1, "companion.update.refused": 1, "companion.update.failed": 1,
		"companion.update.timeout": 1, "companion.update.in_use": 1, "companion.update.not_found": 1,
	}, "pixel", "nope", "2026", "480", "ab12", "install_failed", "restricted", "storage", "protect", "usb", "lunch", "claude")
}
