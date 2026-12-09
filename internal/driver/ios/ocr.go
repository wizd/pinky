package ios

import (
	"context"

	"github.com/DIYgod/pinky/internal/driver"
	"github.com/DIYgod/pinky/internal/ocr"
	"github.com/DIYgod/pinky/internal/screen"
)

// OCR is the shared engine in internal/ocr: Vision on macOS,
// Windows.Media.Ocr on Windows. These names keep the driver's code as it
// was before the engine moved there.

type ocrLine = ocr.Line

type ocrOptions = ocr.Options

func recognizeText(img []byte, opt ocrOptions) ([]ocrLine, error) { return ocr.Recognize(img, opt) }

// readText reads the text of a picture a read took, in the phone's
// languages (tests set recognize).
func (d *Device) readText(img []byte) ([]ocrLine, error) {
	if d.recognize != nil {
		return d.recognize(img)
	}
	return recognizeText(img, ocrOptions{Languages: d.lang.Languages()})
}

// ocrWarm loads the recognizer's models for reading in a phone's languages
// in the background (ocr.Warm). It is a variable for tests.
var ocrWarm = ocr.Warm

// phoneLanguages returns what keeps the languages to read a phone's screen
// in: the phone's language, read in the background (ocr.Phone) with read,
// or none when read is nil, and the models warmed for them.
func phoneLanguages(read func(context.Context) (string, error)) *ocr.Phone {
	return ocr.NewPhone(read, func(langs []string) { ocrWarm(langs) })
}

// newLanguages returns what keeps the languages d reads its screen in: the
// phone's language, read from lockdown, which goes through usbmuxd and so
// neither wakes a resting phone nor waits for one. Its warm-ups load the
// passcode pad's languages too (warmWithPad).
func (d *Device) newLanguages() *ocr.Phone {
	return ocr.NewPhone(func(ctx context.Context) (string, error) {
		return lockdownLanguage(ctx, d.cur().base)
	}, warmWithPad)
}

// warmWithPad warms the recognizer for an iPhone's languages and for
// padLanguages, so that a look for the passcode pad in a screenshot
// (padshot.go) need not wait 13 s or more for its model to load: the pad
// is read in Chinese first whatever the phone's language. Phones in
// Chinese and English read in it already, so this loads nothing more.
func warmWithPad(langs []string) {
	ocrWarm(langs)
	ocrWarm(padLanguages)
}

// Language implements driver.LanguageReporter.
func (d *Device) Language() string { return d.lang.Language() }

// Language implements driver.LanguageReporter.
func (a *AXDevice) Language() string { return a.d.Language() }

var (
	_ driver.LanguageReporter = (*Device)(nil)
	_ driver.LanguageReporter = (*AXDevice)(nil)
)

func ocrRect(l ocrLine, w, h int) screen.Rect { return ocr.Rect(l, w, h) }

// keyboardFromOCR finds an on-screen keyboard in OCR lines (ocr.KeyboardTop).
func keyboardFromOCR(lines []ocrLine) (float64, bool) { return ocr.KeyboardTop(lines) }

// keyboardSuggestions is how far above its top row of keys, as a part of
// the screen's height, the keyboard starts: its suggestions bar lies
// there, which OCR does not tell from the app.
const keyboardSuggestions = 0.06

// noteOCRKeyboard marks the keyboard as shown on s, whose keys' top row
// OCR found at top (normalized), with its frame unless the tree gave one.
func noteOCRKeyboard(s *screen.Screen, top float64) {
	s.Keyboard = true
	if !s.KeyboardFrame.Empty() || s.Width <= 0 || s.Height <= 0 {
		return
	}
	y := max(0, int((top-keyboardSuggestions)*float64(s.Height)))
	s.KeyboardFrame = screen.Rect{Y: y, W: s.Width, H: s.Height - y}
}

// ocrExtras returns the OCR lines no element already shows, as OCR
// elements (ocr.Extras).
func ocrExtras(els []screen.Element, lines []ocrLine, w, h int) []screen.Element {
	return ocr.Extras(els, lines, w, h)
}
