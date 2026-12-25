package update

import (
	"context"
	"net/http"
	"net/http/httptest"
	"testing"
)

func TestVCorpVersions(t *testing.T) {
	order := []string{"2026.1126.1-vcorp.1", "2026.1225.4", "2026.1225.4-vcorp.1", "2026.1225.4-vcorp.2", "2026.1225.4-vcorp.10", "2026.1225.5-vcorp.1"}
	for i := 1; i < len(order); i++ {
		if !Newer(order[i], order[i-1]) || Newer(order[i-1], order[i]) {
			t.Errorf("%s is not newer than %s", order[i], order[i-1])
		}
	}
	for _, v := range []string{"2026.1225.4-vcorp.", "2026.1225.4-vcorp.1.2", "2026.1225-vcorp.1", "-vcorp.1", "2026.1225.4-vcorp-dev.7.9b6fe46", "2026.1225.4-beta.1"} {
		if IsRelease(v) {
			t.Errorf("%q counts as a release", v)
		}
	}
}

// mirrorOf serves g's release as a mirror does, or code instead of the
// package when it is not 0.
func mirrorOf(t *testing.T, g *gitHub, code int, pkg []byte) *httptest.Server {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/pinky/latest.json":
			w.Write(g.feed())
		case "/pinky/" + g.version + "/Pinky.zip":
			if code != 0 {
				http.Error(w, http.StatusText(code), code)
				return
			}
			w.Write(pkg)
		case "/pinky/" + g.version + "/changelog.json":
			w.Write(g.changelog)
		default:
			http.NotFound(w, r)
		}
	}))
	t.Cleanup(srv.Close)
	return srv
}

// TestMirrorWithoutGitHub: with a mirror, an update needs nothing of GitHub.
func TestMirrorWithoutGitHub(t *testing.T) {
	g := newGitHub(t, "2026.1107.2", []byte("a zip of Pinky.app"))
	g.changelog = []byte(`{"entries":[{"version":"2026.1107.2","notes":"- New"}]}`)
	u := g.updater(t)
	u.Mirror = mirrorOf(t, g, 0, g.pkg).URL + "/pinky/"
	r, err := u.Check(context.Background())
	if err != nil || r == nil {
		t.Fatalf("Check = %v, %v", r, err)
	}
	g.links.Close()
	g.api.Close()
	g.prepare(t, u, r)
	if entries, err := u.Changelog(context.Background(), *r); err != nil || len(entries) != 1 {
		t.Errorf("Changelog = %v, %v", entries, err)
	}
}

// TestMirrorFallsBackToGitHub: a mirror that lacks the release, or has other
// files under its names, leaves the update to GitHub.
func TestMirrorFallsBackToGitHub(t *testing.T) {
	g := newGitHub(t, "2026.1107.2", []byte("a zip of Pinky.app"))
	empty := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Error(w, "AccessDenied", http.StatusForbidden)
	}))
	t.Cleanup(empty.Close)
	for name, mirror := range map[string]string{
		"no release":  empty.URL,
		"no package":  mirrorOf(t, g, http.StatusForbidden, nil).URL + "/pinky",
		"another one": mirrorOf(t, g, 0, []byte("a zip of Pinky.ap?")).URL + "/pinky",
	} {
		t.Run(name, func(t *testing.T) {
			u := g.updater(t)
			u.Mirror = mirror
			r, err := u.Check(context.Background())
			if err != nil || r == nil {
				t.Fatalf("Check = %v, %v", r, err)
			}
			g.prepare(t, u, r)
		})
	}
}

// TestMirrorOnlyForTheDefaultFeed: a feed of one's own is asked alone.
func TestMirrorOnlyForTheDefaultFeed(t *testing.T) {
	old := Mirror
	t.Cleanup(func() { Mirror = old })
	Mirror = "https://mirror.example/pinky"
	t.Setenv(FeedEnv, "")
	if got := (&Updater{}).mirror(); got != Mirror {
		t.Errorf("the default feed's mirror is %q", got)
	}
	if got := (&Updater{Feed: "https://example.com/latest.json"}).mirror(); got != "" {
		t.Errorf("another feed has the mirror %q", got)
	}
	t.Setenv(FeedEnv, "http://127.0.0.1:9/latest.json")
	if got := (&Updater{}).mirror(); got != "" {
		t.Errorf("%s has the mirror %q", FeedEnv, got)
	}
}
