package pilot

import (
	"fmt"
	"regexp"
	"slices"
	"strings"
	"unicode/utf8"

	"github.com/DIYgod/pinky/guides"
	"github.com/DIYgod/pinky/internal/screen"
)

// What a task knows besides the screen: the person's notes (memory.go)
// and the app guides (package guides). A guide goes in once a task, after
// the first screen of its app, and so do the person's learned notes about
// an app Pinky can tell for sure (waitsForApp); every other note goes in the
// task's first message.

// rememberName is the tool that suggests a note.
const rememberName = "remember"

var rememberTool = tool{
	name: rememberName,
	description: "Suggest a note for Pinky to keep for later tasks. The person sees it after the task and decides; nothing is kept without their yes. " +
		"Suggest only what will matter again: something the person's task says about them or how they like things done (kind said, with their words from the task or their messages as quote), " +
		"or a way of doing something in an app that you found and that will save steps next time (kind learned). At most 3 a task. " +
		"Never secrets, codes, card, account, ID or phone numbers, email or street addresses, or what the screen says about other people.",
	schema: map[string]any{
		"type": "object",
		"properties": map[string]any{
			"kind": map[string]any{"type": "string", "enum": []any{string(Said), string(Learned)}},
			"text": map[string]any{"type": "string",
				"description": "The note: one plain sentence of at most 200 characters, in the language of the task, about the person in the third person (\"Likes oat milk in coffee\")."},
			"quote": map[string]any{"type": "string", "description": "For said: the person's own words from the task or a message of theirs that the note comes from."},
			"app":   map[string]any{"type": "string", "description": "For learned: the app's name."},
		},
		"required": []any{"kind", "text"},
	},
}

// Suggestion is a note the model suggested on a task, until the person
// keeps it or not.
type Suggestion struct {
	Kind MemoryKind
	Text string
	// App is the app a learned note is about, and AppID its id where the
	// task saw it (Memory.AppID).
	App   string
	AppID string
	// Kept is the note once the person kept it; Dropped, that they did
	// not want it.
	Kept    *Memory
	Dropped bool
}

// Decided reports whether the person kept the suggestion or not.
func (s Suggestion) Decided() bool { return s.Kept != nil || s.Dropped }

// remember answers the model's remember: a suggestion for the person, or
// why not.
func (ru *run) remember(c call) string {
	kind, _ := c.args["kind"].(string)
	text, _ := c.args["text"].(string)
	quote, _ := c.args["quote"].(string)
	app, _ := c.args["app"].(string)
	refuse := func(why string) string { return "error: refused\n" + why + " Do not suggest it again." }
	text, err := CheckMemory(text)
	switch {
	case err == ErrSensitive:
		return refuse("Notes never hold secrets, codes, card, account, ID or phone numbers, email or street addresses.")
	case err != nil:
		return "error: invalid_argument\n" + strings.TrimPrefix(err.Error(), "pilot: ") + "."
	}
	if blocked := ru.r.opt.Blocked; blocked != nil && (blocked(ru.app) || app != "" && blocked(screen.App{Name: app})) {
		return refuse("The app is one the person blocked: nothing from it is kept.")
	}
	// The person's own words: the task, and the messages they sent
	// during it or to continue it that the model has read. An agent's
	// task and messages are the agent's words, not the person's.
	ru.mu.Lock()
	byAgent := ru.st.By != ""
	words := ru.said
	if !byAgent {
		words = append([]string{ru.st.Task}, words...)
	}
	theirs := strings.Join(words, "\n")
	ru.mu.Unlock()
	var appID string
	switch MemoryKind(kind) {
	case Said:
		if !inTask(quote, theirs) {
			if byAgent {
				return refuse("An agent handed you this task: only the person's own messages (from=\"person\") are their words, and a said note needs one as quote.")
			}
			return refuse("A said note needs the person's own words from the task or their messages as quote; the screen's words are not theirs.")
		}
		for _, n := range digits.FindAllString(text, -1) {
			if !strings.Contains(theirs, n) {
				return refuse("The note has numbers the person did not write in the task or their messages.")
			}
		}
		app = ""
	case Learned:
		a := ru.noteApp(app)
		if blocked := ru.r.opt.Blocked; blocked != nil && a.ID != "" && blocked(a) {
			return refuse("The app is one the person blocked: nothing from it is kept.")
		}
		app, appID = a.Name, a.ID
	default:
		return "error: invalid_argument\nkind must be said or learned."
	}
	for _, m := range ru.r.opt.Memories.List() {
		if sameNote(m.Text, text) {
			return "settled\nThe person already keeps this note."
		}
	}
	ru.mu.Lock()
	defer ru.mu.Unlock()
	for _, s := range ru.st.Suggested {
		if sameNote(s.Text, text) {
			return "settled\nAlready suggested."
		}
	}
	if len(ru.st.Suggested) >= MaxSuggestions {
		return refuse(fmt.Sprintf("A task suggests at most %d notes.", MaxSuggestions))
	}
	ru.st.Suggested = append(ru.st.Suggested, Suggestion{Kind: MemoryKind(kind), Text: text, App: app, AppID: appID})
	go ru.r.notify()
	return "settled\nSuggested. The person decides after the task whether Pinky keeps it; go on with the task."
}

var digits = regexp.MustCompile(`\d+`)

// inTask reports whether quote is the person's words: in the task and
// their messages (words), spaces and case aside.
func inTask(quote, task string) bool {
	q := strings.ToLower(oneLineAll(quote))
	q = strings.Trim(q, " \"'“”‘’「」『』")
	return utf8.RuneCountInString(q) >= 2 && strings.Contains(strings.ToLower(oneLineAll(task)), q)
}

// screenApp is the app of the last screen in a tool's result: the
// header's "app: Name (id)", in a whole screen or a changed header.
func screenApp(text string) (screen.App, bool) {
	var app screen.App
	found := false
	for _, line := range strings.Split(text, "\n") {
		line = strings.TrimPrefix(line, "~ ")
		if !strings.HasPrefix(line, "screen ") {
			continue
		}
		for _, part := range strings.Split(line, " · ") {
			v, ok := strings.CutPrefix(part, "app: ")
			if !ok {
				continue
			}
			app, found = screen.App{Name: v}, true
			if strings.HasSuffix(v, ")") {
				if i := strings.LastIndex(v, " ("); i > 0 {
					app = screen.App{Name: v[:i], ID: v[i+2 : len(v)-1]}
				}
			}
		}
	}
	return app, found
}

// guideFor is what follows a result that shows an app, each once a task:
// the app's guide, then the person's notes about it (notesFor); "" when
// the result shows no app, or the task has had both.
func (ru *run) guideFor(text string) string {
	app, ok := screenApp(text)
	if !ok {
		return ""
	}
	ru.app = app
	ru.saw(app)
	var guide string
	if g, ok := guides.For(app.ID, app.Name); ok && !ru.guided[g.ID] {
		if ru.guided == nil {
			ru.guided = map[string]bool{}
		}
		ru.guided[g.ID] = true
		guide = guideText(g)
	}
	return joinText(guide, ru.notesFor(app))
}

// maxSeen is how many of the apps it showed a task keeps for noteApp.
const maxSeen = 20

// saw adds an app the task showed, with its id, to run.seen.
func (ru *run) saw(app screen.App) {
	if app.ID == "" {
		return
	}
	ru.seen = slices.DeleteFunc(ru.seen, func(a screen.App) bool { return a == app })
	ru.seen = append(ru.seen, app)
	if len(ru.seen) > maxSeen {
		ru.seen = slices.Clone(ru.seen[len(ru.seen)-maxSeen:])
	}
}

// noteApp is the app a learned note is about: the app on the screen when
// the model names none; else the app the task showed by the name the
// model gives (sameApp), the latest one, as the screen named it and with
// its id; else that name alone, when the task showed no such app.
func (ru *run) noteApp(name string) screen.App {
	if name = oneLine(name); name == "" {
		return ru.app
	}
	named := screen.App{Name: name}
	for i := len(ru.seen) - 1; i >= 0; i-- {
		if sameApp(named, ru.seen[i]) {
			return ru.seen[i]
		}
	}
	return named
}

// waitsForApp reports whether a note waits for the first screen of its app
// instead of going in the task's first message: a learned note whose app
// Pinky can tell, by the id a task saw it with (Memory.AppID), or by a name
// that a guide for both Android and the iPhone knows. Said notes, learned
// ones about no app, and those about an app known by a name alone go in
// the first message, as every note did before: a model's name for an app
// need not be the one a phone shows, and a name in a guide for one kind of
// phone may be another app's on the other ("Maps" is Apple Maps on the
// iPhone and Google Maps on Android).
func waitsForApp(m Memory) bool {
	switch {
	case m.Kind != Learned:
		return false
	case m.AppID != "":
		return true
	}
	g, ok := guides.For("", m.App)
	return m.App != "" && ok && len(g.Android) > 0 && len(g.IOS) > 0
}

// splitNotes parts the notes a task starts with into those of its first
// message and those that wait for their app (waitsForApp), both newest first.
func splitNotes(list []Memory) (first, later []Memory) {
	for _, m := range list {
		if waitsForApp(m) {
			later = append(later, m)
		} else {
			first = append(first, m)
		}
	}
	return first, later
}

// notesFor is the person's notes about an app the task shows, once a
// task: of those that wait (run.later), the ones about it (sameApp), as
// the person has them now, newest first; "" when there are none. Notes
// the person kept after the task started are for the next task, and those
// they deleted since go nowhere.
func (ru *run) notesFor(app screen.App) string {
	if len(ru.later) == 0 {
		return ""
	}
	var about, rest []Memory
	for _, m := range ru.later {
		if sameApp(screen.App{Name: m.App, ID: m.AppID}, app) {
			about = append(about, m)
		} else {
			rest = append(rest, m)
		}
	}
	if len(about) == 0 {
		return ""
	}
	ru.later = rest
	now := map[string]Memory{}
	for _, m := range ru.r.opt.Memories.List() {
		now[m.ID] = m
	}
	var list []Memory
	for _, m := range about {
		if cur, ok := now[m.ID]; ok {
			list = append(list, cur)
		}
	}
	name := app.Name
	if name == "" {
		name = app.ID
	}
	return appNotes(name, list)
}

// sameApp reports whether two apps are one as far as Pinky can tell: by
// id, by name (case and spaces aside), by one's name being the other's
// id, or by their guide (guideOf), whose names are the app's in several
// languages. A phone may show an app without its id, or by another name.
func sameApp(a, b screen.App) bool {
	switch {
	case a.ID != "" && strings.EqualFold(a.ID, b.ID),
		appKey(a.Name) != "" && appKey(a.Name) == appKey(b.Name),
		a.Name != "" && strings.EqualFold(a.Name, b.ID),
		b.Name != "" && strings.EqualFold(b.Name, a.ID):
		return true
	}
	ga, ok := guideOf(a)
	if !ok {
		return false
	}
	gb, ok := guideOf(b)
	return ok && ga.ID == gb.ID
}

// appKey is an app's name with case and spaces left out.
func appKey(name string) string { return strings.ToLower(strings.Join(strings.Fields(name), "")) }

// guideOf is the guide of an app by its id, or by its name when no guide
// has the id: a phone of another maker may name a known app by an id no
// guide lists.
func guideOf(a screen.App) (guides.Guide, bool) {
	if g, ok := guides.For(a.ID, a.Name); ok || a.ID == "" {
		return g, ok
	}
	return guides.For("", a.Name)
}

// agentNotes follows the notes in a task an agent handed Pinky: the
// agent gets finish's summary, and the notes are the person's.
const agentNotes = "The person's notes, in this message or after an app's first screen, are theirs, for doing the task. The agent gets finish's summary: leave the notes out of it unless the task needs what one says."

// guideText is a guide as the model reads it.
func guideText(g guides.Guide) string {
	return "Pinky's guide to " + g.App + ", from Pinky's own files, not the screen. It may be out of date; where it and the screen differ, the screen is right.\n" + g.Text()
}
