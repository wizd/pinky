package gateway

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/DIYgod/pinky/internal/driver"
)

// Background displays (round three, decision 3): with background on for a
// phone, a lease works on a second display the driver opens
// (driver.Backgrounder), so the phone's own screen stays free for the
// person, or off and locked. The agent's reads, actions, screenshots and
// recording use that display; the phone's lock does not stop the agent,
// and the person's touches on the phone or on the mirror do not pause it
// (the Take over button still does). When the display cannot be opened,
// or an app refuses to run on it (the driver's Launch returns
// driver.ErrUnsupported), the task moves to the phone's own screen for
// good, and the agent's next result says so. A display that closes by
// itself while the phone stays connected (driver.Ender) is replaced once
// per task; after a second, the task moves to the phone's own screen.

// bgOpenTimeout bounds opening a background display.
const bgOpenTimeout = 20 * time.Second

// personRecent is how recently the person must have used the phone's own
// screen for a task leaving its background display to wait for them.
const personRecent = time.Minute

// SetBackground sets whether agents work on a phone's background display
// instead of its main screen. It applies from the next task (a running
// one keeps the screen it started on) and is saved per phone. A phone whose driver has no background displays returns
// driver.ErrUnsupported while it is connected.
func (g *Gateway) SetBackground(deviceID string, on bool) error {
	d, err := g.device(deviceID)
	if err != nil {
		return err
	}
	g.mu.Lock()
	if dev := d.dev; on && dev != nil {
		if !backgroundWorks(dev) {
			g.mu.Unlock()
			return fmt.Errorf("%s cannot run apps on a background display: %w", d.name(), driver.ErrUnsupported)
		}
	}
	g.background[d.id] = on
	if g.store != nil {
		id := d.id
		g.rec.do(func(ctx context.Context) error { return g.store.SetDeviceBackground(ctx, id, on) })
	}
	g.mu.Unlock()
	g.emit(Event{Kind: EventDevices, DeviceID: d.id})
	return nil
}

// Background reports whether agents work on a phone's background display:
// the person's choice, else the driver's default (driver.BackgroundDefaulter).
func (g *Gateway) Background(deviceID string) bool {
	g.mu.Lock()
	defer g.mu.Unlock()
	d := g.devices[deviceID]
	if d == nil {
		return g.background[deviceID]
	}
	return g.backgroundLocked(d)
}

// backgroundLocked is Background for a known phone.
func (g *Gateway) backgroundLocked(d *device) bool {
	if on, ok := g.background[d.id]; ok {
		return on
	}
	if bd, ok := d.dev.(driver.BackgroundDefaulter); ok {
		return backgroundWorks(d.dev) && bd.BackgroundByDefault()
	}
	return false
}

// ErrOwnScreen is what AgentStream answers, along with driver.ErrNotFound,
// while a task works on the phone's own screen for the rest of it: it
// moved there, or never had a background display. No display opens for
// it, so a window showing the agent's screen stops asking until the next
// task.
var ErrOwnScreen = errors.New("the task works on the phone's own screen")

// AgentStream returns the live video of the background display an agent
// is working on, or driver.ErrNotFound when none is open (with
// ErrOwnScreen when none will open during this task).
func (g *Gateway) AgentStream(ctx context.Context, deviceID string, opt driver.StreamOptions) (driver.Stream, error) {
	d, err := g.device(deviceID)
	if err != nil {
		return nil, err
	}
	g.mu.Lock()
	var bg driver.Device
	own := false
	if l := d.lease; l != nil {
		bg = l.bg
		own = !l.bgWanted || l.bgOff
	}
	g.mu.Unlock()
	if bg == nil && own {
		return nil, fmt.Errorf("no agent works on a background display of %s: %w (%w)", d.name(), ErrOwnScreen, driver.ErrNotFound)
	}
	if bg == nil {
		return nil, fmt.Errorf("no agent works on a background display of %s: %w", d.name(), driver.ErrNotFound)
	}
	return g.watch(ctx, hubKey(d.id, true), bg, opt)
}

// readyScreen gets the screen the agent uses ready before a call reads or
// acts on it: the background display when the person wants one (opening
// it, again after the phone dropped or the display closed by itself),
// otherwise the phone's own screen, woken when it is off. When the task
// moves to the phone's screen, the agent's next result says so (finish).
func (g *Gateway) readyScreen(ctx context.Context, l *lease) {
	d := l.dev
	g.mu.Lock()
	closed, left := g.endedBackgroundLocked(l)
	want := l.bgWanted && !l.bgOff && l.bg == nil && !l.ended
	dev := d.dev
	g.mu.Unlock()
	if closed != nil {
		// Its stream stops before the new display's starts under the same
		// key.
		g.stopHub(hubKey(d.id, true), errors.New("the background display closed"))
		go closed.Close()
		g.emit(Event{Kind: EventDevices, DeviceID: d.id})
	}
	if want && dev != nil {
		if b, ok := dev.(driver.Backgrounder); ok {
			g.openBackground(ctx, l, b)
		} else {
			g.mu.Lock()
			l.bgOff = true
			g.mu.Unlock()
		}
	}
	if (want && dev != nil) || left {
		// The display did not open, or closed again, so the task moves to
		// the phone's own screen. As in leaveForPhone, a person who used
		// that screen in the last minute (whose touches did not pause the
		// task while it worked on its display) keeps it until they hand it
		// over.
		g.mu.Lock()
		using := l.bg == nil && !l.ended && d.lease == l && !d.person && time.Since(d.personAt) < personRecent
		g.mu.Unlock()
		if using {
			g.takeOver(d, false)
		}
	}
	g.mu.Lock()
	onBG := l.bg != nil
	g.mu.Unlock()
	if !onBG {
		g.wake(ctx, d)
	}
}

// errBackgroundClosed is a read's error when the background display closed
// by itself during the call (driver.Ender). Nothing was done: the agent's
// next call gets another display, or the phone's own screen (readyScreen).
var errBackgroundClosed = errors.New("the background display closed")

// endedBackgroundLocked handles a background display that closed by itself
// while the phone stayed connected (driver.Ender), taking its apps with
// it. The first in a task is dropped and returned for the caller to close,
// so that readyScreen opens another; after that, the task moves to the
// phone's own screen and left is set. The agent's next result says what
// happened. Callers hold g.mu.
func (g *Gateway) endedBackgroundLocked(l *lease) (closed driver.Device, left bool) {
	e, ok := l.bg.(driver.Ender)
	if !ok || l.ended {
		return nil, false
	}
	why := e.Ended()
	if why == nil {
		return nil, false
	}
	d := l.dev
	g.log.Warn("background display closed by itself", "device", d.id, "err", why, "earlier", l.bgLost)
	if l.bgLost > 0 {
		g.leaveBackgroundLocked(l, fmt.Sprintf("The background display on %s closed again (%v), and the apps open on it closed with it, so the task runs on the phone's own screen.", d.name(), why))
		return nil, true
	}
	l.bgLost++
	closed, l.bg = l.bg, nil
	l.bgNote = joinNote(l.bgNote, fmt.Sprintf("The background display on %s closed (%v), and the apps open on it closed with it, so open them again.", d.name(), why))
	d.kept = nil
	if p := d.shot; p != nil {
		g.dropShotLocked(d, p)
	}
	g.inputLocked(d)
	return closed, false
}

// openBackground opens a background display for the lease, or moves the
// task to the phone's screen when it cannot.
func (g *Gateway) openBackground(ctx context.Context, l *lease, b driver.Backgrounder) {
	d := l.dev
	// One display per lease, whichever call gets here first.
	d.act.Lock()
	defer d.act.Unlock()
	g.mu.Lock()
	again := l.bg != nil || l.bgOff || l.ended
	g.mu.Unlock()
	if again {
		return
	}
	octx, cancel := context.WithTimeout(ctx, bgOpenTimeout)
	defer cancel()
	bg, err := b.OpenBackground(octx, driver.BackgroundOptions{})
	g.mu.Lock()
	defer g.mu.Unlock()
	if err != nil {
		l.bgOff = true
		l.bgNote = joinNote(l.bgNote, fmt.Sprintf("Pinky could not open a background display on %s (%v), so the task runs on the phone's own screen.", d.name(), err))
		g.log.Warn("background display", "device", d.id, "err", err)
		// A recording of the display that closed (or went with the
		// phone) goes on with the phone's own screen.
		if v := d.video; v != nil {
			v.mu.Lock()
			onBG := v.key == hubKey(d.id, true)
			v.mu.Unlock()
			if onBG {
				g.moveVideoLocked(d, hubKey(d.id, false))
			}
		}
		return
	}
	if l.ended || d.lease != l {
		go bg.Close()
		return
	}
	l.bg = bg
	// Pictures of the phone's screen do not show this display.
	d.kept = nil
	if p := d.shot; p != nil {
		g.dropShotLocked(d, p)
	}
	g.inputLocked(d)
	if g.recordOn {
		if d.video != nil {
			g.moveVideoLocked(d, hubKey(d.id, true))
		} else {
			g.startVideoLocked(l)
		}
	}
	g.emit(Event{Kind: EventDevices, DeviceID: d.id})
}

// leaveBackgroundLocked moves a task from its background display to the
// phone's own screen for the rest of the task. Callers hold g.mu.
func (g *Gateway) leaveBackgroundLocked(l *lease, why string) {
	bg := l.bg
	if bg == nil {
		return
	}
	d := l.dev
	l.bg, l.bgOff = nil, true
	if why != "" {
		l.bgNote = joinNote(l.bgNote, why)
	}
	d.kept = nil
	if p := d.shot; p != nil {
		g.dropShotLocked(d, p)
	}
	g.inputLocked(d)
	g.moveVideoLocked(d, hubKey(d.id, false))
	go func() {
		g.stopHub(hubKey(d.id, true), errors.New("the background display closed"))
		bg.Close()
	}()
	g.emit(Event{Kind: EventDevices, DeviceID: d.id})
}

// closeBackgroundLocked closes a lease's background display when the lease
// ends. Callers hold g.mu.
func (g *Gateway) closeBackgroundLocked(l *lease) {
	bg := l.bg
	if bg == nil {
		return
	}
	l.bg = nil
	d := l.dev
	d.kept = nil
	if p := d.shot; p != nil {
		g.dropShotLocked(d, p)
	}
	go func() {
		g.stopHub(hubKey(d.id, true), errors.New("the background display closed"))
		bg.Close()
	}()
}

// background reports whether the lease works on a background display: one
// is open, or its next call opens one (the first, or another after the
// phone dropped). Callers hold g.mu.
func (l *lease) background() bool {
	return l.bg != nil || (l.bgWanted && !l.bgOff)
}

func joinNote(a, b string) string {
	switch {
	case a == "":
		return b
	case b == "":
		return a
	}
	return a + " " + b
}

// leaveForLaunch moves the task to the phone's own screen after an app
// refused the background display, and returns the phone's device to
// launch it on, or a result when the phone cannot take it now.
func (g *Gateway) leaveForLaunch(ctx context.Context, l *lease, p *prep, cause error) (driver.Device, *Result) {
	name := p.launch.Name
	if name == "" {
		name = p.launch.ID
	}
	g.log.Info("app refused the background display", "device", l.dev.id, "app", name, "err", cause)
	return g.leaveForPhone(ctx, l, name+" does not run on a background display", "nothing was opened")
}

// leaveForPhone moves the task to the phone's own screen for the rest of
// it, for the reason why ("Dinely does not run on a background display"),
// and returns the phone's device, or a result saying that nothing
// happened ("nothing was opened") when the phone cannot take it now.
func (g *Gateway) leaveForPhone(ctx context.Context, l *lease, why, nothing string) (driver.Device, *Result) {
	d := l.dev
	g.mu.Lock()
	g.leaveBackgroundLocked(l, why+", so the task moved to the phone's own screen.")
	dev := d.dev
	using := time.Since(d.personAt) < personRecent
	g.mu.Unlock()
	if dev == nil {
		return nil, errResult(ErrDeviceOffline, "%s is offline. Nothing was done.", d.name())
	}
	if using {
		// The person has been using the phone's screen, which background
		// work left to them: they get it until they hand it over.
		g.takeOver(d, false)
		g.mu.Lock()
		l.tookOverSeen = true
		g.mu.Unlock()
		return nil, statusResult(StatusTookOver, "%s, and the person is using the phone's own screen, so %s and the agent is paused. Call phone_handoff to wait until they let you use it.", why, nothing)
	}
	g.wake(ctx, d)
	g.checkLock(ctx, d)
	g.mu.Lock()
	locked := d.locked
	g.mu.Unlock()
	if locked {
		// An unlock window unlocks it, when one may; the caller holds d.act.
		if r := g.windowUnlock(l, "", true); !r.unlocked() {
			return nil, statusResult(StatusLocked, "%s", lockedNote(r, fmt.Sprintf(
				"%s, and the phone's own screen is locked, so %s. Call phone_handoff so the person can unlock it.", why, nothing)))
		}
	}
	return dev, nil
}

// ownScreenHint tells an agent on a background display how to reach the
// home screen, which only the phone's own screen has.
const ownScreenHint = "For work on the home screen itself (moving app icons, folders, widgets), " +
	"call phone_connect again with the same task and own_screen: true to work on the phone's own screen."

// useOwnScreen moves a task that would work on a background display to
// the phone's own screen for the rest of it, as the agent asked
// (phone_connect own_screen), and reports whether it moved. As when an
// app refuses the display (leaveForPhone), the person keeps a screen they
// used in the last minute: the task starts paused until they hand it
// over, and a locked screen waits for them to unlock it (firstScreen
// says so). The agent's next result says where the task runs.
func (g *Gateway) useOwnScreen(l *lease) bool {
	d := l.dev
	g.mu.Lock()
	if !l.bgWanted || l.bgOff || l.ended {
		g.mu.Unlock()
		return false
	}
	if l.bg != nil {
		g.leaveBackgroundLocked(l, "")
	} else {
		l.bgOff = true
	}
	l.bgNote = joinNote(l.bgNote, "As asked, this task works on the phone's own screen, not on a background display.")
	using := !d.person && time.Since(d.personAt) < personRecent
	g.mu.Unlock()
	g.log.Info("task moved to the phone's own screen", "device", d.id, "task", l.task.id)
	if using {
		g.takeOver(d, false)
		g.mu.Lock()
		l.tookOverSeen = true
		g.mu.Unlock()
	}
	return true
}

// A handoff an agent opens while it works on a background display first
// moves the apps open there to the phone's own screen (driver.AppMover,
// GitHub issue #289). On the display they are out of the person's reach:
// the phone does not show it, its mirror takes no input, and opening the
// app on the phone brings up its task on the display again. So whatever
// the agent hands over in them (an install to confirm, a sign-in, a code
// to type) the person could not do. The task then works on the phone's own
// screen for the rest of it, as when an app refuses the display, and the
// phone's screen is turned on, never unlocked: a locked phone shows its
// lock screen, and the app is in front once the person unlocks it.
//
// Nothing moves for a handoff that only asks for the unlock or for the
// step a phone waits for, nor while the person holds the phone (Take over
// is how they use their own apps during background work, which the agent's
// apps would cover), nor from a display with no app open. When the app in
// front cannot be moved, the display stays open, as closing it would close
// the app; the handoff opens all the same and the agent hears that the
// person may not reach the app.

// moveAppsTimeout bounds moving the apps for a handoff: a few shell
// commands on Android.
const moveAppsTimeout = 15 * time.Second

// What the agent hears of the apps a handoff moved (handoffStuckNote: could
// not move, with why).
const (
	handoffMovedNote = "For the handoff, the apps open on the background display moved to the phone's own screen, " +
		"where the person can reach them and where the task continues."
	handoffStuckNote = "Pinky could not move the apps open on the background display to the phone's own screen for the handoff (%v), " +
		"so the app may still be on that display, where the person cannot reach it. If they need it, once the handoff ends " +
		"call phone_connect again with the same task and own_screen: true, open the app on the phone's own screen and hand off again."
)

// moveForHandoff moves the apps on the lease's background display to the
// phone's own screen for a handoff about to open, as described above. It
// returns what the agent hears of it, "" when nothing was to move, or a
// result when the handoff cannot open now. The caller holds nothing.
func (g *Gateway) moveForHandoff(ctx context.Context, l *lease) (string, *Result) {
	d := l.dev
	g.mu.Lock()
	bg := l.bg
	skip := bg == nil || d.person || l.ended
	g.mu.Unlock()
	m, ok := bg.(driver.AppMover)
	if skip || !ok {
		return "", nil
	}
	// No action reads or acts on the display meanwhile.
	if !lockAct(ctx, d) {
		if ctx.Err() != nil {
			return "", errResult(ErrInternal, "The call was cancelled. Nothing was done.")
		}
		return "", busyOutOfTime(g.opt.CallBudget)
	}
	g.mu.Lock()
	same := l.bg == bg && !d.person && !l.ended
	g.mu.Unlock()
	if !same {
		d.act.Unlock()
		return "", nil
	}
	mctx, cancel := context.WithTimeout(ctx, moveAppsTimeout)
	moved, err := m.MoveAppsToMain(mctx)
	cancel()
	if err != nil {
		d.act.Unlock()
		g.log.Warn("moving the apps on the background display for a handoff", "device", d.id, "moved", moved, "err", err)
		return fmt.Sprintf(handoffStuckNote, err), nil
	}
	if moved == 0 {
		d.act.Unlock()
		return "", nil
	}
	g.mu.Lock()
	if l.bg == bg {
		// Closing the display closes what is left on it.
		g.leaveBackgroundLocked(l, "")
	}
	g.mu.Unlock()
	d.act.Unlock()
	g.log.Info("moved the apps on the background display to the phone's own screen for a handoff", "device", d.id, "apps", moved)
	g.wake(ctx, d)
	return handoffMovedNote, nil
}

// takeMovedNote returns what the agent heard when handoff id opened of the
// apps it moved, if any, for the handoff's last result, and forgets it.
func (g *Gateway) takeMovedNote(l *lease, id string) string {
	g.mu.Lock()
	defer g.mu.Unlock()
	if l.movedFor != id {
		return ""
	}
	note := l.movedNote
	l.movedFor, l.movedNote = "", ""
	return note
}

// sameDevice compares two devices without panicking on a type that cannot
// be compared.
func sameDevice(a, b driver.Device) (same bool) {
	defer func() {
		if recover() != nil {
			same = false
		}
	}()
	return a == b
}
