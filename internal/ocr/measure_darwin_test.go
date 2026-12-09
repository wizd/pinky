//go:build darwin && ocrmeasure

package ocr

// Measures the order of Vision's recognition languages on this Mac
// (docs/notes/android.md, "OCR languages"):
//
//	go test -tags ocrmeasure -run TestMeasureLanguages -v -timeout 90m ./internal/ocr
//
// It draws the lines of corpus (measure_corpus_darwin_test.go) with fonts
// of macOS as pages the width of a phone's screen, reads every page with
// each of measureVariants several times, and reports for each kind of page
// the lines read exactly, the character error rate and the lines read
// where no line is, with the time a read took. Settings from the
// environment:
//
//   - PINKY_OCR_SHOTS: a folder of more pages, screenshots named
//     <kind>-<language>-<mode>.png ("settings-ja-dark", "x-fr-system"),
//     each with its lines in a .json of the same name. TestMeasureShotText
//     writes what Vision reads in each as .cand.json, to be checked by eye
//     and saved as the .json.
//   - PINKY_OCR_ONLY_SHOTS: read those pages alone.
//   - PINKY_OCR_OUT: a folder for report.txt and lines.tsv, every line
//     read; a temporary one by default.
//   - PINKY_OCR_SAVE_PAGES: also save the drawn pages there, as BMPs.
//   - PINKY_OCR_RUNS: how often each page is read (5).
//   - PINKY_OCR_VARIANTS: the variants to run, by name or first letter,
//     separated by ";" ("a;f").

import (
	"encoding/json"
	"fmt"
	"image"
	"image/color"
	"image/draw"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"sort"
	"strconv"
	"strings"
	"testing"
	"time"
	"unicode"
	"unsafe"

	"github.com/ebitengine/purego/objc"
	"golang.org/x/image/font"
	"golang.org/x/image/font/gofont/goregular"
	"golang.org/x/image/font/opentype"
	"golang.org/x/image/font/sfnt"
	"golang.org/x/image/math/fixed"
	unorm "golang.org/x/text/unicode/norm"
)

func TestMeasureProbe(t *testing.T) {
	if err := loadVision(); err != nil {
		t.Fatal(err)
	}
	v := &vision
	cls := objc.ID(v.request)
	revs := cls.Send(objc.RegisterName("supportedRevisions"))
	first := objc.RegisterName("firstIndex")
	next := objc.RegisterName("indexGreaterThanIndex:")
	var list []uint64
	const notFound = ^uint64(0) >> 1 // NSNotFound
	for i := objc.Send[uint64](revs, first); i != notFound && len(list) < 20; i = objc.Send[uint64](revs, next, i) {
		list = append(list, i)
	}
	t.Logf("supported revisions: %v, default %d, current %d", list,
		objc.Send[uint64](cls, objc.RegisterName("defaultRevision")),
		objc.Send[uint64](cls, objc.RegisterName("currentRevision")))
	for _, rev := range list {
		for _, level := range []uint64{0, 1} {
			req := cls.Send(v.alloc).Send(v.init)
			req.Send(objc.RegisterName("setRevision:"), rev)
			req.Send(v.setLevel, level)
			langs := req.Send(objc.RegisterName("supportedRecognitionLanguagesAndReturnError:"), uintptr(0))
			t.Logf("revision %d level %d: %v", rev, level, nsStrings(langs))
			req.Send(v.release)
		}
	}
}

func TestMeasureFonts(t *testing.T) {
	for _, set := range corpus {
		for _, f := range set.fonts {
			if f.path == "go" {
				continue
			}
			names, err := faceNames(f.path)
			t.Logf("%s %s: %q %v", set.cat, f.path, names, err)
		}
	}
}

// mreq is one recognition request's settings.
type mreq struct {
	langs  []string
	rev    uint64 // 0: Vision's default
	nocorr bool   // no language correction
	auto   bool   // automaticallyDetectsLanguage
}

// measureRecognize runs one request per mreq on the picture, in one
// handler, and returns each one's lines.
func measureRecognize(img []byte, rs ...mreq) ([][]Line, error) {
	if err := loadVision(); err != nil {
		return nil, err
	}
	runtime.LockOSThread()
	defer runtime.UnlockOSThread()
	v := &vision
	pool := v.poolPush()
	defer v.poolPop(pool)
	data := objc.ID(v.nsData).Send(v.dataWithBytes, unsafe.Pointer(&img[0]), uint64(len(img)))
	runtime.KeepAlive(img)
	h := objc.ID(v.handler).Send(v.alloc).Send(v.initWithData, data, objc.ID(v.nsDict).Send(v.dictionary))
	if h == 0 {
		return nil, fmt.Errorf("cannot read the image")
	}
	defer h.Send(v.release)
	reqs := objc.ID(v.nsArray).Send(v.array)
	var ids []objc.ID
	setRevision := objc.RegisterName("setRevision:")
	for _, r := range rs {
		req := objc.ID(v.request).Send(v.alloc).Send(v.init)
		defer req.Send(v.release)
		if r.rev != 0 {
			req.Send(setRevision, r.rev)
		}
		req.Send(v.setLevel, uint64(0))
		req.Send(v.setCorrection, !r.nocorr)
		if len(r.langs) > 0 {
			langs := objc.ID(v.nsArray).Send(v.array)
			for _, l := range r.langs {
				langs.Send(v.addObject, objc.ID(v.nsString).Send(v.stringWithUTF8, l))
			}
			req.Send(v.setLanguages, langs)
		}
		if r.auto {
			req.Send(v.setAutoLanguage, true)
		}
		reqs.Send(v.addObject, req)
		ids = append(ids, req)
	}
	if ok := objc.Send[bool](h, v.perform, reqs, uintptr(0)); !ok {
		return nil, fmt.Errorf("Vision failed")
	}
	out := make([][]Line, len(ids))
	for k, req := range ids {
		res := req.Send(v.results)
		if res == 0 {
			continue
		}
		n := objc.Send[uint64](res, v.count)
		for i := uint64(0); i < n; i++ {
			obs := res.Send(v.objectAtIndex, i)
			cands := obs.Send(v.topCandidates, uint64(1))
			if cands == 0 || objc.Send[uint64](cands, v.count) == 0 {
				continue
			}
			top := cands.Send(v.objectAtIndex, uint64(0))
			bb := objc.Send[cgRect](obs, v.boundingBox)
			out[k] = append(out[k], Line{
				Text:       goString(objc.Send[uintptr](top.Send(v.str), v.utf8)),
				Confidence: objc.Send[float32](top, v.confidence),
				X:          bb.Origin.X, Y: 1 - bb.Origin.Y - bb.Size.H, W: bb.Size.W, H: bb.Size.H,
			})
		}
	}
	return out, nil
}

// mvariant is a way to read a picture: one request, or several whose
// lines merge.
type mvariant struct {
	name  string
	reqs  []mreq
	merge func([][]Line) []Line
	apart bool // the requests in handlers of their own, one after the other
	phone bool // the page's language goes before the first request's
	built bool // the page is read in LanguagesFor its language, as Pinky reads
}

// visionTags names the Vision language of each page language.
var visionTags = map[string]string{
	"en": "en-US", "zh": "zh-Hans", "zh-Hans": "zh-Hans", "zh-Hant": "zh-Hant",
	"ja": "ja-JP", "ko": "ko-KR", "fr": "fr-FR", "de": "de-DE", "es": "es-ES",
	"pt": "pt-BR", "it": "it-IT", "vi": "vi-VT", "tr": "tr-TR", "pl": "pl-PL",
	"cs": "cs-CZ", "nl": "nl-NL", "sv": "sv-SE", "ru": "ru-RU", "uk": "uk-UA",
	"th": "th-TH", "ar": "ar-SA", "hi": "hi-IN",
}

// forPage returns the variant as it reads page p: with phone set, the
// page's language first, then the rest of the first request's; with built
// set, LanguagesFor the page's language.
func (mv mvariant) forPage(p mpage) mvariant {
	if !mv.phone && !mv.built {
		return mv
	}
	lang := p.cat // "ja", "zh-Hans", or after a kind: "mix-zh", "sim-ja", "x-fr"
	if kind, rest, ok := strings.Cut(p.cat, "-"); ok && (kind == "mix" || kind == "sim" || kind == "x") {
		lang = rest
	}
	if mv.built {
		out := mv
		out.reqs = slices.Clone(mv.reqs)
		out.reqs[0].langs = LanguagesFor(lang)
		return out
	}
	tag, ok := visionTags[lang]
	if !ok {
		panic("no Vision language for page category " + p.cat)
	}
	langs := []string{tag}
	for _, l := range mv.reqs[0].langs {
		if l != tag {
			langs = append(langs, l)
		}
	}
	out := mv
	out.reqs = slices.Clone(mv.reqs)
	out.reqs[0].langs = langs
	return out
}

func (mv mvariant) read(img []byte) ([]Line, time.Duration, error) {
	start := time.Now()
	var reads [][]Line
	if mv.apart {
		for _, r := range mv.reqs {
			l, err := measureRecognize(img, r)
			if err != nil {
				return nil, 0, err
			}
			reads = append(reads, l[0])
		}
	} else {
		var err error
		if reads, err = measureRecognize(img, mv.reqs...); err != nil {
			return nil, 0, err
		}
	}
	d := time.Since(start)
	if mv.merge != nil {
		return mv.merge(reads), d, nil
	}
	return reads[0], d, nil
}

// lineScripts says which scripts a line's text holds.
type lineScripts struct{ han, kana, hangul, latin bool }

func scriptsOf(s string) lineScripts {
	var ls lineScripts
	for _, r := range s {
		switch {
		case unicode.Is(unicode.Han, r):
			ls.han = true
		case unicode.In(r, unicode.Hiragana, unicode.Katakana):
			ls.kana = true
		case unicode.Is(unicode.Hangul, r):
			ls.hangul = true
		case unicode.Is(unicode.Latin, r):
			ls.latin = true
		}
	}
	return ls
}

// overlap reports whether two lines lie on the same place: their heights
// overlap by half the smaller and their widths at all.
func overlap(a, b Line) bool {
	y := min(a.Y+a.H, b.Y+b.H) - max(a.Y, b.Y)
	x := min(a.X+a.W, b.X+b.W) - max(a.X, b.X)
	return x > 0 && y >= 0.5*min(a.H, b.H)
}

// mergeByScript merges reads of one picture: lines of the reads that lie
// on the same place form a group, whose script picks the read it is taken
// from (pick: a read's index for "kana", "hangul", "han" and "latin").
func mergeByScript(pick func(script string) int) func([][]Line) []Line {
	return func(reads [][]Line) []Line {
		type item struct {
			read int
			l    Line
		}
		var items []item
		for r, ls := range reads {
			for _, l := range ls {
				if strings.TrimSpace(l.Text) != "" && l.Confidence >= MinConfidence {
					items = append(items, item{r, l})
				}
			}
		}
		parent := make([]int, len(items))
		for i := range parent {
			parent[i] = i
		}
		find := func(i int) int {
			for parent[i] != i {
				parent[i] = parent[parent[i]]
				i = parent[i]
			}
			return i
		}
		for i := range items {
			for j := i + 1; j < len(items); j++ {
				if items[i].read != items[j].read && overlap(items[i].l, items[j].l) {
					parent[find(i)] = find(j)
				}
			}
		}
		groups := map[int][]item{}
		var roots []int
		for i := range items {
			r := find(i)
			if _, ok := groups[r]; !ok {
				roots = append(roots, r)
			}
			groups[r] = append(groups[r], items[i])
		}
		var out []Line
		for _, root := range roots {
			g := groups[root]
			var s lineScripts
			for _, it := range g {
				ls := scriptsOf(it.l.Text)
				s.han, s.kana, s.hangul, s.latin = s.han || ls.han, s.kana || ls.kana, s.hangul || ls.hangul, s.latin || ls.latin
			}
			script := "latin"
			switch {
			case s.kana:
				script = "kana"
			case s.hangul:
				script = "hangul"
			case s.han:
				script = "han"
			}
			want := pick(script)
			if !slices.ContainsFunc(g, func(it item) bool { return it.read == want }) {
				want = g[0].read // the read for the script missed the line
			}
			for _, it := range g {
				if it.read == want {
					out = append(out, it.l)
				}
			}
		}
		return out
	}
}

// mergeByConfidence merges reads of one picture: of lines of the reads
// that lie on the same place, those of the read most confident in them.
func mergeByConfidence(reads [][]Line) []Line {
	type item struct {
		read int
		l    Line
	}
	var items []item
	for r, ls := range reads {
		for _, l := range ls {
			if strings.TrimSpace(l.Text) != "" && l.Confidence >= MinConfidence {
				items = append(items, item{r, l})
			}
		}
	}
	parent := make([]int, len(items))
	for i := range parent {
		parent[i] = i
	}
	find := func(i int) int {
		for parent[i] != i {
			parent[i] = parent[parent[i]]
			i = parent[i]
		}
		return i
	}
	for i := range items {
		for j := i + 1; j < len(items); j++ {
			if items[i].read != items[j].read && overlap(items[i].l, items[j].l) {
				parent[find(i)] = find(j)
			}
		}
	}
	groups := map[int][]item{}
	var roots []int
	for i := range items {
		r := find(i)
		if _, ok := groups[r]; !ok {
			roots = append(roots, r)
		}
		groups[r] = append(groups[r], items[i])
	}
	var out []Line
	for _, root := range roots {
		g := groups[root]
		sum, n := map[int]float64{}, map[int]float64{}
		for _, it := range g {
			w := float64(len([]rune(it.l.Text)))
			sum[it.read] += float64(it.l.Confidence) * w
			n[it.read] += w
		}
		best, bestC := g[0].read, -1.0
		for r := range sum {
			if c := sum[r] / n[r]; c > bestC || (c == bestC && r < best) {
				best, bestC = r, c
			}
		}
		for _, it := range g {
			if it.read == best {
				out = append(out, it.l)
			}
		}
	}
	return out
}

// mline is a line of text a page holds, with its box normalized.
type mline struct {
	Text string  `json:"text"`
	X    float64 `json:"x"`
	Y    float64 `json:"y"`
	W    float64 `json:"w"`
	H    float64 `json:"h"`
}

// mpage is a picture to read, with its text.
type mpage struct {
	name, cat string
	img       []byte
	truth     []mline
	sim       bool
}

// renderPages draws a set's lines in a font as pictures the width of a
// phone's screen (1170 px), at sizes of UI text at 3x, every fourth line
// in iOS's secondary gray.
func renderPages(t *testing.T, set corpusSet, cf corpusFont) []mpage {
	t.Helper()
	var f *sfnt.Font
	var err error
	if cf.path == "go" {
		f, err = opentype.Parse(goregular.TTF)
	} else {
		f, err = loadFace(cf.path, cf.face)
	}
	if err != nil {
		t.Fatalf("font %v: %v", cf, err)
	}
	var buf sfnt.Buffer
	for _, l := range set.lines {
		for _, r := range l {
			if unicode.IsSpace(r) {
				continue
			}
			if g, err := f.GlyphIndex(&buf, r); err != nil || g == 0 {
				t.Fatalf("font %s %s has no glyph for %q in %q", cf.path, cf.face, r, l)
			}
		}
	}
	sizes := []float64{51, 42, 60, 45, 66, 39}
	gray := color.RGBA{138, 138, 142, 255}
	const w, maxH, left = 1170, 2532, 60
	name := filepath.Base(cf.path)
	if cf.face != "" {
		name = cf.face
	}
	var pages []mpage
	type placed struct {
		text           string
		size, baseline float64
		col            color.Color
	}
	var cur []placed
	y := 0.0
	flush := func() {
		if len(cur) == 0 {
			return
		}
		h := int(y + 100)
		img := image.NewRGBA(image.Rect(0, 0, w, h))
		draw.Draw(img, img.Bounds(), image.White, image.Point{}, draw.Src)
		var truth []mline
		for _, p := range cur {
			face, err := opentype.NewFace(f, &opentype.FaceOptions{Size: p.size, DPI: 72, Hinting: font.HintingNone})
			if err != nil {
				t.Fatal(err)
			}
			d := &font.Drawer{Dst: img, Src: image.NewUniform(p.col), Face: face}
			d.Dot = fixed.P(left, int(p.baseline))
			adv := d.MeasureString(p.text)
			d.DrawString(p.text)
			m := face.Metrics()
			asc, desc := float64(m.Ascent)/64, float64(m.Descent)/64
			truth = append(truth, mline{Text: p.text,
				X: float64(left) / w, Y: (p.baseline - asc) / float64(h),
				W: float64(adv) / 64 / w, H: (asc + desc) / float64(h)})
			face.Close()
		}
		pages = append(pages, mpage{name: fmt.Sprintf("%s/%s/%d", set.cat, name, len(pages)+1), cat: set.cat, img: encodeBMP(img), truth: truth})
		cur, y = nil, 0
	}
	for i, l := range set.lines {
		size := sizes[i%len(sizes)]
		// Smaller until the line fits the screen's width.
		for ; size > 30; size-- {
			face, err := opentype.NewFace(f, &opentype.FaceOptions{Size: size, DPI: 72, Hinting: font.HintingNone})
			if err != nil {
				t.Fatal(err)
			}
			adv := font.MeasureString(face, l)
			face.Close()
			if float64(adv)/64 <= w-2*left {
				break
			}
		}
		pitch := size * 2.4
		if y+pitch+100 > maxH {
			flush()
		}
		if y == 0 {
			y = 60
		}
		y += pitch
		col := color.Color(color.Black)
		if i%4 == 3 {
			col = gray
		}
		cur = append(cur, placed{text: l, size: size, baseline: y, col: col})
	}
	flush()
	return pages
}

// shotPages reads screenshots and their text from dir.
func shotPages(t *testing.T, dir string) []mpage {
	t.Helper()
	files, _ := filepath.Glob(filepath.Join(dir, "*.json"))
	var pages []mpage
	for _, j := range files {
		b, err := os.ReadFile(j)
		if err != nil {
			t.Fatal(err)
		}
		var truth []mline
		if err := json.Unmarshal(b, &truth); err != nil {
			t.Fatalf("%s: %v", j, err)
		}
		png := strings.TrimSuffix(j, ".json") + ".png"
		img, err := os.ReadFile(png)
		if err != nil {
			t.Fatal(err)
		}
		name := strings.TrimSuffix(filepath.Base(j), ".json")
		// <kind>-<lang>-<mode>: settings-ja-dark, x-fr-system
		parts := strings.Split(name, "-")
		kind := parts[0]
		if kind == "settings" {
			kind = "sim"
		}
		cat := kind + "-" + strings.Join(parts[1:len(parts)-1], "-")
		pages = append(pages, mpage{name: name, cat: cat, img: img, truth: truth, sim: true})
	}
	return pages
}

// fold folds text for comparison: NFKC, no white space.
func fold(s string) []rune {
	var out []rune
	for _, r := range unorm.NFKC.String(s) {
		if !unicode.IsSpace(r) {
			out = append(out, r)
		}
	}
	return out
}

func editDistance(a, b []rune) int {
	prev, cur := make([]int, len(b)+1), make([]int, len(b)+1)
	for j := range prev {
		prev[j] = j
	}
	for i := 1; i <= len(a); i++ {
		cur[0] = i
		for j := 1; j <= len(b); j++ {
			c := 1
			if a[i-1] == b[j-1] {
				c = 0
			}
			cur[j] = min(prev[j]+1, cur[j-1]+1, prev[j-1]+c)
		}
		prev, cur = cur, prev
	}
	return prev[len(b)]
}

// assign gives each line of the page the text OCR read in its place: the
// lines whose centers lie in its box (grown a little), left to right.
// Lines in no box are extras.
func assign(lines []Line, truth []mline) (got []string, conf []float32, extras []string) {
	parts := make([][]Line, len(truth))
	for _, l := range lines {
		if strings.TrimSpace(l.Text) == "" || l.Confidence < MinConfidence {
			continue
		}
		cx, cy := l.X+l.W/2, l.Y+l.H/2
		best, bestD := -1, 1e9
		for i, tl := range truth {
			if cx < tl.X-0.03 || cx > tl.X+tl.W+0.03 || cy < tl.Y-tl.H*0.3 || cy > tl.Y+tl.H*1.3 {
				continue
			}
			if d := abs(cy - (tl.Y + tl.H/2)); d < bestD {
				best, bestD = i, d
			}
		}
		if best < 0 {
			extras = append(extras, l.Text)
			continue
		}
		parts[best] = append(parts[best], l)
	}
	got = make([]string, len(truth))
	conf = make([]float32, len(truth))
	for i, p := range parts {
		sort.Slice(p, func(a, b int) bool { return p[a].X < p[b].X })
		var s []string
		for _, l := range p {
			s = append(s, strings.TrimSpace(l.Text))
			conf[i] += l.Confidence / float32(len(p))
		}
		got[i] = strings.Join(s, " ")
	}
	return got, conf, extras
}

func abs(x float64) float64 {
	if x < 0 {
		return -x
	}
	return x
}

type mscore struct {
	lines, exact, missing, extras int
	edits, chars                  int
}

func (s *mscore) add(o mscore) {
	s.lines += o.lines
	s.exact += o.exact
	s.missing += o.missing
	s.extras += o.extras
	s.edits += o.edits
	s.chars += o.chars
}

func (s mscore) String() string {
	if s.lines == 0 {
		return "-"
	}
	return fmt.Sprintf("%3.0f%% %5.1f%% %d", 100*float64(s.exact)/float64(s.lines), 100*float64(s.edits)/float64(s.chars), s.extras)
}

var (
	langsZh = []string{"zh-Hans", "zh-Hant", "en-US"}
	langsEn = []string{"en-US", "zh-Hans", "zh-Hant"}
	langsJa = []string{"ja-JP", "zh-Hans", "zh-Hant", "en-US"}
	langsKo = []string{"ko-KR", "zh-Hans", "zh-Hant", "en-US"}
	langsTw = []string{"zh-Hant", "zh-Hans", "en-US"}
)

// pickRead returns a merge's pick: the read for kana, hangul, han and the
// rest.
func pickRead(kana, hangul, han, latin int) func(string) int {
	return func(s string) int {
		switch s {
		case "kana":
			return kana
		case "hangul":
			return hangul
		case "han":
			return han
		}
		return latin
	}
}

func measureVariants() []mvariant {
	return []mvariant{
		{name: "a zh-Hans,zh-Hant,en (today)", reqs: []mreq{{langs: langsZh}}},
		{name: "c en,zh-Hans,zh-Hant", reqs: []mreq{{langs: langsEn}}},
		{name: "b ja,zh-Hans,zh-Hant,en", reqs: []mreq{{langs: langsJa}}},
		{name: "b ko,zh-Hans,zh-Hant,en", reqs: []mreq{{langs: langsKo}}},
		{name: "b zh-Hant,zh-Hans,en", reqs: []mreq{{langs: langsTw}}},
		{name: "x en only", reqs: []mreq{{langs: []string{"en-US"}}}},
		{name: "x ja only", reqs: []mreq{{langs: []string{"ja-JP"}}}},
		{name: "x ko only", reqs: []mreq{{langs: []string{"ko-KR"}}}},
		{name: "x ja,en", reqs: []mreq{{langs: []string{"ja-JP", "en-US"}}}},
		{name: "x zh-Hans,zh-Hant,en,ja,ko", reqs: []mreq{{langs: []string{"zh-Hans", "zh-Hant", "en-US", "ja-JP", "ko-KR"}}}},
		{name: "e a, no correction", reqs: []mreq{{langs: langsZh, nocorr: true}}},
		{name: "e c, no correction", reqs: []mreq{{langs: langsEn, nocorr: true}}},
		{name: "e a, revision 2", reqs: []mreq{{langs: langsZh, rev: 2}}},
		{name: "e auto, no languages", reqs: []mreq{{auto: true}}},
		{name: "e auto + a", reqs: []mreq{{langs: langsZh, auto: true}}},
		{name: "e auto + c", reqs: []mreq{{langs: langsEn, auto: true}}},
		{name: "e auto + b(ja)", reqs: []mreq{{langs: langsJa, auto: true}}},
		{name: "e auto + b(ko)", reqs: []mreq{{langs: langsKo, auto: true}}},
		{name: "d a+c by script", reqs: []mreq{{langs: langsZh}, {langs: langsEn}}, merge: mergeByScript(pickRead(0, 0, 0, 1))},
		{name: "d b(ja)+a by script", reqs: []mreq{{langs: langsJa}, {langs: langsZh}}, merge: mergeByScript(pickRead(0, 0, 1, 0))},
		{name: "d b(ko)+a by script", reqs: []mreq{{langs: langsKo}, {langs: langsZh}}, merge: mergeByScript(pickRead(0, 0, 1, 0))},
		{name: "d a+c by confidence", reqs: []mreq{{langs: langsZh}, {langs: langsEn}}, merge: mergeByConfidence},
		{name: "d b(ja)+a by confidence", reqs: []mreq{{langs: langsJa}, {langs: langsZh}}, merge: mergeByConfidence},
		{name: "d b(ko)+a by confidence", reqs: []mreq{{langs: langsKo}, {langs: langsZh}}, merge: mergeByConfidence},
		{name: "d a+c apart", reqs: []mreq{{langs: langsZh}, {langs: langsEn}}, merge: mergeByScript(pickRead(0, 0, 0, 1)), apart: true},
		{name: "b phone first, then a", reqs: []mreq{{langs: langsZh}}, phone: true},
		{name: "e auto + phone first, then a", reqs: []mreq{{langs: langsZh, auto: true}}, phone: true},
		{name: "f LanguagesFor (built)", reqs: []mreq{{}}, built: true},
	}
}

// TestMeasureShotText writes what the reference order reads in each
// screenshot of PINKY_OCR_SHOTS as name.cand.json, top to bottom, to be
// checked by eye and saved as name.json.
func TestMeasureShotText(t *testing.T) {
	dir := os.Getenv("PINKY_OCR_SHOTS")
	files, _ := filepath.Glob(filepath.Join(dir, "*.png"))
	ref := map[string][]string{
		"en": {"en-US"}, "zh-Hans": langsZh, "zh-Hant": langsTw,
		"ja": {"ja-JP", "en-US"}, "ko": {"ko-KR", "en-US"},
	}
	for _, f := range files {
		name := strings.TrimSuffix(filepath.Base(f), ".png")
		parts := strings.Split(name, "-")
		lang := strings.Join(parts[1:len(parts)-1], "-")
		img, err := os.ReadFile(f)
		if err != nil {
			t.Fatal(err)
		}
		reads, err := measureRecognize(img, mreq{langs: ref[lang]})
		if err != nil {
			t.Fatal(err)
		}
		lines := reads[0]
		sort.SliceStable(lines, func(a, b int) bool { return lines[a].Y < lines[b].Y })
		var out []mline
		for _, l := range lines {
			out = append(out, mline{Text: l.Text, X: l.X, Y: l.Y, W: l.W, H: l.H})
		}
		b, _ := json.MarshalIndent(out, "", " ")
		if err := os.WriteFile(filepath.Join(dir, name+".cand.json"), b, 0o644); err != nil {
			t.Fatal(err)
		}
	}
}

func TestMeasureLanguages(t *testing.T) {
	if err := loadVision(); err != nil {
		t.Fatal(err)
	}
	var pages []mpage
	if os.Getenv("PINKY_OCR_ONLY_SHOTS") == "" {
		for _, set := range corpus {
			for _, f := range set.fonts {
				pages = append(pages, renderPages(t, set, f)...)
			}
		}
	}
	if dir := os.Getenv("PINKY_OCR_SHOTS"); dir != "" {
		pages = append(pages, shotPages(t, dir)...)
	}
	out := os.Getenv("PINKY_OCR_OUT")
	if out == "" {
		out = t.TempDir()
	}
	if os.Getenv("PINKY_OCR_SAVE_PAGES") != "" {
		for _, p := range pages {
			if !p.sim {
				name := strings.ReplaceAll(p.name, "/", "_") + ".bmp"
				_ = os.WriteFile(filepath.Join(out, name), p.img, 0o644)
			}
		}
	}
	runs := 5
	if n, err := strconv.Atoi(os.Getenv("PINKY_OCR_RUNS")); err == nil && n > 0 {
		runs = n
	}
	only := os.Getenv("PINKY_OCR_VARIANTS") // letters or names
	var cats []string
	for _, p := range pages {
		if !slices.Contains(cats, p.cat) {
			cats = append(cats, p.cat)
		}
	}
	detail, err := os.Create(filepath.Join(out, "lines.tsv"))
	if err != nil {
		t.Fatal(err)
	}
	defer detail.Close()
	fmt.Fprintln(detail, "variant\tpage\ttruth\tread\tedits\tconfidence")
	var report strings.Builder
	fmt.Fprintf(&report, "%d pages, %d runs each; cells: exact lines, character error rate, extra lines\n\n%-30s", len(pages), runs, "variant")
	for _, c := range cats {
		fmt.Fprintf(&report, " | %-16s", c)
	}
	fmt.Fprintf(&report, " | first   | median  | p90     | med rendered | med sim | p90 sim\n")
	for _, mv := range measureVariants() {
		if only != "" && !slices.ContainsFunc(strings.Split(only, ";"), func(o string) bool {
			return o == mv.name || o == mv.name[:1]
		}) {
			continue
		}
		start := time.Now()
		if _, _, err := mv.forPage(pages[0]).read(pages[0].img); err != nil {
			t.Fatalf("%s: %v", mv.name, err)
		}
		first := time.Since(start)
		scores := map[string]*mscore{}
		var all, rendered, sim []time.Duration
		for _, p := range pages {
			var lines []Line
			for r := 0; r < runs; r++ {
				l, d, err := mv.forPage(p).read(p.img)
				if err != nil {
					t.Fatalf("%s on %s: %v", mv.name, p.name, err)
				}
				if r == 0 {
					lines = l
				}
				all = append(all, d)
				if p.sim {
					sim = append(sim, d)
				} else {
					rendered = append(rendered, d)
				}
			}
			got, conf, extras := assign(lines, p.truth)
			s := scores[p.cat]
			if s == nil {
				s = &mscore{}
				scores[p.cat] = s
			}
			var ps mscore
			for i, tl := range p.truth {
				want, have := fold(tl.Text), fold(got[i])
				e := editDistance(want, have)
				ps.lines++
				ps.chars += len(want)
				ps.edits += e
				if e == 0 {
					ps.exact++
				}
				if len(have) == 0 {
					ps.missing++
				}
				fmt.Fprintf(detail, "%s\t%s\t%s\t%s\t%d\t%.2f\n", mv.name, p.name, tl.Text, got[i], e, conf[i])
			}
			ps.extras = len(extras)
			for _, x := range extras {
				fmt.Fprintf(detail, "%s\t%s\t\t%s\textra\n", mv.name, p.name, x)
			}
			s.add(ps)
		}
		fmt.Fprintf(&report, "%-30s", mv.name)
		for _, c := range cats {
			s := mscore{}
			if scores[c] != nil {
				s = *scores[c]
			}
			fmt.Fprintf(&report, " | %-16s", s)
		}
		fmt.Fprintf(&report, " | %-7s | %-7s | %-7s | %-12s | %-7s | %s\n", ms(first), ms(pct(all, 50)), ms(pct(all, 90)), ms(pct(rendered, 50)), ms(pct(sim, 50)), ms(pct(sim, 90)))
		t.Logf("%s done in %v", mv.name, time.Since(start).Round(time.Second))
	}
	t.Log("\n" + report.String())
	if err := os.WriteFile(filepath.Join(out, "report.txt"), []byte(report.String()), 0o644); err != nil {
		t.Fatal(err)
	}
}

func pct(ds []time.Duration, p int) time.Duration {
	if len(ds) == 0 {
		return 0
	}
	s := slices.Clone(ds)
	slices.Sort(s)
	i := (len(s)*p + 99) / 100
	return s[max(0, min(len(s)-1, i-1))]
}

func ms(d time.Duration) string { return fmt.Sprintf("%dms", d.Milliseconds()) }

// TestMeasureUnsupported shows what Vision does with a language it does
// not read at the head of the list.
func TestMeasureUnsupported(t *testing.T) {
	for _, langs := range [][]string{
		{"el-GR", "zh-Hans", "zh-Hant", "en-US"},
		{"xx-XX", "zh-Hans", "zh-Hant", "en-US"},
		{"ja", "zh-Hans", "en-US"},
		{"zh-Hans", "zh-Hant", "en-US"},
	} {
		reads, err := measureRecognize(warmPicture, mreq{langs: langs})
		if err != nil {
			t.Logf("%v: error %v", langs, err)
			continue
		}
		for _, l := range reads[0] {
			t.Logf("%v: %q %.2f", langs, l.Text, l.Confidence)
		}
	}
}
