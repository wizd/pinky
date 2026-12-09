package mcp

import (
	"context"
	"encoding/json"
	"strings"
	"testing"
)

// phone_batch's steps can decide by the screen (GitHub issue #277): the
// schema offers what they take, a skipped step says so on its status line,
// and a find that matches nothing stops the batch with an error.
func TestBatchStepsDecideByScreen(t *testing.T) {
	h := newHarness(t)
	c := h.connect(t, "claude-code")
	tools, err := c.cs.ListTools(context.Background(), nil)
	if err != nil {
		t.Fatal(err)
	}
	for _, tool := range tools.Tools {
		if tool.Name != "phone_batch" {
			continue
		}
		schema, _ := json.Marshal(tool.InputSchema)
		for _, s := range []string{`"wait_for"`, `"find"`, `"role"`, `"switch"`, `"if_shown"`, `"if_not_shown"`, `"if_on"`,
			`"if_off"`, `"until"`, `"max_swipes"`, `"maximum":30`, `"any"`, `"gone"`, `"area"`, `"timeout_ms"`, `"maximum":45000`} {
			if !strings.Contains(string(schema), s) {
				t.Fatalf("phone_batch schema misses %s: %s", s, schema)
			}
		}
	}

	c.call(t, "phone_connect", map[string]any{"task": "Wi-Fi"})
	text, isErr := c.call(t, "phone_batch", map[string]any{"steps": []any{
		map[string]any{"tool": "launch", "app": "Settings"},
		map[string]any{"tool": "tap", "find": "Wi-Fi", "if_off": "Wi-Fi"}, // it is on
		map[string]any{"tool": "wait_for", "text": "About phone", "timeout_ms": 1000},
		map[string]any{"tool": "swipe", "direction": "up", "until": "Bluetooth", "max_swipes": 5},
	}})
	if isErr || !strings.HasPrefix(text, "settled") || !strings.Contains(text, "step 2: settled · skipped · ") ||
		!strings.Contains(text, "Skipped: the switch [") || !strings.Contains(text, "step 4: settled · ") ||
		strings.Count(text, "matched: true") != 2 {
		t.Fatalf("batch:\n%s", text)
	}
	for _, in := range h.dev.Inputs() {
		if in.Kind == "tap" || in.Kind == "swipe" {
			t.Fatalf("inputs: %+v", h.dev.Inputs())
		}
	}

	text, isErr = c.call(t, "phone_batch", map[string]any{"steps": []any{
		map[string]any{"tool": "tap", "find": "Airplane mode", "role": "switch"},
		map[string]any{"tool": "key", "key": "home"},
	}})
	if !isErr || !strings.HasPrefix(text, "error: not_found") || !strings.Contains(text, "Stopped at step 1 of 2.") ||
		!strings.Contains(text, "No element labelled “Airplane mode” with role switch is on the screen.") {
		t.Fatalf("batch:\n%s", text)
	}
	if text, isErr = c.call(t, "phone_batch", map[string]any{"steps": []any{
		map[string]any{"tool": "tap", "find": "  "},
	}}); !isErr || !strings.Contains(text, "step 1: find, until and the conditions need a text that is not blank.") {
		t.Fatalf("blank find:\n%s", text)
	}
}
