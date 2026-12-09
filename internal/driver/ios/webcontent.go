package ios

import (
	"context"
	"path"
	"slices"
	"strings"
	"time"
)

// isWebContent reports whether an executable is WebKit's web content
// process, which renders every page of Safari and of the apps that show
// one (com.apple.WebKit.WebContent, and its EnhancedSecurity variant).
func isWebContent(exe string) bool {
	return strings.HasPrefix(path.Base(exe), "com.apple.WebKit.WebContent")
}

// webTTL is how long a process's classification is taken as it is: a
// process id can be given to another process once the first one ends, so
// one older is read again, in the background while it serves (knowWeb).
const webTTL = 30 * time.Second

// webKeep is how long a classification is kept at all: one older, after a
// long pause between reads, is read again before it serves.
const webKeep = 10 * time.Minute

// webCache remembers, by process id, which processes are web content.
type webCache struct {
	m       map[int]webEntry
	reading chan struct{} // closes as the read in the background ends; nil: none runs
}

type webEntry struct {
	web bool
	at  time.Time
}

// stale returns the process ids that have no classification or one older
// than webKeep (unknown), and those whose classification is older than
// webTTL (old).
func (c *webCache) stale(pids []int, now time.Time) (unknown, old []int) {
	for _, pid := range pids {
		if slices.Contains(unknown, pid) || slices.Contains(old, pid) {
			continue
		}
		switch e, ok := c.m[pid]; {
		case !ok || now.Sub(e.at) >= webKeep:
			unknown = append(unknown, pid)
		case now.Sub(e.at) >= webTTL:
			old = append(old, pid)
		}
	}
	return unknown, old
}

// learn classifies the processes of a walk from a process list (a process
// that is not listed loses its classification) and drops the ones older
// than webKeep. It takes every process of the walk, not only the stale
// ones: reading the list can last past the time another one expires.
func (c *webCache) learn(pids []int, procs map[uint64]string, now time.Time) {
	if c.m == nil {
		c.m = map[int]webEntry{}
	}
	for pid, e := range c.m {
		if now.Sub(e.at) >= webKeep {
			delete(c.m, pid)
		}
	}
	for _, pid := range pids {
		if exe, ok := procs[uint64(pid)]; ok {
			c.m[pid] = webEntry{isWebContent(exe), now}
		} else {
			delete(c.m, pid)
		}
	}
}

// knowWeb has the processes of a walk classified before their
// classification serves. A process with none, or with one older than
// webKeep, has the process list read now. One older than webTTL serves as
// it is while the list is read again in the background, one read at a
// time, as the app list is (appCatalog.serve): every read with elements
// of another process on screen (a page, the keyboard) waited for the
// process list once webTTL had passed (GitHub issue #276). A
// classification changes only when its process id goes to another
// process, and the phone hands out process ids in turn (XNU counts up to
// 99999, then starts again from 100), so within webKeep an id goes to
// another process only after the phone started about a hundred thousand
// processes. When the list cannot be read, the classification kept so far
// stands. While another list is read on the kept connection (procConn),
// the one in the background is left to a later read, as for AssistiveTouch
// (relistAssistiveTouch): asked for now, it would take a connection of its
// own, a handshake through the tunnel while this read goes on.
func (d *Device) knowWeb(ctx context.Context, pids []int) {
	busy := d.processListBusy() // before svcMu: the two locks are never held at once
	d.svcMu.Lock()
	unknown, old := d.web.stale(pids, time.Now())
	background := len(unknown) == 0 && len(old) > 0 && d.web.reading == nil && !busy
	if background {
		d.web.reading = make(chan struct{})
	}
	d.svcMu.Unlock()
	if len(unknown) > 0 {
		d.learnWeb(ctx, pids)
		return
	}
	if background {
		go func() {
			d.learnWeb(context.Background(), pids) // not a lookup of the read (lookupsOf)
			d.svcMu.Lock()
			close(d.web.reading)
			d.web.reading = nil
			d.svcMu.Unlock()
		}()
	}
}

// learnWeb classifies the processes of a walk from the process list, read
// now.
func (d *Device) learnWeb(ctx context.Context, pids []int) {
	procs, err := d.processPaths(ctx)
	if err != nil {
		return
	}
	d.svcMu.Lock()
	d.web.learn(pids, procs, time.Now())
	d.svcMu.Unlock()
}

// markWebContent returns els with Web set on the elements of web content
// processes. A page's elements are listed beside the app's own, from a
// process of their own, which the process list tells apart from other
// processes with no host (widgets): see knowWeb.
func (d *Device) markWebContent(ctx context.Context, els []raxElement) []raxElement {
	appPID := els[0].Object.PID
	var pids []int
	for _, e := range els {
		if e.Object.PID != appPID {
			pids = append(pids, e.Object.PID)
		}
	}
	d.knowWeb(ctx, pids)
	out := slices.Clone(els) // els may be a pushed tree, which others read
	d.svcMu.Lock()
	defer d.svcMu.Unlock()
	for i := range out {
		out[i].Web = d.web.m[out[i].Object.PID].web
	}
	return out
}
