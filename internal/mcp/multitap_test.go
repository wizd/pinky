package mcp

import (
	"context"
	"encoding/json"
	"strings"
	"testing"
)

// phone_tap's count double- or triple-taps (GitHub issue #374): the phone
// gets one tap input with the count, and a count outside 1 to 3, with a long
// press or on another tool does nothing.
func TestPhoneTapCount(t *testing.T) {
	h := newHarness(t)
	c := h.connect(t, "claude-code")
	tools, err := c.cs.ListTools(context.Background(), nil)
	if err != nil {
		t.Fatal(err)
	}
	for _, tool := range tools.Tools {
		if tool.Name != "phone_tap" && tool.Name != "phone_batch" {
			continue
		}
		schema, _ := json.Marshal(tool.InputSchema)
		if !strings.Contains(string(schema), `"count":{`) || !strings.Contains(string(schema), `"maximum":3`) {
			t.Fatalf("%s schema misses count: %s", tool.Name, schema)
		}
	}

	text, _ := c.call(t, "phone_connect", map[string]any{"task": "Zoom in"})
	refOf(t, text, "Calculator")
	inputs := func() int { return len(h.dev.Inputs()) }
	n := inputs()
	for _, args := range []map[string]any{
		{"x": 540, "y": 1200, "count": 0},
		{"x": 540, "y": 1200, "count": 4},
		{"x": 540, "y": 1200, "count": -1},
		{"x": 540, "y": 1200, "count": 2, "long_press": true},
	} {
		// The schema's bounds refuse most of these before phone_tap sees them.
		text, isErr := c.call(t, "phone_tap", args)
		if !isErr || !strings.Contains(text, "count") {
			t.Fatalf("%v:\n%s", args, text)
		}
	}
	text, isErr := c.call(t, "phone_batch", map[string]any{"steps": []any{
		map[string]any{"tool": "swipe", "direction": "up", "count": 2},
	}})
	if !isErr || !strings.Contains(text, "invalid_argument") {
		t.Fatalf("batch swipe with a count:\n%s", text)
	}
	if inputs() != n {
		t.Fatalf("inputs after refused calls: %+v", h.dev.Inputs()[n:])
	}

	text, isErr = c.call(t, "phone_tap", map[string]any{"x": 540, "y": 1200, "count": 2})
	if isErr || !strings.HasPrefix(text, "settled") {
		t.Fatalf("double tap:\n%s", text)
	}
	in := h.dev.Inputs()[n:]
	if len(in) != 1 || in[0].Kind != "tap" || in[0].Count != 2 {
		t.Fatalf("inputs %+v", in)
	}
	n = inputs()
	text, isErr = c.call(t, "phone_batch", map[string]any{"steps": []any{
		map[string]any{"tool": "key", "key": "home"},
		map[string]any{"tool": "tap", "find": "Calculator", "count": 3},
	}})
	if isErr || !strings.HasPrefix(text, "settled") {
		t.Fatalf("batch triple tap:\n%s", text)
	}
	if in := h.dev.Inputs()[n:]; len(in) != 2 || in[1].Kind != "tap" || in[1].Count != 3 {
		t.Fatalf("batch inputs %+v", in)
	}
}
