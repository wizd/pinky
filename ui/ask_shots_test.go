package ui

import (
	"fmt"
	"image/png"
	"os"
	"path/filepath"
	"testing"
	"time"

	mg "github.com/egoist/mygo/ui"

	"github.com/DIYgod/pinky/internal/pilot"
)

// TestAskScreenshots writes Ask Pinky's box (before a key is saved, ready,
// working, ended, and ended with passages of the reply quoted) and its part
// of Settings › Agents, in each language and theme, to the folder
// PINKY_SCREENSHOTS names. The model is the fake one of ask_test.go.
func TestAskScreenshots(t *testing.T) {
	dir := os.Getenv("PINKY_SCREENSHOTS")
	if dir == "" {
		t.Skip("set PINKY_SCREENSHOTS to a folder to write the screenshots")
	}
	shot := func(tt *mg.Tester, name string) {
		f, err := os.Create(filepath.Join(dir, name))
		if err != nil {
			t.Fatal(err)
		}
		defer f.Close()
		if err := png.Encode(f, tt.Image()); err != nil {
			t.Fatal(err)
		}
	}
	// What the model would say, in the language it was asked in, and a
	// longer reply, for quotes.
	tasks := map[string][3]string{
		"en": {"Check the battery level", "The battery is at 82% and charging.",
			"At this rate it is full in about 40 minutes. Low Power Mode is off, and Optimized Battery Charging holds the battery at 80% overnight, so it may stop there before morning."},
		"zh": {"看看电量还剩多少", "电量还剩 82%，正在充电。",
			"照这个速度，大约 40 分钟能充满。低电量模式已关闭，优化电池充电会在夜里把电量停在 80%，所以早上之前可能会停在那里。"},
		"ja": {"バッテリー残量を確認して", "バッテリー残量は 82% で、充電中です。",
			"このペースだと約 40 分で満充電になります。低電力モードはオフで、バッテリー充電の最適化により夜間は 80% で止まるため、朝までそこで止まることがあります。"},
	}
	for _, lang := range testLanguages() {
		for _, dark := range []bool{false, true} {
			theme := "light"
			if dark {
				theme = "dark"
			}
			name := func(what string) string { return "ask-" + what + "-" + theme + "-" + langShort(lang) + ".png" }
			setUp := func(tt *mg.Tester) {
				tt.SetScale(2)
				tt.SetDark(dark)
				inLanguage(t, lang, tt)
			}

			// Before an API key is saved.
			ta, _, tt := newAskApp(t, true, false)
			setUp(tt)
			ta.frameUntil(t, tt, "the keychain", func() bool { _, known := ta.askReady(); return known })
			shot(tt, name("setup"))

			ta, fp, tt := newAskApp(t, true, true)
			setUp(tt)
			ta.frameUntil(t, tt, "the key", func() bool { ready, _ := ta.askReady(); return ready })
			shot(tt, name("ready"))

			id := ta.devices[0].Info.ID
			words := tasks[langShort(lang)]
			now := time.Now()
			fp.mu.Lock()
			fp.status[id] = pilot.Status{Device: id, Task: words[0], Config: ta.settings.PilotConfig(),
				Started: now.Add(-2 * time.Minute), Steps: 12, Cost: 0.18, Priced: true}
			fp.mu.Unlock()
			tt.Frame()
			shot(tt, name("working"))

			fp.mu.Lock()
			s := fp.status[id]
			s.Ended, s.End, s.Summary = now, pilot.Done, words[1]
			fp.status[id] = s
			fp.mu.Unlock()
			tt.Frame()
			shot(tt, name("ended"))

			// Ended, with two passages of a longer reply quoted for
			// Continue, in the default window and the narrowest.
			fp.mu.Lock()
			s.Summary, s.Continuable = words[1]+" "+words[2], true
			fp.status[id] = s
			fp.mu.Unlock()
			ta.addQuote(s, words[1])
			ta.addQuote(s, words[2])
			for _, w := range []int{1280, 960} {
				tt.SetSize(w, 820)
				tt.Frame()
				tt.Frame()
				shot(tt, name(fmt.Sprintf("quoted-%d", w)))
			}
			tt.SetSize(1280, 820)

			// Its part of Settings › Agents, in a window tall enough to show
			// all of it.
			tall := mg.NewTester(ta.view, 1280, 1500)
			setUp(tall)
			ta.openAskSettings()
			tall.Frame()
			tall.Frame()
			shot(tall, name("settings"))
			ta.ask.editing = askEditKey
			tall.Frame()
			tall.Frame()
			shot(tall, name("settings-key"))
		}
	}
}
