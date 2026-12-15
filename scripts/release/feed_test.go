package main

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/DIYgod/pinky/internal/update"
)

// TestFeedTheAppReads: the latest.json a release publishes is a feed that
// the app reads whole, in the repository it reads it from
// (docs/notes/updates.md, the feed).
func TestFeedTheAppReads(t *testing.T) {
	if defaultReleasesRepo != update.Repo {
		t.Errorf("releases are published in %s, the app looks in %s", defaultReleasesRepo, update.Repo)
	}
	dir := t.TempDir()
	writeArchives(t, dir, "2026.1107.1")
	m, _, err := BuildManifest(dir, "2026.1107.1", defaultReleasesRepo, "- One.", time.Date(2026, 11, 7, 8, 9, 10, 0, time.UTC), false)
	if err != nil {
		t.Fatal(err)
	}
	m.LocalizedNotes = map[string]string{}
	for _, tr := range translations {
		m.LocalizedNotes[tr.lang] = "- 一。"
	}
	path := filepath.Join(dir, "latest.json")
	if err := writeJSON(path, m); err != nil {
		t.Fatal(err)
	}
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	f, err := update.ParseFeed(data)
	if err != nil {
		t.Fatalf("the app does not read latest.json: %v\n%s", err, data)
	}
	if f.Version != "2026.1107.1" || f.Tag != "v2026.1107.1" || f.Notes != "- One." || !f.Date.Equal(time.Date(2026, 11, 7, 8, 9, 10, 0, time.UTC)) {
		t.Errorf("the app reads %+v", f)
	}
	// The app in each translation's language shows its notes, and in
	// English the English ones.
	for _, tr := range translations {
		if got := f.NotesIn(tr.lang); got != "- 一。" {
			t.Errorf("the app in %s reads the notes %q", tr.lang, got)
		}
	}
	if got := f.NotesIn("en"); got != "- One." {
		t.Errorf("the app in English reads the notes %q", got)
	}
	for _, platform := range []string{"darwin-arm64", "darwin-amd64", "windows-amd64", "linux-amd64"} {
		a, ok := f.Asset(platform)
		w := m.Assets[platform]
		if !ok || a.URL != w.URL || !strings.EqualFold(a.SHA256, w.SHA256) || a.Size != w.Size {
			t.Errorf("the app reads the %s asset as %+v (%v), the release wrote %+v", platform, a, ok, w)
		}
	}
	// The app runs the Windows asset as the installer, and unpacks the
	// macOS ones as zips of Pinky.app.
	if a, _ := f.Asset("windows-amd64"); !strings.HasSuffix(a.URL, "/pinky-setup-2026.1107.1-amd64.exe") {
		t.Errorf("the Windows asset is %s, not the installer", a.URL)
	}
	if a, _ := f.Asset("darwin-arm64"); !strings.HasSuffix(a.URL, ".zip") {
		t.Errorf("the macOS asset is %s, not a zip", a.URL)
	}
}

// TestFeedPinkyForAndroidReads: Pinky on the phone looks for its APK in the
// feed under the platform the release writes it as.
func TestFeedPinkyForAndroidReads(t *testing.T) {
	src, err := os.ReadFile(filepath.Join("..", "..", "android", "companion", "app", "src", "main", "kotlin", "app", "pinky", "companion", "UpdateCheck.kt"))
	if err != nil {
		t.Fatal(err)
	}
	if want := `ASSET = "` + androidPlatform + `"`; !strings.Contains(string(src), want) {
		t.Errorf("UpdateCheck.kt does not read the asset %s (no %s)", androidPlatform, want)
	}
}

// TestBuildChangelogAndAppReadsIt checks that changelog.json built from the
// repository's changelogs stays within maxChangelogAssetSize and is read by
// internal/update, with truncation and -unreleased dry runs handled cleanly.
func TestBuildChangelogAndAppReadsIt(t *testing.T) {
	en, err := os.ReadFile(filepath.Join("..", "..", changelogFile))
	if err != nil {
		t.Fatal(err)
	}
	trTexts := map[string]string{}
	for _, tr := range translations {
		b, err := os.ReadFile(filepath.Join("..", "..", tr.file))
		if err != nil {
			t.Fatal(err)
		}
		trTexts[tr.lang] = string(b)
	}
	secs := sections(string(en))
	var newest string
	for _, s := range secs {
		if _, err := ParseVersion(s.version); err == nil {
			newest = s.version
			break
		}
	}
	if newest == "" {
		t.Fatal("CHANGELOG.md has no released version")
	}
	data, err := BuildChangelog(newest, string(en), trTexts, "", nil, maxChangelogAssetSize)
	if err != nil {
		t.Fatal(err)
	}
	if len(data) > maxChangelogAssetSize {
		t.Fatalf("changelog.json is %d bytes, exceeds %d", len(data), maxChangelogAssetSize)
	}
	entries, err := update.ParseChangelogFeed(data)
	if err != nil {
		t.Fatalf("the app does not read changelog.json: %v", err)
	}
	if len(entries) < 2 || entries[0].Version != newest {
		t.Fatalf("entries[0] = %+v (len %d), want %s", entries[0], len(entries), newest)
	}
	if entries[0].LocalizedNotes["zh-Hans"] == "" {
		t.Errorf("newest entry %s lacks zh-Hans translation", newest)
	}

	// Versions newer than the target and Unreleased are skipped; a dry-run
	// target not yet stamped into CHANGELOG.md is prepended from versionNotes.
	sampleEn := "# Changelog\n\n## Unreleased\n\n- Draft.\n\n## 2026.1107.3 (2026-11-07)\n\n- Three.\n\n## 2026.1107.2 (2026-11-07)\n\n- Two.\n\n## 2026.1107.1 (2026-11-06)\n\n- One.\n"
	sampleZh := "# 更新日志\n\n## 2026.1107.2 (2026-11-07)\n\n- 二。\n"
	older, err := BuildChangelog("2026.1107.2", sampleEn, map[string]string{"zh-Hans": sampleZh}, "", nil, maxChangelogAssetSize)
	if err != nil {
		t.Fatal(err)
	}
	got, err := update.ParseChangelogFeed(older)
	if err != nil || len(got) != 2 || got[0].Version != "2026.1107.2" || got[1].Version != "2026.1107.1" {
		t.Fatalf("older target = %+v, %v", got, err)
	}
	if got[0].LocalizedNotes["zh-Hans"] != "- 二。" || len(got[1].LocalizedNotes) != 0 {
		t.Errorf("localized = %+v", got)
	}

	unrel, err := BuildChangelog("2026.1107.4", sampleEn, map[string]string{"zh-Hans": sampleZh}, "- Draft.", map[string]string{"zh-Hans": "- 草稿。"}, maxChangelogAssetSize)
	if err != nil {
		t.Fatal(err)
	}
	got, err = update.ParseChangelogFeed(unrel)
	if err != nil || len(got) != 4 || got[0].Version != "2026.1107.4" || got[0].Notes != "- Draft." || got[0].LocalizedNotes["zh-Hans"] != "- 草稿。" {
		t.Fatalf("unreleased target = %+v, %v", got, err)
	}

	// Size cap drops older entries so the file stays within maxBytes, and
	// rejects a single release entry that already exceeds the cap.
	capped, err := BuildChangelog("2026.1107.3", sampleEn, nil, "", nil, 120)
	if err != nil {
		t.Fatal(err)
	}
	if len(capped) > 120 {
		t.Fatalf("capped is %d bytes, exceeds 120", len(capped))
	}
	got, err = update.ParseChangelogFeed(capped)
	if err != nil || len(got) != 1 || got[0].Version != "2026.1107.3" {
		t.Fatalf("capped = %+v (%d bytes), %v", got, len(capped), err)
	}
	if _, err := BuildChangelog("2026.1107.3", sampleEn, nil, "", nil, 40); err == nil {
		t.Error("BuildChangelog with newest entry exceeding maxBytes: no error")
	}
}

// TestRunManifestWritesChangelog checks the end-to-end contract of
// runManifest: changelog.json is written, referenced by latest.json with
// matching checksum and size, listed in SHA256SUMS, and parsed by the app.
func TestRunManifestWritesChangelog(t *testing.T) {
	dir := t.TempDir()
	writeArchives(t, dir, "2026.1107.3")
	clDir := t.TempDir()
	enPath := filepath.Join(clDir, changelogFile)
	en := "# Changelog\n\n## 2026.1107.3 (2026-11-07)\n\n- Three.\n\n## 2026.1107.2 (2026-11-06)\n\n- Two.\n"
	zh := "# 更新日志\n\n## 2026.1107.3 (2026-11-07)\n\n- 三。\n\n## 2026.1107.2 (2026-11-06)\n\n- 二。\n"
	if err := os.WriteFile(enPath, []byte(en), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(clDir, translations[0].file), []byte(zh), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := runManifest([]string{"-dir", dir, "-version", "2026.1107.3", "-changelog", enPath}); err != nil {
		t.Fatal(err)
	}
	feedBytes, err := os.ReadFile(filepath.Join(dir, "latest.json"))
	if err != nil {
		t.Fatal(err)
	}
	f, err := update.ParseFeed(feedBytes)
	if err != nil {
		t.Fatalf("ParseFeed: %v", err)
	}
	if f.Changelog == nil {
		t.Fatalf("latest.json has no changelog asset: %s", feedBytes)
	}
	clBytes, err := os.ReadFile(filepath.Join(dir, changelogAssetName))
	if err != nil {
		t.Fatal(err)
	}
	sum, size, err := fileSum(filepath.Join(dir, changelogAssetName))
	if err != nil {
		t.Fatal(err)
	}
	if f.Changelog.SHA256 != sum || f.Changelog.Size != size || !strings.HasSuffix(f.Changelog.URL, "/v2026.1107.3/changelog.json") {
		t.Errorf("feed Changelog = %+v, file sha256=%s size=%d", f.Changelog, sum, size)
	}
	entries, err := update.ParseChangelogFeed(clBytes)
	if err != nil || len(entries) != 2 || entries[1].LocalizedNotes["zh-Hans"] != "- 二。" {
		t.Fatalf("entries = %+v, %v", entries, err)
	}
	sums, err := os.ReadFile(filepath.Join(dir, checksumsName))
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(sums), sum+"  "+changelogAssetName) {
		t.Errorf("SHA256SUMS lacks %s:\n%s", changelogAssetName, sums)
	}

	// latest.json stays within the 1 MiB cap enforced by older desktop and
	// Android clients, independently of changelog.json's 512 KiB cap.
	oversizeDir := t.TempDir()
	writeArchives(t, oversizeDir, "2026.1107.3")
	bigNotes := "- " + strings.Repeat("x", maxManifestSize)
	if err := runManifest([]string{"-dir", oversizeDir, "-version", "2026.1107.3", "-notes", bigNotes}); err == nil {
		t.Error("runManifest with latest.json over 1 MiB: no error")
	}
	if _, err := os.Stat(filepath.Join(oversizeDir, "latest.json")); !os.IsNotExist(err) {
		t.Errorf("oversized latest.json should not be written, stat err = %v", err)
	}
}
