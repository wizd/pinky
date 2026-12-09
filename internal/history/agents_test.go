package history

import (
	"context"
	"testing"
	"time"
)

func TestDeleteAgent(t *testing.T) {
	ctx := context.Background()
	dir := t.TempDir()
	s, err := Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	now := time.Now().Truncate(time.Millisecond)
	for _, name := range []string{"Claude Code", "Codex (remote)"} {
		if err := s.SaveAgent(ctx, Agent{Name: name, Scope: "watch_only", CreatedAt: now, ApprovedAt: now}); err != nil {
			t.Fatal(err)
		}
	}
	if err := s.SaveSession(ctx, Session{ID: "s1", Agent: "Codex (remote)", Started: now}); err != nil {
		t.Fatal(err)
	}
	if err := s.SaveTask(ctx, Task{ID: "t1", SessionID: "s1", DeviceID: "d1", Agent: "Codex (remote)",
		Title: "Check the weather", State: "done", Started: now}); err != nil {
		t.Fatal(err)
	}

	if err := s.DeleteAgent(ctx, "Codex (remote)"); err != nil {
		t.Fatal(err)
	}
	if _, ok, err := s.Agent(ctx, "Codex (remote)"); err != nil || ok {
		t.Fatalf("deleted agent still found: %v %v", ok, err)
	}
	// Deleting it again, or an agent never seen, does nothing.
	for _, name := range []string{"Codex (remote)", "nobody"} {
		if err := s.DeleteAgent(ctx, name); err != nil {
			t.Fatalf("delete %q: %v", name, err)
		}
	}
	// The other agent and the deleted one's history stay.
	if a, ok, err := s.Agent(ctx, "Claude Code"); err != nil || !ok || a.Scope != "watch_only" {
		t.Fatalf("other agent: %+v %v %v", a, ok, err)
	}
	if _, ok, err := s.Task(ctx, "t1"); err != nil || !ok {
		t.Fatalf("the removed agent's task went too: %v %v", ok, err)
	}

	// The deletion lasts.
	if err := s.Close(); err != nil {
		t.Fatal(err)
	}
	s, err = Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	agents, err := s.Agents(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if len(agents) != 1 || agents[0].Name != "Claude Code" {
		t.Fatalf("agents after reopening: %+v", agents)
	}
	// It can come back: a new first connection saves a new row.
	if err := s.SaveAgent(ctx, Agent{Name: "Codex (remote)", Scope: "read_only", CreatedAt: now}); err != nil {
		t.Fatal(err)
	}
	if a, ok, err := s.Agent(ctx, "Codex (remote)"); err != nil || !ok || !a.ApprovedAt.IsZero() {
		t.Fatalf("agent saved again: %+v %v %v", a, ok, err)
	}
}
