package ui

import (
	"context"
	"slices"
	"testing"

	mg "github.com/egoist/mygo/ui"

	"github.com/DIYgod/pinky/internal/gateway"
	"github.com/DIYgod/pinky/internal/mcp"
	"github.com/DIYgod/pinky/ui/fakeapi"
)

// As in contract_test.go: a signature that drifts fails to compile.
var (
	_ agentRemover = (*gateway.Gateway)(nil)
	_ agentRemover = (*fakeapi.API)(nil)
)

// TestGatewayRemoveAgent removes an agent in Settings › Agents, on the real
// gateway. Its row has Remove once the person allowed it, and Pinky's own
// agent's has none. Remove asks first, and Escape, or Enter on Cancel, the
// default, keeps the agent. The alert's Remove stops its task, takes it off
// the list, and its next connection asks the person again.
func TestGatewayRemoveAgent(t *testing.T) {
	ga := newGatewayApp(t, false)
	g := ga.w.Gateway
	n := firstConnection(t, ga)
	g.SetAgentScope(mcp.BuiltinName, gateway.Scope{Mode: gateway.ScopeEverything})
	ga.page, ga.set.sec = pageSettings, secAgents
	tt := mg.NewTester(ga.view, 1280, 820)
	listed := func(name string) (gateway.AgentView, bool) {
		for _, ag := range ga.agents.list {
			if ag.Name == name {
				return ag, true
			}
		}
		return gateway.AgentView{}, false
	}
	known := func(name string) bool {
		list, err := g.Agents(context.Background())
		if err != nil {
			t.Fatal(err)
		}
		return slices.ContainsFunc(list, func(ag gateway.AgentView) bool { return ag.Name == name })
	}
	ga.waitFor(t, "Codex waiting for the person", func() bool {
		tt.Frame()
		ag, ok := listed("Codex")
		return ok && !ag.Approved
	})
	if _, ok := tt.Access("Remove Codex"); ok {
		t.Fatal("an agent whose first connection waits has Remove")
	}

	// Allowed, it connects for its task.
	ga.approveAgent(n, gateway.Scope{Mode: gateway.ScopeEverything})
	var task gateway.TaskView
	ga.waitFor(t, "Codex's task", func() bool {
		for _, tk := range ga.tasks {
			if tk.Agent == "Codex" && running(tk.State) {
				task = tk
				return true
			}
		}
		return false
	})
	ga.agents.load(ga.app)
	ga.waitFor(t, "Codex allowed", func() bool {
		tt.Frame()
		ag, ok := listed("Codex")
		_, pinky := listed(mcp.BuiltinName)
		return ok && ag.Approved && pinky
	})
	tt.Frame()
	if _, ok := tt.Access("Remove " + mcp.BuiltinName); ok {
		t.Fatal("Pinky's own agent has Remove")
	}

	// Remove asks first; Escape and Enter keep the agent.
	clickSeen(t, tt, "Remove Codex")
	if !ga.agents.rm.asking || !hasText(tt, "Remove Codex?") {
		t.Fatalf("Remove did not ask first: %q", tt.Texts())
	}
	tt.Key(0, mg.KeyEscape)
	tt.Frame()
	clickSeen(t, tt, "Remove Codex")
	tt.Key(0, mg.KeyEnter)
	tt.Frame()
	ga.sync()
	if ga.agents.rm.asking || len(ga.agents.rm.busy) > 0 || !known("Codex") {
		t.Fatalf("Escape or Enter removed the agent: %+v", ga.agents.rm)
	}

	// The alert's Remove.
	clickSeen(t, tt, "Remove Codex")
	if err := tt.Click("Remove"); err != nil {
		t.Fatalf("%v: %q", err, tt.Texts())
	}
	toasted := false
	ga.waitFor(t, "the removal", func() bool {
		toasted = toasted || slices.Contains(ga.toasts, "Removed Codex")
		tt.Frame()
		_, ok := listed("Codex")
		return toasted && !ok && len(ga.agents.rm.busy) == 0
	})
	if known("Codex") {
		t.Fatal("the gateway still lists the removed agent")
	}
	ga.agents.load(ga.app)
	ga.waitFor(t, "the list read again", func() bool {
		tt.Frame()
		_, ok := listed(mcp.BuiltinName)
		return ok
	})
	if _, ok := listed("Codex"); ok {
		t.Fatal("the removed agent came back to the list")
	}
	// Its task stopped as with Stop, and the phone is free.
	if i := slices.IndexFunc(ga.tasks, func(tk gateway.TaskView) bool { return tk.ID == task.ID }); i < 0 || ga.tasks[i].State != gateway.TaskStopped {
		t.Fatalf("its task after the removal: %+v", ga.tasks)
	}
	if d := ga.device(pixel); d.Status != gateway.DeviceIdle {
		t.Fatalf("the phone after the removal: %q", d.Status)
	}
	// Its next connection asks the person again.
	firstConnection(t, ga)
}
