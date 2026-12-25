package main

import (
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"
)

// The VCorp fork's releases (.github/workflows/vcorp-release.yml,
// docs/notes/vcorp-release.md). A version is the release of Pinky it is
// built on and a count of the VCorp releases on it, 2026.1225.4-vcorp.2; its
// tag is the version, without a "v".

// VCorpVersion is a VCorp release version.
type VCorpVersion struct {
	Base Version
	R    int
}

var vcorpVersionRe = regexp.MustCompile(`^([0-9.]+)-vcorp\.([1-9][0-9]{0,4})$`)

// ParseVCorpVersion parses a VCorp release version.
func ParseVCorpVersion(text string) (VCorpVersion, error) {
	m := vcorpVersionRe.FindStringSubmatch(text)
	if m == nil {
		return VCorpVersion{}, fmt.Errorf("%q is not a VCorp version (YEAR.MDD.N-vcorp.R, as 2026.1225.4-vcorp.1)", text)
	}
	base, err := ParseVersion(m[1])
	if err != nil {
		return VCorpVersion{}, err
	}
	r, _ := strconv.Atoi(m[2])
	return VCorpVersion{Base: base, R: r}, nil
}

func (v VCorpVersion) String() string { return fmt.Sprintf("%s-vcorp.%d", v.Base, v.R) }

// compareVCorp returns a number below, at or above 0 as a is older than, the
// same as or newer than b.
func compareVCorp(a, b VCorpVersion) int {
	if d := Compare(a.Base, b.Base); d != 0 {
		return d
	}
	return a.R - b.R
}

// newestVCorp returns the newest VCorp version among tags that is older than
// before, or than none when before is nil; false when there is none.
func newestVCorp(tags []string, before *VCorpVersion) (VCorpVersion, bool) {
	var newest VCorpVersion
	found := false
	for _, tag := range tags {
		v, err := ParseVCorpVersion(tag)
		if err != nil || before != nil && compareVCorp(v, *before) >= 0 {
			continue
		}
		if !found || compareVCorp(v, newest) > 0 {
			newest, found = v, true
		}
	}
	return newest, found
}

// NextVCorp returns the version of the next VCorp release: the newest release
// of Pinky that changelog names, and the next count on it. It is always newer
// than every tag, or installed copies would not update to it: when a tag is
// built on a later Pinky, the next one counts on from that.
func NextVCorp(changelog string, tags []string) (VCorpVersion, error) {
	var next VCorpVersion
	for _, s := range sections(changelog) {
		if v, err := ParseVersion(s.version); err == nil {
			next = VCorpVersion{Base: v, R: 1}
			break
		}
	}
	if next.R == 0 {
		return next, fmt.Errorf("%s names no release", changelogFile)
	}
	if newest, ok := newestVCorp(tags, nil); ok && Compare(newest.Base, next.Base) >= 0 {
		next = VCorpVersion{Base: newest.Base, R: newest.R + 1}
	}
	return next, nil
}

var vcorpSubjectRe = regexp.MustCompile(`^(?:feat|fix|perf)(?:\([^)]*\))?!?:\s*(.+)$`)

// maxVCorpBullets bounds the notes of a release with many commits.
const maxVCorpBullets = 30

// VCorpNotes makes a release's notes, in English and by language, from the
// subjects of the commits since the release before it: its features and
// fixes. rebased says that it is the first on its release of Pinky.
func VCorpNotes(v VCorpVersion, rebased bool, subjects []string) (string, map[string]string) {
	var en, zh []string
	if rebased {
		en = append(en, "- Now based on Pinky "+v.Base.String()+".")
		zh = append(zh, "- 已同步到 Pinky "+v.Base.String()+"。")
	}
	count := 0
	for _, subject := range subjects {
		m := vcorpSubjectRe.FindStringSubmatch(subject)
		if m == nil || count == maxVCorpBullets {
			continue
		}
		count++
		first, size := utf8.DecodeRuneInString(m[1])
		line := "- " + string(unicode.ToUpper(first)) + m[1][size:]
		en, zh = append(en, line), append(zh, line)
	}
	if len(en) == 0 {
		en, zh = []string{"- Small fixes and improvements."}, []string{"- 修复与改进。"}
	}
	return strings.Join(en, "\n"), map[string]string{"zh-Hans": strings.Join(zh, "\n")}
}

// vcorpPlatforms are the platforms a VCorp release has a build for.
var vcorpPlatforms = []string{"windows-amd64", "darwin-arm64", "darwin-amd64"}

// BuildVCorpManifest returns latest.json and changelog.json of the release of
// v in dir. The changelog has the release's own notes, then Pinky's.
func BuildVCorpManifest(dir string, v VCorpVersion, repo, notes string, localized map[string]string, changelog string, translated map[string]string, now time.Time) (*Manifest, []byte, error) {
	const ownNotes = 32 << 10
	data, err := BuildChangelog(v.Base.String(), changelog, translated, "", nil, maxChangelogAssetSize-ownNotes)
	if err != nil {
		return nil, nil, err
	}
	var feed struct {
		Entries []ChangelogEntry `json:"entries"`
	}
	if err := json.Unmarshal(data, &feed); err != nil {
		return nil, nil, err
	}
	own := ChangelogEntry{Version: v.String(), Date: now.In(shanghai).Format("2006-01-02"), Notes: notes, LocalizedNotes: localized}
	feed.Entries = append([]ChangelogEntry{own}, feed.Entries...)
	if data, err = json.Marshal(feed); err != nil {
		return nil, nil, err
	}
	m := &Manifest{
		Version:        v.String(),
		Tag:            v.String(),
		Date:           now.UTC().Format(time.RFC3339),
		Notes:          notes,
		LocalizedNotes: localized,
		Assets:         map[string]Asset{},
	}
	for _, platform := range vcorpPlatforms {
		name := archiveName(platform, m.Version)
		sum, size, err := fileSum(filepath.Join(dir, name))
		if err != nil {
			return nil, nil, err
		}
		m.Assets[platform] = Asset{URL: downloadURL(repo, m.Tag, name), SHA256: sum, Size: size}
	}
	return m, data, nil
}

// vcorpTags returns the tags of the checkout's VCorp releases.
func vcorpTags(root string) ([]string, error) {
	out, err := git(root, "tag", "--list", "*-vcorp.*")
	if err != nil {
		return nil, err
	}
	return strings.Fields(out), nil
}

func runVCorpNext(args []string) error {
	if len(args) > 0 {
		return errors.New("usage: release vcorp-next")
	}
	root, err := repoRoot()
	if err != nil {
		return err
	}
	text, err := os.ReadFile(filepath.Join(root, changelogFile))
	if err != nil {
		return err
	}
	tags, err := vcorpTags(root)
	if err != nil {
		return err
	}
	v, err := NextVCorp(string(text), tags)
	if err != nil {
		return err
	}
	fmt.Println(v)
	return nil
}

func runVCorpManifest(args []string) error {
	fs := flag.NewFlagSet("vcorp-manifest", flag.ContinueOnError)
	dir := fs.String("dir", "", "the release's files")
	version := fs.String("version", "", "the release's version")
	repo := fs.String("repo", "", "the repository the release is published in")
	if err := fs.Parse(args); err != nil {
		return err
	}
	if *dir == "" || *version == "" || *repo == "" || fs.NArg() > 0 {
		return errors.New("usage: release vcorp-manifest -dir <dir> -version <version> -repo owner/name")
	}
	v, err := ParseVCorpVersion(*version)
	if err != nil {
		return err
	}
	root, err := repoRoot()
	if err != nil {
		return err
	}
	changelog, err := os.ReadFile(filepath.Join(root, changelogFile))
	if err != nil {
		return err
	}
	translated := map[string]string{}
	for _, t := range translations {
		if text, err := os.ReadFile(filepath.Join(root, t.file)); err == nil {
			translated[t.lang] = string(text)
		}
	}
	tags, err := vcorpTags(root)
	if err != nil {
		return err
	}
	rebased := true
	var subjects []string
	if previous, ok := newestVCorp(tags, &v); ok {
		rebased = Compare(previous.Base, v.Base) != 0
		out, err := git(root, "log", "--first-parent", "--no-merges", "--format=%s", previous.String()+"..HEAD")
		if err != nil {
			return err
		}
		subjects = strings.Split(out, "\n")
	}
	notes, localized := VCorpNotes(v, rebased, subjects)
	m, data, err := BuildVCorpManifest(*dir, v, *repo, notes, localized, string(changelog), translated, time.Now())
	if err != nil {
		return err
	}
	path := filepath.Join(*dir, changelogAssetName)
	if err := os.WriteFile(path, data, 0o644); err != nil {
		return err
	}
	sum, size, err := fileSum(path)
	if err != nil {
		return err
	}
	m.Changelog = &Asset{URL: downloadURL(*repo, m.Tag, changelogAssetName), SHA256: sum, Size: size}
	return writeManifest(filepath.Join(*dir, "latest.json"), m)
}
