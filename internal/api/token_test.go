package api

import (
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"sync"
	"sync/atomic"
	"testing"
)

// TestEnsureTokenRace: the gateway and agents' `pinky mcp` create the
// token at the same time on a first run (a shim connects as soon as the
// socket listens, before the gateway has read or made the token). Each
// must get the same, complete token: a half-written file once gave the
// shim an empty one, which the gateway refused.
func TestEnsureTokenRace(t *testing.T) {
	for range 200 {
		path := filepath.Join(t.TempDir(), "config", "agent-token")
		const n = 8
		toks := make([]string, n)
		errs := make([]error, n)
		var wg sync.WaitGroup
		start := make(chan struct{})
		for i := range n {
			wg.Add(1)
			go func() {
				defer wg.Done()
				<-start
				toks[i], errs[i] = EnsureToken(path)
			}()
		}
		close(start)
		wg.Wait()
		for i := range n {
			if errs[i] != nil {
				t.Fatal(errs[i])
			}
			if len(toks[i]) != 64 || toks[i] != toks[0] {
				t.Fatalf("racing callers got different tokens: %q", toks)
			}
		}
		b, err := os.ReadFile(path)
		if err != nil || string(b) != toks[0]+"\n" {
			t.Fatalf("token file %q (%v), want %q", b, err, toks[0])
		}
	}
}

// TestEnsureTokenEmptyFile: an empty token file, as a crash between
// creating and writing it left behind, is an error rather than an empty
// token every agent is refused with.
func TestEnsureTokenEmptyFile(t *testing.T) {
	path := filepath.Join(t.TempDir(), "agent-token")
	if err := os.WriteFile(path, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	if tok, err := EnsureToken(path); err == nil || tok != "" {
		t.Fatalf("empty token file: %q, %v", tok, err)
	}
}

// TestNewToken: a new token (Settings › Agents › Remote agents) takes the
// old one's place in one step, readable only by the user, also where the
// old file was not, and leaves no temporary file behind. Readers meanwhile
// get the old token or the new one, whole.
func TestNewToken(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "config")
	path := filepath.Join(dir, "agent-token")
	old, err := EnsureToken(path)
	if err != nil {
		t.Fatal(err)
	}
	if runtime.GOOS != "windows" {
		if err := os.Chmod(path, 0o644); err != nil {
			t.Fatal(err)
		}
	}
	tok, err := NewToken(path)
	if err != nil {
		t.Fatal(err)
	}
	if len(tok) != 64 || tok == old {
		t.Fatalf("new token %q, old %q", tok, old)
	}
	if b, err := os.ReadFile(path); err != nil || string(b) != tok+"\n" {
		t.Fatalf("token file %q (%v), want %q", b, err, tok)
	}
	if got, err := EnsureToken(path); err != nil || got != tok {
		t.Fatalf("EnsureToken after NewToken: %q, %v; want %q", got, err, tok)
	}
	if runtime.GOOS != "windows" {
		st, err := os.Stat(path)
		if err != nil {
			t.Fatal(err)
		}
		if perm := st.Mode().Perm(); perm != 0o600 {
			t.Fatalf("token file mode %o, want 600", perm)
		}
	}
	entries, err := os.ReadDir(dir)
	if err != nil {
		t.Fatal(err)
	}
	if len(entries) != 1 || entries[0].Name() != "agent-token" {
		var names []string
		for _, e := range entries {
			names = append(names, e.Name())
		}
		t.Fatalf("left in the folder: %q", names)
	}

	// Without a token yet, it makes the first one.
	first, err := NewToken(filepath.Join(t.TempDir(), "cfg", "agent-token"))
	if err != nil || len(first) != 64 {
		t.Fatalf("first token %q, %v", first, err)
	}

	if runtime.GOOS == "windows" {
		return // a rename fails there while a reader has the file open
	}
	var stop atomic.Bool
	var wg sync.WaitGroup
	bad := make(chan string, 1)
	for range 4 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for !stop.Load() {
				if got, err := readToken(path); err != nil || len(got) != 64 {
					select {
					case bad <- fmt.Sprintf("%q (%v)", got, err):
					default:
					}
					return
				}
			}
		}()
	}
	for range 100 {
		if _, err := NewToken(path); err != nil {
			t.Error(err)
			break
		}
	}
	stop.Store(true)
	wg.Wait()
	select {
	case got := <-bad:
		t.Fatalf("a reader got %s while the token changed", got)
	default:
	}
}
