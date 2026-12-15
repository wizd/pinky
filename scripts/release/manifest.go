package main

import (
	"archive/zip"
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"time"
)

// Manifest is latest.json, which every release carries: the newest is at
// https://github.com/<releases repo>/releases/latest/download/latest.json,
// where the app's updater reads it.
type Manifest struct {
	Version string `json:"version"` // 2026.1107.1
	Tag     string `json:"tag"`     // v2026.1107.1
	Date    string `json:"date"`    // RFC 3339, when the release was assembled
	Notes   string `json:"notes"`   // Markdown: the version's section of CHANGELOG.md
	// LocalizedNotes are Notes in other languages, by the language tags of
	// the app's catalogs (zh-Hans): the version's section of each
	// translation of the changelog that has one. Versions of the app before
	// it read only Notes.
	LocalizedNotes map[string]string `json:"localized_notes,omitempty"`
	// Changelog is the release's changelog.json asset: entries of CHANGELOG.md
	// (and its translations) up to this release, newest first, so an older app
	// can show every release's notes since its own version before updating.
	// Versions of the app before it ignore the field and show Notes.
	Changelog *Asset           `json:"changelog,omitempty"`
	Assets    map[string]Asset `json:"assets"` // by platform, as darwin-arm64
}

// Asset is the archive of one platform that the updater installs.
type Asset struct {
	URL    string `json:"url"`
	SHA256 string `json:"sha256"`
	Size   int64  `json:"size"`
	// VersionCode is the Android APK's versionCode: the APK changes only
	// when the app does, so Pinky on the phone offers an update only for a
	// higher one (UpdateCheck). The apps' assets have none.
	VersionCode int `json:"version_code,omitempty"`
}

// The Android app, one APK for every phone (scripts/androidcore.sh), by a
// name without the version so that releases/latest/download/ always has
// it. Pinky on the phone reads it as androidPlatform (UpdateCheck.ASSET);
// desktop Pinky reads only its own platform.
const (
	androidPlatform = "android-arm64"
	androidAPK      = "pinky-android.apk"
)

// apkVersionCode reads the versionCode the APK's build wrote into
// assets/pinky-companion.json.
func apkVersionCode(path string) (int, error) {
	z, err := zip.OpenReader(path)
	if err != nil {
		return 0, fmt.Errorf("%s: %w", filepath.Base(path), err)
	}
	defer z.Close()
	f, err := z.Open("assets/pinky-companion.json")
	if err != nil {
		return 0, fmt.Errorf("%s: %w", filepath.Base(path), err)
	}
	defer f.Close()
	var info struct {
		VersionCode int `json:"version_code"`
	}
	if err := json.NewDecoder(f).Decode(&info); err != nil {
		return 0, fmt.Errorf("%s: assets/pinky-companion.json: %w", filepath.Base(path), err)
	}
	if info.VersionCode <= 0 {
		return 0, fmt.Errorf("%s: assets/pinky-companion.json has no version_code", filepath.Base(path))
	}
	return info.VersionCode, nil
}

// archives names the file of each platform that the updater installs, by
// version: a zip of the signed, notarized and stapled Pinky.app on macOS
// (made with ditto), the installer on Windows, which the updater opens and
// which installs over the installed version, and the archive `mygo build`
// makes on Linux, which its install.sh installs.
var archives = []struct{ platform, name string }{
	{"darwin-arm64", "pinky-%s-darwin-arm64.zip"},
	{"darwin-amd64", "pinky-%s-darwin-amd64.zip"},
	{"windows-amd64", "pinky-setup-%s-amd64.exe"},
	{"linux-amd64", "pinky-%s-linux-amd64.tar.gz"},
}

// archiveName returns the file name of a platform's archive.
func archiveName(platform, version string) string {
	for _, a := range archives {
		if a.platform == platform {
			return fmt.Sprintf(a.name, version)
		}
	}
	panic("no archive for " + platform)
}

// downloadURL returns where GitHub serves a release's file.
func downloadURL(repo, tag, name string) string {
	return "https://github.com/" + repo + "/releases/download/" + url.PathEscape(tag) + "/" + url.PathEscape(name)
}

// fileSum returns the SHA-256 and size of a file.
func fileSum(path string) (string, int64, error) {
	f, err := os.Open(path)
	if err != nil {
		return "", 0, err
	}
	defer f.Close()
	h := sha256.New()
	n, err := io.Copy(h, f)
	if err != nil {
		return "", 0, err
	}
	return hex.EncodeToString(h.Sum(nil)), n, nil
}

// BuildManifest returns the manifest of the release of version in dir,
// which holds every platform's archive and the Android APK (androidAPK).
// A partial manifest (a dry run's)
// leaves out the platforms whose archives are missing, and names them.
func BuildManifest(dir, version, repo, notes string, now time.Time, partial bool) (m *Manifest, missing []string, err error) {
	v, err := ParseVersion(version)
	if err != nil {
		return nil, nil, err
	}
	m = &Manifest{
		Version: v.String(),
		Tag:     v.Tag(),
		Date:    now.UTC().Format(time.RFC3339),
		Notes:   notes,
		Assets:  map[string]Asset{},
	}
	for _, a := range archives {
		name := fmt.Sprintf(a.name, m.Version)
		sum, size, err := fileSum(filepath.Join(dir, name))
		if os.IsNotExist(err) {
			missing = append(missing, name)
			continue
		}
		if err != nil {
			return nil, nil, err
		}
		m.Assets[a.platform] = Asset{URL: downloadURL(repo, m.Tag, name), SHA256: sum, Size: size}
	}
	apk := filepath.Join(dir, androidAPK)
	switch sum, size, err := fileSum(apk); {
	case os.IsNotExist(err):
		missing = append(missing, androidAPK)
	case err != nil:
		return nil, nil, err
	default:
		code, err := apkVersionCode(apk)
		if err != nil {
			return nil, nil, err
		}
		m.Assets[androidPlatform] = Asset{URL: downloadURL(repo, m.Tag, androidAPK), SHA256: sum, Size: size, VersionCode: code}
	}
	if len(missing) > 0 && !partial {
		return nil, missing, fmt.Errorf("%s lacks %s", dir, strings.Join(missing, ", "))
	}
	return m, missing, nil
}

// PageNotes returns the notes of a release's page on GitHub: the English
// ones, then the notes in each language the manifest has them in, after a
// rule and a heading in that language.
func PageNotes(m *Manifest) string {
	page := m.Notes
	for _, t := range translations {
		if notes := strings.TrimSpace(m.LocalizedNotes[t.lang]); notes != "" {
			page += "\n\n---\n\n### " + t.heading + "\n\n" + notes
		}
	}
	return page
}

// writeJSON writes v to path as indented JSON.
func writeJSON(path string, v any) error {
	data, err := json.MarshalIndent(v, "", "  ")
	if err != nil {
		return err
	}
	return os.WriteFile(path, append(data, '\n'), 0o644)
}

// writeManifest writes latest.json after checking it stays within maxManifestSize.
func writeManifest(path string, m *Manifest) error {
	data, err := json.MarshalIndent(m, "", "  ")
	if err != nil {
		return err
	}
	data = append(data, '\n')
	if len(data) > maxManifestSize {
		return fmt.Errorf("latest.json is %d bytes, exceeds %d", len(data), maxManifestSize)
	}
	return os.WriteFile(path, data, 0o644)
}

// readManifest reads a latest.json.
func readManifest(path string) (*Manifest, error) {
	data, err := os.ReadFile(path)
	if err != nil {
		return nil, err
	}
	var m Manifest
	if err := json.Unmarshal(data, &m); err != nil {
		return nil, fmt.Errorf("%s: %w", path, err)
	}
	if _, err := ParseVersion(m.Version); err != nil {
		return nil, fmt.Errorf("%s: %w", path, err)
	}
	return &m, nil
}

const (
	// changelogAssetName is the bounded multi-version changelog asset
	// published alongside latest.json.
	changelogAssetName = "changelog.json"
	// maxChangelogAssetSize caps changelog.json so the asset stays fast to
	// fetch even after hundreds of releases.
	maxChangelogAssetSize = 512 << 10
	// maxManifestSize matches the 1 MiB feed cap enforced by desktop and
	// Android clients so latest.json never grows past what older builds read.
	maxManifestSize = 1 << 20
	// checksumsName is the file of every published file's SHA-256.
	checksumsName = "SHA256SUMS"
)

// ChangelogEntry is one release's notes in changelog.json.
type ChangelogEntry struct {
	Version        string            `json:"version"`
	Date           string            `json:"date,omitempty"`
	Notes          string            `json:"notes"`
	LocalizedNotes map[string]string `json:"localized_notes,omitempty"`
}

// BuildChangelog builds changelog.json for version from CHANGELOG.md and its
// translations, newest first, keeping entries up to version within maxBytes
// (always keeping at least the newest entry). When version is not yet
// stamped in enText (such as a dry run with -unreleased), versionNotes and
// versionLocalized supply its entry at the top.
func BuildChangelog(version, enText string, localizedTexts map[string]string, versionNotes string, versionLocalized map[string]string, maxBytes int) ([]byte, error) {
	target, err := ParseVersion(version)
	if err != nil {
		return nil, err
	}
	byLang := make(map[string]map[string]string, len(localizedTexts))
	for lang, text := range localizedTexts {
		m := map[string]string{}
		for _, s := range sections(text) {
			if s.notes == "" {
				continue
			}
			if sv, err := ParseVersion(s.version); err == nil {
				m[sv.String()] = s.notes
			}
		}
		if len(m) > 0 {
			byLang[lang] = m
		}
	}

	var entries []ChangelogEntry
	hasTarget := false
	for _, s := range sections(enText) {
		if s.notes == "" {
			continue
		}
		sv, err := ParseVersion(s.version)
		if err != nil || Compare(sv, target) > 0 {
			continue
		}
		ver := sv.String()
		if ver == target.String() {
			hasTarget = true
		}
		var loc map[string]string
		for _, tr := range translations {
			if n := byLang[tr.lang][ver]; n != "" {
				if loc == nil {
					loc = map[string]string{}
				}
				loc[tr.lang] = n
			}
		}
		entries = append(entries, ChangelogEntry{
			Version:        ver,
			Date:           sv.Date(),
			Notes:          s.notes,
			LocalizedNotes: loc,
		})
	}
	if !hasTarget && strings.TrimSpace(versionNotes) != "" {
		var loc map[string]string
		for _, tr := range translations {
			if n := strings.TrimSpace(versionLocalized[tr.lang]); n != "" {
				if loc == nil {
					loc = map[string]string{}
				}
				loc[tr.lang] = n
			}
		}
		entries = append([]ChangelogEntry{{
			Version:        target.String(),
			Date:           target.Date(),
			Notes:          strings.TrimSpace(versionNotes),
			LocalizedNotes: loc,
		}}, entries...)
	}
	if len(entries) == 0 {
		return nil, fmt.Errorf("changelog has no entries up to %s", target)
	}

	const prefix = `{"entries":[`
	const suffix = "]}\n"
	var buf bytes.Buffer
	buf.WriteString(prefix)
	total := len(prefix) + len(suffix)
	for i, e := range entries {
		eb, err := json.Marshal(e)
		if err != nil {
			return nil, err
		}
		extra := len(eb)
		if i > 0 {
			extra++ // comma
		}
		if maxBytes > 0 && total+extra > maxBytes {
			if i == 0 {
				return nil, fmt.Errorf("changelog entry for %s is %d bytes, exceeds %d", e.Version, total+extra, maxBytes)
			}
			break
		}
		if i > 0 {
			buf.WriteByte(',')
		}
		buf.Write(eb)
		total += extra
	}
	buf.WriteString(suffix)
	return buf.Bytes(), nil
}

// WriteChecksums writes SHA256SUMS in dir, in the format of sha256sum, for
// the other files there.
func WriteChecksums(dir string) error {
	entries, err := os.ReadDir(dir)
	if err != nil {
		return err
	}
	var lines []string
	for _, e := range entries {
		if !e.Type().IsRegular() || e.Name() == checksumsName || strings.HasPrefix(e.Name(), ".") {
			continue
		}
		sum, _, err := fileSum(filepath.Join(dir, e.Name()))
		if err != nil {
			return err
		}
		lines = append(lines, sum+"  "+e.Name()+"\n") // ReadDir sorts by name
	}
	return os.WriteFile(filepath.Join(dir, checksumsName), []byte(strings.Join(lines, "")), 0o644)
}
