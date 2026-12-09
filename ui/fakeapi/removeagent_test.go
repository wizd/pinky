package fakeapi

import (
	"context"
	"errors"
	"testing"

	"github.com/DIYgod/pinky/internal/gateway"
)

// RemoveAgent forgets the agent and stops its task, waiting for the person
// on a payment, as the gateway's does; an agent the fake does not list is
// gateway.ErrUnknownAgent.
func TestRemoveAgent(t *testing.T) {
	a := New(Options{Scenario: OnePhone, Speed: 50})
	defer a.Close()
	ctx := context.Background()
	waitFor(t, "the payment approval", func() bool { _, ok := approval(a); return ok })
	if err := a.RemoveAgent(ctx, agentName); err != nil {
		t.Fatal(err)
	}
	if ts := a.Tasks(); len(ts) != 1 || ts[0].State != gateway.TaskStopped {
		t.Fatalf("tasks after the removal: %+v", ts)
	}
	if n, ok := approval(a); ok {
		t.Fatalf("the approval outlived the removal: %+v", n)
	}
	if d := a.Devices()[0]; d.Status != gateway.DeviceIdle {
		t.Fatalf("device after the removal: %q", d.Status)
	}
	list, err := a.Agents(ctx)
	if err != nil {
		t.Fatal(err)
	}
	for _, ag := range list {
		if ag.Name == agentName {
			t.Fatalf("removed agent listed: %+v", ag)
		}
	}
	for _, name := range []string{agentName, "Nobody"} {
		if err := a.RemoveAgent(ctx, name); !errors.Is(err, gateway.ErrUnknownAgent) {
			t.Fatalf("RemoveAgent(%q) = %v, want ErrUnknownAgent", name, err)
		}
	}
}
