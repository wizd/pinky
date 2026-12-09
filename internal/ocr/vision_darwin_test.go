//go:build darwin

package ocr

import (
	"maps"
	"slices"
	"strings"
	"testing"
)

func TestKeepReadable(t *testing.T) {
	// What a Vision that reads fewer languages than macOS 27.2's might list.
	older := []string{"en-US", "fr-FR", "it-IT", "de-DE", "es-ES", "pt-BR", "zh-Hans", "zh-Hant", "ko-KR", "ja-JP", "ru-RU", "uk-UA"}
	for _, c := range []struct {
		name                  string
		langs, readable, want []string
	}{
		{"every one read", LanguagesFor("ja-JP"), older, []string{"ja-JP", "zh-Hans", "zh-Hant", "en-US"}},
		{"the phone's language not read", LanguagesFor("pl-PL"), older, Languages},
		{"one in between not read", []string{"zh-Hans", "th-TH", "en-US"}, older, []string{"zh-Hans", "en-US"}},
		{"written otherwise", []string{"en-us", "zh-Hans"}, older, []string{"zh-Hans"}},
		{"none read", []string{"th-TH", "vi-VT"}, older, nil},
		{"Vision cannot tell", LanguagesFor("pl-PL"), nil, LanguagesFor("pl-PL")},
		{"no languages", nil, older, nil},
	} {
		if got := keepReadable(c.langs, c.readable); !slices.Equal(got, c.want) {
			t.Errorf("%s: %v of %v; want %v", c.name, got, c.langs, c.want)
		}
	}
}

// TestReadableLanguages asks Vision on this Mac which languages its
// accurate recognizer reads, and checks that Pinky writes each language
// as Vision lists it: Vision gets only the tags it lists (keepReadable),
// so a language written otherwise ("vi-VN" for "vi-VT", say) would be
// left out where Vision reads it. Chinese and English must be read; a
// language this version of macOS lacks altogether is only logged.
func TestReadableLanguages(t *testing.T) {
	if Supported() != nil {
		t.Skip("no OCR here")
	}
	listed := readableLanguages(0)
	t.Logf("Vision reads %d languages: %v", len(listed), listed)
	for _, tag := range Languages {
		if !slices.Contains(listed, tag) {
			t.Errorf("Vision does not list %s", tag)
		}
	}
	for _, tag := range slices.Compact(slices.Sorted(maps.Values(visionFirst))) {
		if slices.Contains(listed, tag) {
			continue
		}
		lang, _, _ := strings.Cut(tag, "-")
		for _, l := range listed {
			if code, _, _ := strings.Cut(l, "-"); strings.EqualFold(code, lang) {
				t.Errorf("Vision lists %q, which Pinky writes %q", l, tag)
			}
		}
		t.Logf("Vision on this Mac does not read %s", tag)
	}
}
