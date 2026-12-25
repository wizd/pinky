package main

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/DIYgod/pinky/internal/update"
)

const vcorpChangelog = "# Changelog\n\n## Unreleased\n\n- Soon\n\n## 2026.1225.4 (2026-12-25)\n\n- Four\n\n## 2026.1225.3 (2026-12-25)\n\n- Three\n"

func TestNextVCorp(t *testing.T) {
	for _, c := range []struct {
		tags []string
		want string
	}{
		{nil, "2026.1225.4-vcorp.1"},
		{[]string{"2026.1126.1-vcorp.1", "v2026.1226.1", "junk-vcorp.x"}, "2026.1225.4-vcorp.1"},
		{[]string{"2026.1225.4-vcorp.9", "2026.1225.4-vcorp.10"}, "2026.1225.4-vcorp.11"},
		{[]string{"2026.1226.1-vcorp.2"}, "2026.1226.1-vcorp.3"},
	} {
		got, err := NextVCorp(vcorpChangelog, c.tags)
		if err != nil || got.String() != c.want {
			t.Errorf("NextVCorp(%v) = %v, %v; want %s", c.tags, got, err, c.want)
		}
		for _, tag := range c.tags {
			if _, err := ParseVCorpVersion(tag); err == nil && !update.Newer(got.String(), tag) {
				t.Errorf("the app doesn't update from %s to %s", tag, got)
			}
		}
	}
	if _, err := NextVCorp("# Changelog\n", nil); err == nil {
		t.Error("a changelog without releases gave a version")
	}
}

func TestVCorpNotes(t *testing.T) {
	v := VCorpVersion{Base: Version{Year: 2026, MonthDay: 1225, N: 4}, R: 1}
	en, localized := VCorpNotes(v, true, []string{"feat(files): send photos", "docs: words", "fix: 修复连接"})
	if want := "- Now based on Pinky 2026.1225.4.\n- Send photos\n- 修复连接"; en != want {
		t.Errorf("notes %q, want %q", en, want)
	}
	if !strings.HasPrefix(localized["zh-Hans"], "- 已同步到 Pinky 2026.1225.4。\n") {
		t.Errorf("Chinese notes %q", localized["zh-Hans"])
	}
	if en, _ := VCorpNotes(v, false, []string{"chore: tidy", ""}); en != "- Small fixes and improvements." {
		t.Errorf("notes of a release without features or fixes: %q", en)
	}
}

// TestVCorpFeedTheAppReads: the app reads what vcorp-manifest writes, and
// What's new shows the release's notes and Pinky's since the version before.
func TestVCorpFeedTheAppReads(t *testing.T) {
	dir := t.TempDir()
	v, err := ParseVCorpVersion("2026.1225.4-vcorp.1")
	if err != nil {
		t.Fatal(err)
	}
	build := func() (*Manifest, []byte, error) {
		return BuildVCorpManifest(dir, v, "wizd/pinky", "- Ours", map[string]string{"zh-Hans": "- 我们的"}, vcorpChangelog, nil, time.Now())
	}
	if _, _, err := build(); err == nil {
		t.Error("a release without its packages got a manifest")
	}
	for _, platform := range vcorpPlatforms {
		if err := os.WriteFile(filepath.Join(dir, archiveName(platform, v.String())), []byte(platform), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	m, changelog, err := build()
	if err != nil {
		t.Fatal(err)
	}
	data, err := json.Marshal(m)
	if err != nil {
		t.Fatal(err)
	}
	feed, err := update.ParseFeed(data)
	if err != nil {
		t.Fatal(err)
	}
	a, ok := feed.Asset("windows-amd64")
	if want := "https://github.com/wizd/pinky/releases/download/2026.1225.4-vcorp.1/pinky-setup-2026.1225.4-vcorp.1-amd64.exe"; !ok || a.URL != want {
		t.Errorf("Windows asset %+v, want %s", a, want)
	}
	if feed.NotesIn("zh-Hans") != "- 我们的" {
		t.Errorf("Chinese notes %q", feed.NotesIn("zh-Hans"))
	}
	entries, err := update.ParseChangelogFeed(changelog)
	if err != nil {
		t.Fatal(err)
	}
	var versions []string
	for _, e := range update.Since(update.ChangelogEntriesIn(entries, "en"), "2026.1225.3-vcorp.2", v.String()) {
		versions = append(versions, e.Version)
	}
	if got := strings.Join(versions, " "); got != "2026.1225.4-vcorp.1 2026.1225.4" {
		t.Errorf("What's new since 2026.1225.3-vcorp.2 has %q", got)
	}
}
