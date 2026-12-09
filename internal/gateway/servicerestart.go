package gateway

import (
	"context"
	"fmt"
	"slices"
	"sort"
	"strings"
	"time"

	"github.com/DIYgod/pinky/internal/approval"
	"github.com/DIYgod/pinky/internal/driver"
)

// Restarting the device service without a password
// (driver.QuietDeviceServiceRestarter).
//
// macOS's usbmuxd can lose an iPhone on Wi-Fi for up to an hour, and
// restarting it brings the phone back (internal/driver/ios/lost.go). Once
// the person allowed restarts without a password (Settings › Phones), the
// gateway restarts the service by itself when it lost a phone an agent
// uses: when the agent's call finds the phone lost, and on discovery while
// a task holds it. The agent's calls on the phone then wait for it to come
// back, until lostBackWait after the restart, whether the restart was
// their own, another call's or discovery's; one that comes while the
// restart runs waits for it to return first. Restarting drops every phone
// of the platform for a second or two, also on a cable, so it waits while
// one of them is in the middle of an action, and restarts at most once
// every quietRestartEvery. Every restart is logged, and the agents of the
// phones it dropped are told in their next result.
//
// A restart that did not bring a phone back is not repeated for it: one
// still lost lostBackWait after Pinky restarted the service for it is left
// to a person (a cable, its network) until the service lists it again
// (restartInVainLocked), so that a phone a restart cannot help does not
// have every iPhone and iPad on the computer dropped every
// quietRestartEvery. A phone on its own Personal Hotspot
// (driver.SetupOwnHotspot), which restarts never help, never gets one.

// quietRestartEvery is how long the gateway waits after a restart of a
// platform's device service before it restarts it by itself again. A
// variable for tests.
var quietRestartEvery = 5 * time.Minute

// lostBackWait is how long an agent's call waits for its phone to come
// back after Pinky restarted the device service for it. A variable for
// tests.
var lostBackWait = 30 * time.Second

// lostLocked reports whether the device service lost the phone on Wi-Fi.
// The caller holds g.mu.
func lostLocked(d *device) bool {
	return waitingLocked(d) && d.info.Setup == driver.SetupDeviceService
}

// serviceListed reports whether a provider lists a phone from its device
// service's own list, rather than as one the service is missing (the iOS
// provider's lost.go).
func serviceListed(info driver.Info) bool {
	switch info.Setup {
	case driver.SetupDeviceService, driver.SetupOwnHotspot, driver.SetupNotOnWiFi:
		return false
	}
	return true
}

// restartInVainLocked reports whether Pinky's last restart of the device
// service for the phone did not bring it back: lostBackWait after it,
// which the restart had to work in, the service has not listed the phone
// since. Pinky then restarts the service no more by itself for the phone
// until the service lists it again (updateDevice). The caller holds g.mu.
func restartInVainLocked(d *device) bool {
	r := d.serviceRestarted
	return !r.IsZero() && unlistedSince(d, r) && time.Since(r) >= lostBackWait
}

// restartWorkingLocked reports whether Pinky's last restart of the device
// service for the phone may still bring it back: the service has not
// listed the phone since, and lostBackWait has not passed, after which
// restartInVainLocked gives up on it. The caller holds g.mu.
func restartWorkingLocked(d *device) bool {
	r := d.serviceRestarted
	return !r.IsZero() && unlistedSince(d, r) && time.Since(r) < lostBackWait
}

// unlistedSince reports whether the device service has not listed the
// phone since the restart that began at r. A listing with r's own time
// counts: r is taken before the restart runs, and Windows' clock moves in
// steps of up to about 16 ms, within which a quick restart and the listing
// after it can both fall. The caller holds g.mu.
func unlistedSince(d *device, r time.Time) bool {
	return d.serviceListedAt.Before(r)
}

// QuietRestart reports whether this computer can restart its device
// service without a password (supported: a Mac), and whether the person
// allowed it, for Settings › Phones. It is off until they turn it on.
func (g *Gateway) QuietRestart() (supported, allowed bool) {
	for _, p := range g.opt.Providers {
		if q, ok := p.(driver.QuietDeviceServiceRestarter); ok {
			s, a := q.QuietRestart()
			supported, allowed = supported || s, allowed || (s && a)
		}
	}
	return supported, allowed
}

// SetQuietRestart allows (on) or stops allowing restarts of the device
// service without a password, as the person chose in Settings › Phones.
// The system asks an administrator once, showing reason. It returns
// driver.ErrCanceled when the person declines.
func (g *Gateway) SetQuietRestart(ctx context.Context, on bool, reason string) error {
	done := false
	for _, p := range g.opt.Providers {
		q, ok := p.(driver.QuietDeviceServiceRestarter)
		if !ok {
			continue
		}
		if s, _ := q.QuietRestart(); !s {
			continue
		}
		if err := q.AllowQuietRestart(ctx, on, reason); err != nil {
			g.log.Warn("device service restarts without a password", "allowed", on, "err", err)
			return err
		}
		done = true
	}
	if !done {
		return fmt.Errorf("restarting the device service without a password: %w", driver.ErrUnsupported)
	}
	g.log.Info("device service restarts without a password", "allowed", on)
	if on {
		g.discoverSoon() // a phone lost now comes back
	}
	return nil
}

// restartLost restarts a platform's device service without a password
// when it lost a phone an agent uses (only, when set: that phone), the
// person allowed it, no phone of the platform is in the middle of an
// action, the service did not restart through Pinky within
// quietRestartEvery, and an earlier restart for the phone did not fail to
// bring it back (restartInVainLocked). It reports whether it restarted the
// service. With only, it also reports whether a restart it did not run,
// discovery's or another call's, may still bring the phone back
// (restartWorkingLocked), once one that runs returned.
func (g *Gateway) restartLost(ctx context.Context, only *device) bool {
	restarted := false
	for _, p := range g.opt.Providers {
		q, ok := p.(driver.QuietDeviceServiceRestarter)
		if !ok {
			continue
		}
		g.mu.Lock()
		var lost []*device
		busy := false
		for _, d := range g.devices {
			if d.provider != p {
				continue
			}
			if lostLocked(d) && d.lease != nil && !d.lease.ended {
				if !restartInVainLocked(d) {
					lost = append(lost, d)
				} else if d.inVainLogged != d.serviceRestarted {
					d.inVainLogged = d.serviceRestarted
					g.log.Warn("restarting the device service did not bring the phone back; not restarting it again for the phone until the service lists it",
						"device", d.id, "restarted", d.serviceRestarted)
				}
			}
			busy = busy || d.inflight != nil
		}
		g.mu.Unlock()
		if only != nil && !slices.Contains(lost, only) || len(lost) == 0 {
			continue
		}
		supported, allowed := q.QuietRestart()
		allowed = allowed && supported
		now := time.Now()
		g.mu.Lock()
		for _, d := range lost {
			d.quietRestart = allowed
		}
		last := g.serviceRestarts[p.Platform()]
		soon := !last.IsZero() && now.Sub(last) < quietRestartEvery
		run := allowed && !busy && !soon
		running := g.restarting[p.Platform()]
		if run {
			// Taken before it runs, so a call and discovery at the same
			// time restart it once.
			g.noteRestartLocked(p.Platform(), now)
			running = make(chan struct{})
			if g.restarting == nil {
				g.restarting = map[driver.Platform]chan struct{}{}
			}
			g.restarting[p.Platform()] = running
		}
		g.mu.Unlock()
		if !run {
			if allowed && busy {
				g.log.Debug("device service lost a phone; waiting for the action in progress before restarting it", "platform", p.Platform())
			}
			if only != nil && g.restartWorking(ctx, running, only) {
				restarted = true
			}
			continue
		}
		ids := make([]string, len(lost))
		for i, d := range lost {
			ids[i] = d.id
		}
		sort.Strings(ids)
		g.log.Info("restarting the device service without a password: it lost a phone an agent uses", "platform", p.Platform(), "devices", strings.Join(ids, ","))
		err := q.RestartDeviceServiceQuietly(ctx)
		g.mu.Lock()
		if g.restarting[p.Platform()] == running {
			delete(g.restarting, p.Platform())
		}
		if err == nil {
			for _, d := range g.devices {
				if d.provider != p {
					continue
				}
				was := slices.Contains(lost, d)
				if was {
					d.serviceRestarted = now
				}
				if l := d.lease; l != nil && !l.ended {
					l.bgNote = joinNote(l.bgNote, restartedNote(d.name(), was))
				}
				g.wakeLocked(d)
			}
		}
		g.mu.Unlock()
		close(running)
		if err != nil {
			g.log.Warn("restart the device service without a password", "platform", p.Platform(), "err", err)
			continue
		}
		restarted = true
		g.discoverSoon()
	}
	return restarted
}

// restartWorking waits for a restart of the device service that runs
// (running, when not nil) to return, and reports whether Pinky's last
// restart for the phone may still bring it back (restartWorkingLocked).
func (g *Gateway) restartWorking(ctx context.Context, running <-chan struct{}, d *device) bool {
	if running != nil {
		select {
		case <-running:
		case <-ctx.Done():
			return false
		}
	}
	g.mu.Lock()
	defer g.mu.Unlock()
	return restartWorkingLocked(d)
}

// noteRestartLocked records a restart of the platform's device service
// through Pinky. The caller holds g.mu.
func (g *Gateway) noteRestartLocked(p driver.Platform, at time.Time) {
	if g.serviceRestarts == nil {
		g.serviceRestarts = map[driver.Platform]time.Time{}
	}
	g.serviceRestarts[p] = at
}

// restartedNote tells an agent that Pinky restarted the device service:
// for its phone, which the service had lost (lost), or for another one.
func restartedNote(name string, lost bool) string {
	if lost {
		return fmt.Sprintf("This computer's device service (usbmuxd) had lost %s on Wi-Fi, so Pinky restarted it without a password, as the person allowed in Settings › Phones. "+
			"Every iPhone and iPad on this computer disconnected for a second or two.", name)
	}
	return fmt.Sprintf("Pinky restarted this computer's device service (usbmuxd), which had lost another phone on Wi-Fi, so %s disconnected for a second or two: "+
		"if your last action seemed to fail, observe before you repeat it.", name)
}

// recoverLost restarts the device service for the lease's phone when the
// service lost it (restartLost), or finds a restart that may still bring
// it back, and then waits for the phone to come back, until lostBackWait
// after the restart, or until until when that is earlier (zero: no such
// end), so the agent's call goes on with it. The restart itself runs with
// ctx, whatever until says: one cut short would still count for
// quietRestartEvery.
func (g *Gateway) recoverLost(ctx context.Context, l *lease, until time.Time) {
	g.mu.Lock()
	d := l.dev
	lost := lostLocked(d) && !l.ended
	g.mu.Unlock()
	if !lost {
		return
	}
	if !g.restartLost(ctx, d) {
		// Not allowed, not now, or no restart may bring the phone back
		// now (one failed, or the phone came back since and was lost
		// again): deviceServiceHelpLocked tells the agent what to do.
		return
	}
	g.mu.Lock()
	defer g.mu.Unlock()
	// Until the restart counts as one that did not bring the phone back
	// (restartInVainLocked).
	deadline := d.serviceRestarted.Add(lostBackWait)
	if !until.IsZero() && until.Before(deadline) {
		deadline = until
	}
	for !d.online && !l.ended && !(waitingLocked(d) && !lostLocked(d)) {
		left := time.Until(deadline)
		if left <= 0 {
			return
		}
		ch := d.wake
		g.mu.Unlock()
		t := time.NewTimer(left)
		select {
		case <-ch:
		case <-t.C:
		case <-ctx.Done():
		case <-l.ctx.Done():
		}
		t.Stop()
		g.mu.Lock()
		if ctx.Err() != nil || l.ctx.Err() != nil {
			return
		}
	}
}

// deviceServiceHelpLocked is what an agent can do about a phone the device
// service lost: wait a little when Pinky restarts the service by itself,
// else only a person can help: at the computer, or with a cable or the
// phone's network once Pinky's restart did not bring it back. The caller
// holds g.mu.
func deviceServiceHelpLocked(d *device) string {
	if restartInVainLocked(d) {
		return "Pinky restarted the device service without a password, as the person allowed in Settings › Phones, but that did not bring the phone back, " +
			"and Pinky will not restart it again by itself for this phone. Only a person can help now: by plugging the phone in with a cable, " +
			"or by checking its network (the same Wi-Fi as this computer, no VPN in the way). " +
			"If nobody is at the computer, as in a scheduled or unattended run, do not wait for it: release it with phone_release and use another phone, " +
			"or end the task. Otherwise ask them with phone_handoff; it ends by itself once the phone is back."
	}
	if r := d.serviceRestarted; !r.IsZero() && time.Since(r) < quietRestartEvery {
		return fmt.Sprintf("Pinky restarted the device service without a password %s ago, as the person allowed in Settings › Phones, but the phone is not back yet. "+
			"It may take a minute: call phone_observe again in a little while. If it stays lost, release it with phone_release and use another phone, "+
			"or end the task saying the phone needs the device service restarted.", approval.Human(time.Since(r)))
	}
	if d.quietRestart {
		return fmt.Sprintf("The person allowed Pinky to restart the device service without a password (Settings › Phones), and Pinky does so by itself "+
			"once no iPhone or iPad on this computer is in the middle of an action, at most once every %s: call phone_observe again in a minute. "+
			"If it stays lost, release it with phone_release and use another phone, or end the task.", approval.Human(quietRestartEvery))
	}
	return deviceServiceHelp
}
