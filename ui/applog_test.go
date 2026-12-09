package ui

import (
	"bytes"
	hexenc "encoding/hex"
	"errors"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/DIYgod/pinky/cmd/pinky/locales"
	"github.com/DIYgod/pinky/internal/gateway"
	"github.com/DIYgod/pinky/internal/mcp"
	"github.com/DIYgod/pinky/ui/fakeapi"
)

// appLog is the app's log in a test: its lines as pinky.log has them,
// written from the main thread and from the client's goroutines.
type appLog struct {
	mu  sync.Mutex
	buf bytes.Buffer
}

func (l *appLog) Write(p []byte) (int, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.buf.Write(p)
}

func (l *appLog) String() string {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.buf.String()
}

// logInto gives a's client a log that writes into a new appLog, as
// cmd/pinky gives it pinky.log.
func logInto(a *app) *appLog {
	l := &appLog{}
	a.opt.Log = slog.New(slog.NewTextHandler(l, nil))
	return l
}

// wantLog fails unless the log has each of want, in that order.
func wantLog(t *testing.T, l *appLog, want ...string) {
	t.Helper()
	got := l.String()
	at := 0
	for _, w := range want {
		i := strings.Index(got[at:], w)
		if i < 0 {
			t.Errorf("the log lacks %s after what came before:\n%s", w, got)
			return
		}
		at += i + len(w)
	}
}

// TestAFailedUpdateCheckIsLogged: a check that fails says nothing in the
// window unless the person asked, and says why in the app's log, which
// feedback carries.
func TestAFailedUpdateCheckIsLogged(t *testing.T) {
	ut := newUpdateTest(t, fakeapi.Companion)
	l := logInto(ut.app)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Error(w, "down", http.StatusInternalServerError)
	}))
	t.Cleanup(srv.Close)
	ut.u.Feed = srv.URL + "/latest.json"
	ut.check(t)
	if ut.upd.rel != nil || ut.upd.checkErr != "" {
		t.Errorf("after a failed check: release %+v, error shown %q", ut.upd.rel, ut.upd.checkErr)
	}
	wantLog(t, l, `level=WARN msg="pinky: update check failed" err="GET `+srv.URL+`/latest.json: 500 Internal Server Error"`)
}

// TestUpdatesAreLogged: the app's log tells an automatic update's story:
// the try that failed, with why, then the one that worked and the restart
// for it.
func TestUpdatesAreLogged(t *testing.T) {
	ut := newUpdateTest(t, fakeapi.Companion)
	l := logInto(ut.app)
	ut.check(t)
	good := ut.upd.rel.Asset
	ut.upd.rel.Asset.SHA256 = hexenc.EncodeToString(make([]byte, 32)) // the download will not match
	now := time.Now()
	ut.updateTick(now)
	ut.waitFor(t, "the failed download", func() bool { return ut.upd.phase == updIdle && ut.upd.failures == 1 })
	ut.upd.rel.Asset = good
	ut.updateTick(now.Add(61 * time.Minute))
	ut.waitFor(t, "the restart", func() bool { return ut.quits > 0 })
	wantLog(t, l,
		`level=INFO msg="pinky: updating" version=2026.1107.2 automatic=true`,
		`level=WARN msg="pinky: update failed" automatic=true err=`,
		`level=INFO msg="pinky: updating" version=2026.1107.2 automatic=true`,
		`level=INFO msg="pinky: restarting for the update" version=2026.1107.2 automatic=true`,
	)
}

// refusingPayAPI is payAPI with a gateway that takes no answer.
type refusingPayAPI struct{ *payAPI }

func (refusingPayAPI) Decide(string, gateway.Decision, string) error { return gateway.ErrUnknownNeed }

// TestScheduleDenyFailureIsLogged: a payment that a scheduled task nobody
// watches could not deny waits for the person, and the app's log says so,
// with the phone, which feedback takes out.
func TestScheduleDenyFailureIsLogged(t *testing.T) {
	ta := newTestApp(t, fakeapi.OnePhone)
	l := logInto(ta.app)
	pa := &payAPI{API: ta.api, decided: map[string]string{}, needs: []gateway.NeedView{
		{ID: "pay", Kind: gateway.NeedApproval, Agent: mcp.BuiltinName, DeviceID: "p1", Rule: "Payments"},
	}}
	ta.app.api = refusingPayAPI{pa}
	schedHost{ta.app}.denyPayments("p1", map[string]bool{})
	wantLog(t, l, `level=WARN msg="pinky: scheduled task: could not deny a payment" device=p1 err="unknown or finished request"`)
}

// TestAFailedActionStaysOutOfTheLog: the person's own action that failed
// shows its error in a toast, and stays out of the app's log, which
// feedback carries into public issues: the action is named in the
// person's language, and a driver's error may quote what they typed.
func TestAFailedActionStaysOutOfTheLog(t *testing.T) {
	ta := newTestApp(t, fakeapi.OnePhone)
	l := logInto(ta.app)
	typed := errors.New(`character 'é': without the pasteboard service only printable ASCII can be typed on iPhone`)
	ta.call("p1", locales.MirrorCallType(), func() error { return typed })
	// The call logs before it posts its toast, so the toast comes after
	// anything it wrote.
	toast := locales.ToastCouldNot(locales.MirrorCallType(), typed.Error())
	ta.waitFor(t, "the toast", func() bool { return slices.Contains(ta.toasts, toast) })
	if got := l.String(); strings.Contains(got, "pasteboard") || strings.Contains(got, "é") || strings.Contains(got, "pinky: "+locales.MirrorCallType()) {
		t.Errorf("the log has the failed action:\n%s", got)
	}
}
