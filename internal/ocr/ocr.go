// Package ocr reads text from pictures of a phone's screen, for screens
// whose element tree misses it: web views and canvases on Android, and
// iPhones read without frames. It uses the computer's own recognizer,
// called without cgo: Vision on macOS and Windows.Media.Ocr on Windows.
// Other systems have none, which Supported reports.
package ocr

import (
	"context"
	_ "embed"
	"image"
	"math"
	"slices"
	"strings"
	"sync"
	"time"
	"unicode"

	"github.com/DIYgod/pinky/internal/screen"
)

// Line is one line of text OCR found, with a box normalized to 0..1 from
// the image's top-left corner.
type Line struct {
	Text       string
	Confidence float32
	X, Y, W, H float64
}

// Options tune a recognition.
type Options struct {
	Fast bool // the fast recognizer: lower accuracy, no language correction
	// Languages are in priority order, e.g. "zh-Hans", "en-US". Vision gets
	// those it lists as read on this Mac (keepReadable).
	Languages []string
	// AutoLanguage lets Vision detect the language. It can load extra
	// models on the fly, which has taken over ten seconds.
	AutoLanguage bool
}

// Languages are the languages Pinky reads a phone's screen in, in priority
// order, when the phone is in Chinese or English, in a language Vision does
// not read, or in one Pinky does not know (LanguagesFor). Windows reads
// every phone in the first of them that is installed.
var Languages = []string{"zh-Hans", "zh-Hant", "en-US"}

// visionFirst names, by ISO 639 code, the languages other than Chinese and
// English that Vision's accurate recognizer reads on macOS 27.2 (with its
// default revision, 3), each as the tag that goes first among a phone's
// languages when the phone is set to it, written as Vision lists it.
// Older versions of macOS read fewer of them, and Vision gets only those
// it lists (keepReadable). Android names Indonesian "in".
var visionFirst = map[string]string{
	"ja": "ja-JP", "ko": "ko-KR",
	"fr": "fr-FR", "de": "de-DE", "es": "es-ES", "pt": "pt-BR", "it": "it-IT",
	"nl": "nl-NL", "da": "da-DK", "sv": "sv-SE", "no": "no-NO", "nb": "nb-NO", "nn": "nn-NO",
	"fi": "fi-FI", "pl": "pl-PL", "cs": "cs-CZ", "ro": "ro-RO", "tr": "tr-TR",
	"id": "id-ID", "in": "id-ID", "ms": "ms-MY", "vi": "vi-VT",
	"ru": "ru-RU", "uk": "uk-UA", "th": "th-TH", "ar": "ar-SA", "hi": "hi-IN", "mr": "mr-IN",
}

// LanguagesFor returns the languages to read a phone's screen in, in
// priority order, for the phone's language: a tag or locale such as "ja",
// "ja-JP", "ja_JP" or "zh-Hant-TW", or "" when it is not known.
//
// Vision reads with the model of the first language it has, and that
// model reads its own script and Latin letters (Chinese and Japanese read
// each other's characters too). Measured on macOS 27 (docs/notes/android.md,
// "OCR languages"): with Chinese first it reads Chinese and Japanese right,
// English with a slip in one line in fifteen ("Sharea" for "Shared"),
// European accents poorly, and next to no Korean, Thai, Arabic, Cyrillic
// or Devanagari; with English first it reads no Chinese or Japanese at
// all. So a phone in another language Vision reads has that one first,
// then Languages. A phone in English keeps Chinese first, as English first
// would lose every Chinese line it shows; so do phones in Chinese and in
// languages Vision does not read. On a Mac whose Vision does not read the
// phone's language (older versions of macOS read fewer), Vision gets the
// rest, Languages.
func LanguagesFor(phone string) []string {
	lang, _, _ := strings.Cut(strings.ReplaceAll(phone, "_", "-"), "-")
	first, ok := visionFirst[strings.ToLower(lang)]
	if !ok {
		return Languages
	}
	return append([]string{first}, Languages...)
}

// MinConfidence is the confidence below which a line is left out of the
// screen.
const MinConfidence = 0.3

// Supported reports whether this computer can read text from pictures:
// nil, or why not, wrapping driver.ErrUnsupported. It is cheap: the
// recognizer's models load at the first recognition.
func Supported() error { return supported() }

// Recognize reads the text in an encoded image (PNG or JPEG).
func Recognize(img []byte, opt Options) ([]Line, error) { return recognize(img, opt) }

// RecognizeImage reads the text in a decoded image, such as a frame of the
// live video.
func RecognizeImage(img image.Image, opt Options) ([]Line, error) {
	return recognizeImage(img, opt)
}

// warmPicture is a small picture of "Pinky 拼读 42": English, Chinese and
// digits, so that a recognition of it loads what reading a screen needs.
//
//go:embed warm.png
var warmPicture []byte

// warmed holds the first languages Warm has loaded the models for.
var warmed sync.Map

// Warm loads the recognizer's models for reading in langs (Languages when
// empty) in the background, so that the first screen read with OCR need
// not wait for them: once per process for each first language, whose
// model Vision reads with. Vision takes 0.1 to 0.6 s for that while macOS
// keeps the models it compiled, and 13 to 17 s when it has dropped them
// (seen after builds and on a Mac that had not run OCR for a while).
func Warm(langs []string) {
	if len(langs) == 0 {
		langs = Languages
	}
	if Supported() != nil {
		return
	}
	if _, done := warmed.LoadOrStore(langs[0], true); done {
		return
	}
	go func() { _, _ = Recognize(warmPicture, Options{Languages: langs}) }()
}

// Phone keeps the languages to read one phone's screen in (LanguagesFor
// its language). It reads the phone's language in the background, so that
// no screen read waits for it: when the driver asks (Refresh), at its
// first use, again once what it read is phoneStale old, and phoneRetry
// after a read that failed. After each read it warms the recognizer for
// the phone's languages. A nil *Phone reads in Languages.
type Phone struct {
	read func(context.Context) (string, error)
	warm func([]string)

	mu      sync.Mutex
	lang    string    // the phone's language as last read; "" before
	langs   []string  // LanguagesFor(lang)
	readAt  time.Time // when the last read ended; zero before the first
	failed  bool      // the last read failed or found no language
	reading bool
}

// How often Phone reads a phone's language, and how long a read may take.
const (
	phoneStale   = 5 * time.Minute
	phoneRetry   = 30 * time.Second
	phoneTimeout = 10 * time.Second
)

// phoneNow is Phone's clock (tests set it).
var phoneNow = time.Now

// NewPhone returns a Phone for a phone whose language read returns, as
// LanguagesFor takes it ("ja-JP", "zh-Hans-CN"); read is nil when there is
// no way to know it. warm loads the recognizer's models for a phone's
// languages (Warm); nil loads nothing.
func NewPhone(read func(context.Context) (string, error), warm func([]string)) *Phone {
	return &Phone{read: read, warm: warm, langs: Languages}
}

// Language returns the phone's language as last read: "" before a read
// succeeded.
func (p *Phone) Language() string {
	lang, _ := p.current()
	return lang
}

// Languages returns the languages to read the phone's screen in: those of
// its language as last read, Languages before. Callers must not change
// the slice.
func (p *Phone) Languages() []string {
	_, langs := p.current()
	return langs
}

// current returns what Language and Languages do, and starts a read of
// the phone's language when one is due.
func (p *Phone) current() (string, []string) {
	if p == nil {
		return "", Languages
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	due := phoneStale
	if p.failed {
		due = phoneRetry
	}
	if p.readAt.IsZero() || phoneNow().Sub(p.readAt) >= due {
		p.startLocked()
	}
	return p.lang, p.langs
}

// Refresh reads the phone's language again now, in the background, and
// then warms the recognizer for its languages; with no way to read it, it
// warms it for Languages. Drivers call it as a phone opens and as an agent
// starts working on it, since the person may have changed the phone's
// language in between.
func (p *Phone) Refresh() {
	if p == nil {
		return
	}
	if p.read == nil {
		if p.warm != nil {
			p.warm(Languages)
		}
		return
	}
	p.mu.Lock()
	p.startLocked()
	p.mu.Unlock()
}

// startLocked starts a read of the phone's language, unless one runs.
// Callers hold p.mu.
func (p *Phone) startLocked() {
	if p.read == nil || p.reading {
		return
	}
	p.reading = true
	go func() {
		ctx, cancel := context.WithTimeout(context.Background(), phoneTimeout)
		lang, err := p.read(ctx)
		cancel()
		lang = strings.TrimSpace(lang)
		p.mu.Lock()
		p.reading, p.readAt = false, phoneNow()
		p.failed = err != nil || lang == ""
		if !p.failed {
			p.lang, p.langs = lang, LanguagesFor(lang)
		}
		langs := p.langs
		p.mu.Unlock()
		if p.warm != nil {
			p.warm(langs)
		}
	}()
}

// Rect is a line's box in a w x h screen.
func Rect(l Line, w, h int) screen.Rect {
	return screen.Rect{
		X: int(l.X * float64(w)), Y: int(l.Y * float64(h)),
		W: int(l.W * float64(w)), H: int(l.H * float64(h)),
	}
}

// Extras returns the lines no element already shows, as OCR elements of a
// w x h screen: a line counts as shown when its center lies in an element
// that says it (says). Empty lines and lines below MinConfidence are left
// out.
func Extras(els []screen.Element, lines []Line, w, h int) []screen.Element {
	var out []screen.Element
	for _, l := range lines {
		text := strings.TrimSpace(l.Text)
		if text == "" || l.Confidence < MinConfidence {
			continue
		}
		r := Rect(l, w, h)
		c := r.Center()
		nt := norm(text)
		shown := false
		for _, e := range els {
			if e.Bounds.Contains(c) && says(e, nt, r) {
				shown = true
				break
			}
		}
		if !shown {
			out = append(out, screen.Element{Role: screen.RoleText, Label: text, Source: screen.SourceOCR, Bounds: r})
		}
	}
	return out
}

// says reports whether an element says the text t (folded by norm) of a
// line in it, at r: its label holds t, or t as OCR misread it (nearly), or
// t is one character, no digit, that fills a good part of a control with a
// label (a quarter of its width and of its height at least), which is the
// control's icon. On the iPhone 17e Simulator (iOS 27.0, 2026-12-04),
// with Chinese first, as phones in Chinese and English read (LanguagesFor),
// Vision read English with slips at confidence 0.5, "Sharea" on a tab
// "Shared", "no file selectea" on a button "Choose File, no file
// selected", "Q Search" on a search field's magnifying glass and
// placeholder, and icons as "口" (Safari's Tabs button) and "十" (a plus):
// lines repeating what the elements say.
func says(e screen.Element, t string, r screen.Rect) bool {
	label := norm(e.Label)
	if strings.Contains(label, t) {
		return true
	}
	if label == "" {
		return false
	}
	if c := []rune(t); len(c) == 1 {
		return !unicode.IsDigit(c[0]) && control(e.Role) && e.Bounds.W <= 4*r.W && e.Bounds.H <= 4*r.H
	}
	return nearly(label, t)
}

// control reports whether elements of a role are controls, or images.
func control(role string) bool {
	switch role {
	case screen.RoleButton, screen.RoleTab, screen.RoleLink, screen.RoleInput,
		screen.RoleSwitch, screen.RoleCheckbox, screen.RoleImage:
		return true
	}
	return false
}

// nearly reports whether s holds t but for OCR's slips in at most one
// letter in five of t: a letter added, left out or read as another. Digits
// must be as they are, so "26 min" is not "25 min". Both are folded by
// norm. It is Sellers' algorithm: the edit distance from t to the closest
// part of s.
func nearly(s, t string) bool {
	tr, sr := []rune(t), []rune(s)
	most := len(tr) / 5
	if most == 0 {
		return false
	}
	const never = math.MaxInt32
	// prev[j], then cur[j]: the fewest slips that read t's first runes as
	// a part of s ending before s's rune j. Any part: prev starts at 0.
	prev, cur := make([]int, len(sr)+1), make([]int, len(sr)+1)
	for _, a := range tr {
		letter := unicode.IsLetter(a)
		cur[0] = never
		if letter && prev[0] < never {
			cur[0] = prev[0] + 1
		}
		least := cur[0]
		for j, b := range sr {
			d := never
			switch {
			case a == b:
				d = prev[j]
			case letter && unicode.IsLetter(b) && prev[j] < never:
				d = prev[j] + 1 // read as another letter
			}
			if letter && prev[j+1] < never {
				d = min(d, prev[j+1]+1) // a letter OCR added
			}
			if unicode.IsLetter(b) && cur[j] < never {
				d = min(d, cur[j]+1) // a letter OCR left out
			}
			cur[j+1] = d
			least = min(least, d)
		}
		if least > most {
			return false
		}
		prev, cur = cur, prev
	}
	return slices.Min(prev) <= most
}

// KeyboardTop finds an on-screen keyboard in OCR lines: at least five
// single letters in the lower half of the screen, spread across most of
// its width (a list's section index is a column of single letters too).
// It returns the keyboard's top edge, normalized.
func KeyboardTop(lines []Line) (float64, bool) {
	top, n := 1.0, 0
	left, right := 1.0, 0.0
	for _, l := range lines {
		t := []rune(strings.TrimSpace(l.Text))
		if l.Y < 0.5 || len(t) != 1 || !unicode.IsLetter(t[0]) {
			continue
		}
		n++
		top = min(top, l.Y)
		left = min(left, l.X)
		right = max(right, l.X+l.W)
	}
	if n < 5 || right-left < 0.5 {
		return 0, false
	}
	return top - 0.02, true
}

// norm folds a string for matching: lower case, letters and digits only.
func norm(s string) string {
	var b strings.Builder
	for _, r := range strings.ToLower(s) {
		if unicode.IsLetter(r) || unicode.IsDigit(r) {
			b.WriteRune(r)
		}
	}
	return b.String()
}
