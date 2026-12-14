package ios

import (
	"context"
	"fmt"
	"slices"
	"strings"
	"sync"
	"time"
)

// appLookups follows what one screen read asked the phone for to name the
// app on screen, tell web content from it and find AssistiveTouch's process
// (firstAssistiveTouchList): each read of the process list, each wait for
// the app list, and how old the app list was when it served as it was
// (catalogNow). A slow read's trace and log line then say whether it
// waited for them (GitHub issue #276). Durations only: no app, bundle id
// or path.
type appLookups struct {
	mu     sync.Mutex
	procs  []time.Duration // each read of the process list
	failed []bool          // which of them failed
	late   []int           // which of them did not come in time: 1 an older list served, 2 none did
	waits  []time.Duration // each wait for the app list
	old    time.Duration   // the age of the app list that served as it was; 0: none did
}

type lookupsKey struct{}

// withLookups gives ctx an appLookups for one read.
func withLookups(ctx context.Context) (context.Context, *appLookups) {
	l := &appLookups{}
	return context.WithValue(ctx, lookupsKey{}, l), l
}

// lookupsOf returns the appLookups of the read ctx is for, or nil, which
// counts nothing.
func lookupsOf(ctx context.Context) *appLookups {
	l, _ := ctx.Value(lookupsKey{}).(*appLookups)
	return l
}

// listed counts a read of the process list.
func (l *appLookups) listed(took time.Duration, err error) {
	if l == nil {
		return
	}
	l.mu.Lock()
	l.procs = append(l.procs, took)
	l.failed = append(l.failed, err != nil)
	l.late = append(l.late, 0)
	l.mu.Unlock()
}

// listLate marks the last list counted as one that did not come in time,
// served says whether an older list served instead (listProcesses).
func (l *appLookups) listLate(served bool) {
	if l == nil {
		return
	}
	l.mu.Lock()
	defer l.mu.Unlock()
	if n := len(l.late); n > 0 {
		l.late[n-1] = 2
		if served {
			l.late[n-1] = 1
		}
	}
}

// waitedLate reports whether the read already waited for a list in vain:
// its other lookups then take what has come, without waiting again.
func (l *appLookups) waitedLate() bool {
	if l == nil {
		return false
	}
	l.mu.Lock()
	defer l.mu.Unlock()
	return slices.ContainsFunc(l.late, func(v int) bool { return v != 0 })
}

// waited counts a wait for the app list.
func (l *appLookups) waited(took time.Duration) {
	if l == nil {
		return
	}
	l.mu.Lock()
	l.waits = append(l.waits, took)
	l.mu.Unlock()
}

// servedOld counts an app list of age that served as it was.
func (l *appLookups) servedOld(age time.Duration) {
	if l == nil {
		return
	}
	l.mu.Lock()
	l.old = max(l.old, age)
	l.mu.Unlock()
}

// totals returns how long the read waited for the process list and for the
// app list.
func (l *appLookups) totals() (procs, apps time.Duration) {
	if l == nil {
		return 0, 0
	}
	l.mu.Lock()
	defer l.mu.Unlock()
	for _, d := range l.procs {
		procs += d
	}
	for _, d := range l.waits {
		apps += d
	}
	return procs, apps
}

// String is the trace's note, "" when the read asked the phone for nothing:
// "lists from the phone: process list 412ms, app list 1.31s", or "lists
// from the phone: app list 31s old (read again in the background)".
func (l *appLookups) String() string {
	if l == nil {
		return ""
	}
	l.mu.Lock()
	defer l.mu.Unlock()
	var parts []string
	for i, d := range l.procs {
		s := fmt.Sprintf("process list %v", d.Round(time.Millisecond))
		switch {
		case l.late[i] == 1:
			s += " (not in time: an older list served)"
		case l.late[i] == 2:
			s += " (not in time)"
		case l.failed[i]:
			s += " (failed)"
		}
		parts = append(parts, s)
	}
	for _, d := range l.waits {
		parts = append(parts, fmt.Sprintf("app list %v", d.Round(time.Millisecond)))
	}
	if l.old > 0 {
		parts = append(parts, fmt.Sprintf("app list %v old (read again in the background)", l.old.Round(time.Second)))
	}
	if len(parts) == 0 {
		return ""
	}
	return "lists from the phone: " + strings.Join(parts, ", ")
}
