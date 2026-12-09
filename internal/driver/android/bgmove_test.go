package android

import (
	"context"
	"fmt"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/DIYgod/pinky/internal/driver"
	"github.com/DIYgod/pinky/internal/driver/android/adb"
)

// stackPhone answers the fake adb server's shell commands about root
// tasks as Android does: `cmd activity stack list` lists each display's
// root tasks from the top one down, and `cmd activity display move-stack`
// puts a root task on top of the display it names.
type stackPhone struct {
	mu       sync.Mutex
	displays []int         // in the order the list shows them
	tasks    map[int][]int // root task ids by display, the top one first
	stuck    map[int]bool  // moves Android refuses without a word (Task.reparent only logs them)
	closing  map[int]bool  // root tasks that close as they are moved
	failList bool          // the list fails, as on a phone that stopped answering
	moves    []int         // the root tasks asked to move, in order
	others   []string      // the other shell commands, which fail
}

func (p *stackPhone) run(_, service string) (string, bool) {
	p.mu.Lock()
	defer p.mu.Unlock()
	if service == "shell:cmd activity stack list" {
		if p.failList {
			return "", false
		}
		var b strings.Builder
		for _, disp := range p.displays {
			for _, id := range p.tasks[disp] {
				fmt.Fprintf(&b, "RootTask id=%d bounds=[0,0][1080,2400] displayId=%d userId=0\n configuration={1.0}\n  taskId=%d: app.example/.Main bounds=[0,0][1080,2400] userId=0 visible=true\n", id, disp, id)
			}
		}
		return b.String(), true
	}
	args, ok := strings.CutPrefix(service, "shell:cmd activity display move-stack ")
	if !ok {
		p.others = append(p.others, service)
		return "", false
	}
	var id, to int
	if _, err := fmt.Sscanf(args, "%d %d", &id, &to); err != nil {
		return "", false
	}
	p.moves = append(p.moves, id)
	from := -1
	for disp, ids := range p.tasks {
		if slices.Contains(ids, id) {
			from = disp
		}
	}
	switch {
	case from < 0:
		return fmt.Sprintf("Exception occurred while executing 'display':\njava.lang.IllegalArgumentException: moveRootTaskToDisplay: Unknown rootTaskId=%d\n", id), true
	case p.stuck[id]:
		return "", true
	}
	p.tasks[from] = slices.DeleteFunc(p.tasks[from], func(t int) bool { return t == id })
	if !p.closing[id] {
		p.tasks[to] = append([]int{id}, p.tasks[to]...)
	}
	return "", true
}

// stackDisplay returns background display 7 of a phone with p's root
// tasks.
func stackDisplay(t *testing.T, p *stackPhone) *Background {
	t.Helper()
	f := startFakeADB(t)
	f.set(func(f *fakeADB) {
		f.props = map[string]string{"phone": pixelProps}
		f.run = p.run
	})
	cfg := Config{Client: &adb.Client{Addr: f.ln.Addr().String()}, Logf: t.Logf}
	cfg.defaults()
	d := newDevice(cfg, driver.Info{ID: "phone", Connection: "usb"}, deviceProps{SDK: 37})
	return &Background{d: d, display: 7, closed: make(chan struct{})}
}

// TestMoveAppsToMain: for a handoff (GitHub issue #289), the apps on a
// background display move to the main display from the bottom one up, so
// that they keep their order there and the one the agent used ends up in
// front. Only the app in front staying behind is an error; another left
// behind closes with the display.
func TestMoveAppsToMain(t *testing.T) {
	cases := []struct {
		name           string
		stuck, closing []int
		moved          int
		wantErr        bool
		main, display  []int // afterwards, the top one first
	}{
		{name: "all move", moved: 3, main: []int{30, 20, 10, 1}},
		{name: "one behind stays", stuck: []int{20}, moved: 2, main: []int{30, 10, 1}, display: []int{20}},
		{name: "the one in front stays", stuck: []int{30}, moved: 2, wantErr: true, main: []int{20, 10, 1}, display: []int{30}},
		{name: "the one in front closes", closing: []int{30}, moved: 2, main: []int{20, 10, 1}},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			p := &stackPhone{
				displays: []int{0, 7, 8},
				// Display 0 has the launcher; 8 is another display, which
				// stays as it is.
				tasks:   map[int][]int{0: {1}, 7: {30, 20, 10}, 8: {40}},
				stuck:   map[int]bool{},
				closing: map[int]bool{},
			}
			for _, id := range c.stuck {
				p.stuck[id] = true
			}
			for _, id := range c.closing {
				p.closing[id] = true
			}
			b := stackDisplay(t, p)
			moved, err := b.MoveAppsToMain(context.Background())
			if (err != nil) != c.wantErr || moved != c.moved {
				t.Fatalf("MoveAppsToMain = %d, %v; want %d, error %v", moved, err, c.moved, c.wantErr)
			}
			p.mu.Lock()
			defer p.mu.Unlock()
			if want := []int{10, 20, 30}; !slices.Equal(p.moves, want) {
				t.Errorf("moved %v, want %v (from the bottom one up)", p.moves, want)
			}
			if !slices.Equal(p.tasks[0], c.main) || !slices.Equal(p.tasks[7], c.display) {
				t.Errorf("main display %v, background display %v; want %v and %v", p.tasks[0], p.tasks[7], c.main, c.display)
			}
			if !slices.Equal(p.tasks[8], []int{40}) {
				t.Errorf("the other display has %v", p.tasks[8])
			}
		})
	}
}

// TestMoveAppsToMainNothingOpen: a display with no app moves nothing.
func TestMoveAppsToMainNothingOpen(t *testing.T) {
	p := &stackPhone{displays: []int{0, 7}, tasks: map[int][]int{0: {1}}}
	b := stackDisplay(t, p)
	moved, err := b.MoveAppsToMain(context.Background())
	if moved != 0 || err != nil {
		t.Fatalf("MoveAppsToMain = %d, %v", moved, err)
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	if len(p.moves) != 0 {
		t.Errorf("moved %v", p.moves)
	}
}

// TestMoveAppsToMainEndsNudges: a read that finds the display empty after
// the move does not start the app there again (nudge), which would take
// its task back from the main display just before the display closes.
func TestMoveAppsToMainEndsNudges(t *testing.T) {
	setUp := func(t *testing.T) (*stackPhone, *Background) {
		p := &stackPhone{displays: []int{0, 7}, tasks: map[int][]int{0: {1}, 7: {30}}}
		b := stackDisplay(t, p)
		// The app (a clone, which starts with a shell command) started 5 s
		// ago and a read has nudged it with a key: the next read that
		// finds no app starts it again.
		b.started.Store(true)
		b.launch = launchTarget{pkg: "app.example", clone: &clone{pkg: "app.example", user: 10, component: "app.example/.Main"}}
		b.launchedAt, b.nudges = time.Now().Add(-5*time.Second), 1
		return p, b
	}
	starts := func(p *stackPhone) int {
		p.mu.Lock()
		defer p.mu.Unlock()
		n := 0
		for _, s := range p.others {
			if strings.HasPrefix(s, "shell:am start ") {
				n++
			}
		}
		return n
	}
	t.Run("without a move", func(t *testing.T) {
		p, b := setUp(t)
		b.nudge(context.Background(), nil)
		if n := starts(p); n != 1 {
			t.Fatalf("the nudge started the app %d times, want 1", n)
		}
	})
	t.Run("after the move", func(t *testing.T) {
		p, b := setUp(t)
		if moved, err := b.MoveAppsToMain(context.Background()); moved != 1 || err != nil {
			t.Fatalf("MoveAppsToMain = %d, %v", moved, err)
		}
		b.nudge(context.Background(), nil)
		if n := starts(p); n != 0 {
			t.Errorf("a nudge after the move started the app %d times", n)
		}
	})
}

// TestMoveAppsToMainUnlisted: when the tasks cannot be listed, nothing
// moves and the error says so.
func TestMoveAppsToMainUnlisted(t *testing.T) {
	p := &stackPhone{displays: []int{0, 7}, tasks: map[int][]int{0: {1}, 7: {30}}, failList: true}
	b := stackDisplay(t, p)
	moved, err := b.MoveAppsToMain(context.Background())
	if moved != 0 || err == nil {
		t.Fatalf("MoveAppsToMain = %d, %v", moved, err)
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	if len(p.moves) != 0 {
		t.Errorf("moved %v", p.moves)
	}
}
