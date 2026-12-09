package ocr

import (
	"bytes"
	"context"
	"errors"
	"image"
	"image/color"
	"image/draw"
	"image/png"
	"os"
	"runtime"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"golang.org/x/image/font"
	"golang.org/x/image/font/gofont/goregular"
	"golang.org/x/image/font/opentype"
	"golang.org/x/image/math/fixed"

	"github.com/DIYgod/pinky/internal/driver"
	"github.com/DIYgod/pinky/internal/screen"
)

func TestExtras(t *testing.T) {
	els := []screen.Element{
		{Role: screen.RoleButton, Label: "Settings, button", Bounds: screen.Rect{X: 0, Y: 0, W: 500, H: 100}, Source: screen.SourceTree},
	}
	lines := []Line{
		{Text: "Settings", Confidence: 0.9, X: 0.1, Y: 0.01, W: 0.2, H: 0.02},          // shown by the button
		{Text: "Delivery in 25 min", Confidence: 0.9, X: 0.1, Y: 0.5, W: 0.5, H: 0.02}, // only OCR
		{Text: "  ", Confidence: 0.9, X: 0.1, Y: 0.6, W: 0.1, H: 0.02},
		{Text: "noise", Confidence: 0.1, X: 0.1, Y: 0.7, W: 0.1, H: 0.02},
	}
	got := Extras(els, lines, 1000, 2000)
	if len(got) != 1 || got[0].Label != "Delivery in 25 min" || got[0].Source != screen.SourceOCR || got[0].Role != screen.RoleText {
		t.Fatalf("Extras = %+v", got)
	}
	if want := (screen.Rect{X: 100, Y: 1000, W: 500, H: 40}); got[0].Bounds != want {
		t.Fatalf("bounds = %+v, want %+v", got[0].Bounds, want)
	}
}

// Lines read on the iPhone 17e Simulator (iOS 27.0, 1170×2532, 2026-12-04)
// with Chinese first among Languages: English with slips, and icons read
// as characters, on the elements that say them. Text that differs from
// what the element says stays.
func TestExtrasSlips(t *testing.T) {
	const w, h = 1170, 2532
	el := func(role, label string, x, y, bw, bh int) screen.Element {
		return screen.Element{Role: role, Label: label, Bounds: screen.Rect{X: x, Y: y, W: bw, H: bh}, Source: screen.SourceTree}
	}
	// line is a line of text at r, or across the middle of the element
	// when r is empty (mid).
	line := func(text string, r screen.Rect, e screen.Element) Line {
		if r.Empty() {
			b := e.Bounds
			r = screen.Rect{X: b.X + b.W/4, Y: b.Y + b.H/4, W: b.W / 2, H: b.H / 2}
		}
		return Line{Text: text, Confidence: 0.5, X: float64(r.X) / w, Y: float64(r.Y) / h, W: float64(r.W) / w, H: float64(r.H) / h}
	}
	var mid screen.Rect
	for _, c := range []struct {
		el    screen.Element
		text  string
		at    screen.Rect // where OCR read it
		shown bool
	}{
		{el(screen.RoleButton, "Choose File, no file selected", 24, 555, 798, 63), "no file selectea", mid, true},
		{el(screen.RoleTab, "Shared", 447, 2280, 276, 159), "Sharea", mid, true},
		{el(screen.RoleButton, "Pinky Helper", 849, 489, 282, 273), "Pinky Heiper", mid, true},
		{el(screen.RoleText, "All Shortcuts", 45, 312, 621, 126), "AlI Shortcuts", screen.Rect{X: 47, Y: 335, W: 616, H: 88}, true},
		{el(screen.RoleOther, "Improved Shared Albums, Share photos and videos in their original resolution", 114, 513, 942, 327), "Improvea Sharea Albums", mid, true},
		{el(screen.RoleInput, "Search", 48, 459, 1074, 132), "Q Search", screen.Rect{X: 88, Y: 495, W: 247, H: 57}, true},
		{el(screen.RoleInput, "Address, \u200e127.0.0.1", 486, 2328, 198, 63), "127.0.0.1X", mid, true},
		{el(screen.RoleButton, "Tabs", 924, 2286, 144, 144), "口", screen.Rect{X: 956, Y: 2325, W: 77, H: 69}, true},
		{el(screen.RoleButton, "New Shortcut", 483, 2229, 204, 201), "十", screen.Rect{X: 548, Y: 2292, W: 73, H: 73}, true},
		// A number that changed, a word that grew, a badge, the icon of a
		// button with no label, a letter on what is no control, a
		// character too small in its row to be the row's icon.
		{el(screen.RoleText, "Delivery in 25 min", 24, 900, 900, 60), "Delivery in 26 min", mid, false},
		{el(screen.RoleButton, "Follow", 24, 1000, 300, 90), "Followed", mid, false},
		{el(screen.RoleTab, "Chats", 0, 2280, 270, 159), "3", mid, false},
		{el(screen.RoleButton, "", 483, 2229, 204, 201), "十", screen.Rect{X: 548, Y: 2292, W: 73, H: 73}, false},
		{el(screen.RoleOther, "Section index", 1125, 303, 45, 1971), "A", screen.Rect{X: 1129, Y: 739, W: 29, H: 33}, false},
		{el(screen.RoleInput, "Search", 48, 459, 1074, 132), "Seattle", mid, false},
		{el(screen.RoleButton, "Mom", 6, 417, 1116, 195), "新", screen.Rect{X: 400, Y: 480, W: 60, H: 60}, false},
	} {
		got := Extras([]screen.Element{c.el}, []Line{line(c.text, c.at, c.el)}, w, h)
		if shown := len(got) == 0; shown != c.shown {
			t.Errorf("%q on %s %q: shown %v, want %v", c.text, c.el.Role, c.el.Label, shown, c.shown)
		}
	}
}

func TestNearly(t *testing.T) {
	for _, c := range []struct {
		s, t string
		want bool
	}{
		{"choosefilenofileselected", "nofileselectea", true}, // two slips in 14
		{"shared", "sharea", true},                           // one in 6
		{"search", "qsearch", true},                          // one added
		{"address127001", "127001x", true},                   // one added after the digits
		{"today", "tday", false},                             // under five: no slip
		{"today", "tooay", true},
		{"deliveryin25min", "deliveryin26min", false}, // a digit
		{"address127001", "address12001", false},      // a digit left out
		{"follow", "followed", false},                 // two in 8
		{"improvedsharedalbums", "improveasharealbums", true},
		{"", "shared", false},
	} {
		if got := nearly(c.s, c.t); got != c.want {
			t.Errorf("nearly(%q, %q) = %v, want %v", c.s, c.t, got, c.want)
		}
	}
}

func TestKeyboardTop(t *testing.T) {
	var lines []Line
	for i, l := range "QWERTYU" {
		lines = append(lines, Line{Text: string(l), X: float64(i) / 7, Y: 0.68 + float64(i%2)*0.07, W: 0.03})
	}
	top, ok := KeyboardTop(lines)
	if !ok || top < 0.65 || top > 0.67 {
		t.Fatalf("KeyboardTop = %v, %v", top, ok)
	}
	if _, ok := KeyboardTop(lines[:4]); ok {
		t.Fatal("four letters made a keyboard")
	}
}

// TestEncodeBMP checks the BMP against the pixels it was made from.
func TestEncodeBMP(t *testing.T) {
	img := image.NewRGBA(image.Rect(0, 0, 3, 2))
	img.Set(0, 0, color.RGBA{R: 255, A: 255})
	img.Set(2, 1, color.RGBA{B: 255, A: 255})
	b := encodeBMP(img)
	stride := 12 // 3 pixels of 3 bytes, padded to 4
	if len(b) != 54+stride*2 || string(b[:2]) != "BM" {
		t.Fatalf("BMP of %d bytes, header %q", len(b), b[:2])
	}
	// Bottom-up: the image's top row is the file's last.
	top, bottom := b[54+stride:], b[54:]
	if top[0] != 0 || top[1] != 0 || top[2] != 255 { // red, as BGR
		t.Fatalf("top left = %v", top[:3])
	}
	if bottom[6] != 255 || bottom[7] != 0 || bottom[8] != 0 { // blue
		t.Fatalf("bottom right = %v", bottom[6:9])
	}
}

// textImage draws lines of text, black on white, 64 px high, one per 160
// px from the top, and returns where each starts.
func textImage(t *testing.T, w, h int, lines ...string) *image.RGBA {
	t.Helper()
	f, err := opentype.Parse(goregular.TTF)
	if err != nil {
		t.Fatal(err)
	}
	face, err := opentype.NewFace(f, &opentype.FaceOptions{Size: 48, DPI: 96, Hinting: font.HintingFull})
	if err != nil {
		t.Fatal(err)
	}
	defer face.Close()
	img := image.NewRGBA(image.Rect(0, 0, w, h))
	draw.Draw(img, img.Bounds(), image.White, image.Point{}, draw.Src)
	d := &font.Drawer{Dst: img, Src: image.Black, Face: face}
	for i, l := range lines {
		d.Dot = fixed.P(60, 160*(i+1))
		d.DrawString(l)
	}
	return img
}

// TestRecognize reads drawn text with the computer's recognizer, where it
// has one.
func TestRecognize(t *testing.T) {
	if err := Supported(); err != nil {
		if !errors.Is(err, driver.ErrUnsupported) {
			t.Fatalf("Supported = %v, which is not ErrUnsupported", err)
		}
		if runtime.GOOS == "darwin" {
			t.Fatalf("no OCR on macOS: %v", err)
		}
		if _, err := RecognizeImage(image.NewRGBA(image.Rect(0, 0, 8, 8)), Options{}); !errors.Is(err, driver.ErrUnsupported) {
			t.Fatalf("RecognizeImage without OCR = %v", err)
		}
		t.Skipf("no OCR here: %v", err)
	}
	// English alone: with Chinese first (Languages), Vision reads some
	// fonts' "d" as "a" (see TestRecognizeChinese).
	en := Options{Languages: []string{"en-US"}}
	img := textImage(t, 1080, 600, "Pinky reads this line", "Order 42 now")
	check := func(name string, lines []Line, err error) {
		t.Helper()
		if err != nil {
			t.Fatalf("%s: %v", name, err)
		}
		var got []string
		found := 0
		for _, l := range lines {
			got = append(got, l.Text)
			switch {
			case strings.Contains(l.Text, "Pinky reads this line"):
				found++
				// Drawn from x 60, baseline y 160 of 600: the box's top is
				// above the baseline and its middle a little above too.
				if l.X < 0.03 || l.X > 0.08 || l.Y > 160.0/600 || l.Y+l.H < 120.0/600 {
					t.Errorf("%s: box of %q = %+v", name, l.Text, l)
				}
			case strings.Contains(l.Text, "Order 42"):
				found++
			}
		}
		if found != 2 {
			t.Fatalf("%s read %q", name, got)
		}
	}
	start := time.Now()
	lines, err := RecognizeImage(img, en)
	check("RecognizeImage", lines, err)
	t.Logf("first recognition: %v", time.Since(start))

	var buf bytes.Buffer
	if err := png.Encode(&buf, img); err != nil {
		t.Fatal(err)
	}
	start = time.Now()
	lines, err = Recognize(buf.Bytes(), en)
	check("Recognize", lines, err)
	t.Logf("from a PNG: %v", time.Since(start))

	// A part of a larger picture, as a frame cropped to the screen.
	big := textImage(t, 1200, 700, "Pinky reads this line", "Order 42 now")
	sub := big.SubImage(image.Rect(0, 0, 1080, 600))
	lines, err = RecognizeImage(sub, en)
	check("RecognizeImage of a sub-image", lines, err)
}

// TestRecognizeChinese reads Chinese next to English with Pinky's
// languages, drawn with a system font of macOS.
func TestRecognizeChinese(t *testing.T) {
	if Supported() != nil {
		t.Skip("no OCR here")
	}
	data, err := os.ReadFile("/System/Library/Fonts/Hiragino Sans GB.ttc")
	if err != nil {
		t.Skipf("no Chinese font: %v", err)
	}
	coll, err := opentype.ParseCollection(data)
	if err != nil {
		t.Fatal(err)
	}
	f, err := coll.Font(0)
	if err != nil {
		t.Fatal(err)
	}
	face, err := opentype.NewFace(f, &opentype.FaceOptions{Size: 30, DPI: 96})
	if err != nil {
		t.Fatal(err)
	}
	defer face.Close()
	want := []string{"支付宝 小程序 立即还款", "余额宝 Balance 4,321.09 元"}
	img := image.NewRGBA(image.Rect(0, 0, 1080, 400))
	draw.Draw(img, img.Bounds(), image.White, image.Point{}, draw.Src)
	d := &font.Drawer{Dst: img, Src: image.Black, Face: face}
	for i, s := range want {
		d.Dot = fixed.P(40, 120*(i+1))
		d.DrawString(s)
	}
	lines, err := RecognizeImage(img, Options{Languages: Languages})
	if err != nil {
		t.Fatal(err)
	}
	var got []string
	for _, l := range lines {
		got = append(got, l.Text)
	}
	for _, w := range want {
		found := false
		for _, g := range got {
			found = found || norm(g) == norm(w)
		}
		if !found {
			t.Errorf("read %q, want a line %q", got, w)
		}
	}
}

// TestRecognizePhoneLanguages reads lines drawn with fonts of macOS in the
// languages of phones set to them (LanguagesFor): Korean and Russian, of
// which Vision read nothing with Chinese first (Languages) on macOS 27,
// Japanese, and Chinese on a phone in Japanese, which Japanese first still
// reads (docs/notes/android.md, "OCR languages").
func TestRecognizePhoneLanguages(t *testing.T) {
	if Supported() != nil {
		t.Skip("no OCR here")
	}
	for _, c := range []struct{ phone, font, line string }{
		{"ko-KR", "/System/Library/Fonts/AppleSDGothicNeo.ttc", "개인정보 보호 및 보안"},
		{"ru-RU", "/System/Library/Fonts/Supplemental/Arial.ttf", "Конфиденциальность и безопасность"},
		{"ja-JP", "/System/Library/Fonts/ヒラギノ角ゴシック W3.ttc", "ホーム画面とアプリライブラリ"},
		{"ja-JP", "/System/Library/Fonts/Hiragino Sans GB.ttc", "搜索联系人、群聊、聊天记录"},
	} {
		img := fontImage(t, c.font, c.line)
		if img == nil {
			continue
		}
		langs := LanguagesFor(c.phone)
		lines, err := RecognizeImage(img, Options{Languages: langs})
		if err != nil {
			t.Fatal(err)
		}
		var got []string
		for _, l := range lines {
			got = append(got, l.Text)
		}
		if len(got) != 1 || norm(got[0]) != norm(c.line) {
			t.Errorf("%s: read %q in %v, want %q", c.phone, got, langs, c.line)
		}
	}
}

// fontImage draws a line of text, black on white, with a font of macOS
// (the first of a collection); nil, after a log, without the font.
func fontImage(t *testing.T, path, line string) image.Image {
	t.Helper()
	data, err := os.ReadFile(path)
	if err != nil {
		t.Logf("no font %s: %v", path, err)
		return nil
	}
	coll, err := opentype.ParseCollection(data)
	if err != nil {
		t.Fatal(err)
	}
	f, err := coll.Font(0)
	if err != nil {
		t.Fatal(err)
	}
	face, err := opentype.NewFace(f, &opentype.FaceOptions{Size: 36, DPI: 96})
	if err != nil {
		t.Fatal(err)
	}
	defer face.Close()
	img := image.NewRGBA(image.Rect(0, 0, 1080, 240))
	draw.Draw(img, img.Bounds(), image.White, image.Point{}, draw.Src)
	d := &font.Drawer{Dst: img, Src: image.Black, Face: face, Dot: fixed.P(40, 140)}
	d.DrawString(line)
	return img
}

// TestWarmPicture checks that the picture Warm reads has text in it.
func TestWarmPicture(t *testing.T) {
	if Supported() != nil {
		t.Skip("no OCR here")
	}
	lines, err := Recognize(warmPicture, Options{Languages: Languages})
	if err != nil || len(lines) == 0 {
		t.Fatalf("Recognize(warm.png) = %v, %v", lines, err)
	}
	Warm(nil)
	Warm(Languages)
}

func TestLanguagesFor(t *testing.T) {
	then := func(first string) []string { return append([]string{first}, Languages...) }
	for _, c := range []struct {
		phone string
		want  []string
	}{
		{"", Languages},
		{"en", Languages},
		{"en-GB", Languages},
		{"zh-Hans-CN", Languages},
		{"zh-Hant-TW", Languages},
		{"zh_TW", Languages},
		{"yue-Hant", Languages},
		{"he", Languages}, // Vision reads no Hebrew
		{"el-GR", Languages},
		{"ja", then("ja-JP")},
		{"ja-JP", then("ja-JP")},
		{"ja_JP", then("ja-JP")},
		{"JA", then("ja-JP")},
		{"ko-KR", then("ko-KR")},
		{"fr-CA", then("fr-FR")},
		{"pt-PT", then("pt-BR")},
		{"vi", then("vi-VT")},
		{"in-ID", then("id-ID")}, // Android's code for Indonesian
		{"nb", then("nb-NO")},
		{"ar-EG", then("ar-SA")},
		{"th-TH", then("th-TH")},
		{"ru", then("ru-RU")},
	} {
		if got := LanguagesFor(c.phone); !slices.Equal(got, c.want) {
			t.Errorf("LanguagesFor(%q) = %v, want %v", c.phone, got, c.want)
		}
	}
	if want := []string{"zh-Hans", "zh-Hant", "en-US"}; !slices.Equal(Languages, want) {
		t.Fatalf("Languages = %v, want %v", Languages, want)
	}
}

// TestPhone follows a phone's language through reads that succeed, fail
// and come due, on a clock of the test's.
func TestPhone(t *testing.T) {
	now := time.Unix(1_000_000, 0)
	var clock sync.Mutex
	phoneNow = func() time.Time { clock.Lock(); defer clock.Unlock(); return now }
	t.Cleanup(func() { phoneNow = time.Now })
	later := func(d time.Duration) { clock.Lock(); now = now.Add(d); clock.Unlock() }

	type answer struct {
		lang string
		err  error
	}
	answers := make(chan answer)
	warmed := make(chan []string, 8)
	p := NewPhone(func(ctx context.Context) (string, error) {
		a := <-answers
		return a.lang, a.err
	}, func(langs []string) { warmed <- langs })
	reading := func() bool { p.mu.Lock(); defer p.mu.Unlock(); return p.reading }
	read := func(a answer, first string) {
		t.Helper()
		answers <- a
		if w := <-warmed; w[0] != first {
			t.Fatalf("warmed %v after reading %q, want %s first", w, a.lang, first)
		}
		if reading() {
			t.Fatal("still reading")
		}
	}

	// The first use reads the language; until then, Languages.
	if got := p.Languages(); !slices.Equal(got, Languages) || !reading() {
		t.Fatalf("first Languages = %v, reading %v", got, reading())
	}
	p.Refresh() // one read at a time
	read(answer{lang: "ja-JP"}, "ja-JP")
	if p.Language() != "ja-JP" || p.Languages()[0] != "ja-JP" || reading() {
		t.Fatalf("after a read: %q %v, reading %v", p.Language(), p.Languages(), reading())
	}

	// Read again once stale; a read that fails keeps the language, and
	// the next comes sooner.
	later(phoneStale - time.Second)
	p.Language()
	if reading() {
		t.Fatal("read again before it was stale")
	}
	later(time.Second)
	if p.Language() != "ja-JP" || !reading() {
		t.Fatal("no read once stale")
	}
	read(answer{err: errors.New("lockdown: no answer")}, "ja-JP")
	if p.Language() != "ja-JP" || reading() {
		t.Fatalf("after a failed read: %q, reading %v", p.Language(), reading())
	}
	later(phoneRetry)
	p.Languages()
	if !reading() {
		t.Fatal("no read after a failed one")
	}
	read(answer{lang: "ko_KR"}, "ko-KR")

	// Refresh reads at once; a read that finds no language changes nothing.
	p.Refresh()
	if !reading() {
		t.Fatal("Refresh did not read")
	}
	read(answer{lang: " "}, "ko-KR")
	if p.Language() != "ko_KR" {
		t.Fatalf("Language = %q", p.Language())
	}

	// No way to read the language: Languages, warmed by Refresh.
	q := NewPhone(nil, func(langs []string) { warmed <- langs })
	q.Refresh()
	if w := <-warmed; !slices.Equal(w, Languages) || !slices.Equal(q.Languages(), Languages) || q.Language() != "" {
		t.Fatalf("without a reader: warmed %v, Languages %v", w, q.Languages())
	}
	var none *Phone
	none.Refresh()
	if !slices.Equal(none.Languages(), Languages) || none.Language() != "" {
		t.Fatal("a nil Phone reads in other languages")
	}
}

func TestJoinWords(t *testing.T) {
	for _, c := range []struct {
		words []string
		want  string
	}{
		{[]string{"Order", "42", "now"}, "Order 42 now"},
		{[]string{"立即", "还", "款"}, "立即还款"},
		{[]string{"余额宝", "Balance", "4,321.09", "元"}, "余额宝 Balance 4,321.09 元"},
		{[]string{"设置", "，", "完成"}, "设置，完成"},
		{[]string{"", " Pay ", ""}, "Pay"},
	} {
		if got := joinWords(c.words); got != c.want {
			t.Errorf("joinWords(%q) = %q, want %q", c.words, got, c.want)
		}
	}
}

func TestBGRA(t *testing.T) {
	img := image.NewRGBA(image.Rect(0, 0, 4, 2))
	img.Set(0, 0, color.RGBA{R: 200, G: 100, B: 50, A: 255})
	img.Set(1, 0, color.RGBA{R: 100, G: 100, B: 150, A: 255})
	pix, w, h := bgra(img, 0)
	if w != 4 || h != 2 || len(pix) != 32 || pix[0] != 50 || pix[1] != 100 || pix[2] != 200 || pix[3] != 255 {
		t.Fatalf("bgra = %v, %dx%d", pix[:8], w, h)
	}
	// Longer than the engine takes: scaled down by a whole factor,
	// averaging the pixels it folds together.
	pix, w, h = bgra(img, 3)
	if w != 2 || h != 1 || pix[0] != 50 || pix[1] != 50 || pix[2] != 75 {
		t.Fatalf("scaled = %v, %dx%d", pix, w, h)
	}
}
