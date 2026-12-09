package gateway

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/DIYgod/pinky/internal/approval"
)

// handoffSteps returns the phone_handoff steps of the tasks, current and
// ended.
func handoffSteps(g *Gateway) []StepView {
	var out []StepView
	for _, task := range g.Tasks() {
		for _, st := range task.Steps {
			if st.Tool == "phone_handoff" {
				out = append(out, st)
			}
		}
	}
	return out
}

// handoffStatus checks the status of the one phone_handoff step, in the
// task and in history.
func handoffStatus(t *testing.T, g *Gateway, want Status) {
	t.Helper()
	steps := handoffSteps(g)
	if len(steps) != 1 || steps[0].Status != string(want) {
		t.Fatalf("handoff steps %+v, want one %s", steps, want)
	}
	if g.store == nil {
		return
	}
	g.rec.flush()
	stored, err := g.store.Steps(context.Background(), g.Tasks()[0].ID)
	if err != nil {
		t.Fatal(err)
	}
	for _, st := range stored {
		if st.Index == steps[0].Index && st.Status != string(want) {
			t.Fatalf("history has the step as %s, want %s", st.Status, want)
		}
	}
}

// forgotten waits until the approval center no longer keeps the answer to
// approval id for a call (approval.Options.Keep).
func forgotten(t *testing.T, g *Gateway, id string) {
	t.Helper()
	waitUntil(t, "the answer to expire", func() bool {
		_, err := g.approvals.Get(id)
		return errors.Is(err, approval.ErrExpired)
	})
}

// An agent that ends its turn, as one in a chat does, comes back for the
// person's answer to its handoff only when they tell it, often after the
// approval center forgot the answer (approval.Options.Keep). The step shows
// the answer as soon as the person gives it, and the late call gets it: the
// note and the screen, with the handoff's approval_id or without one, and
// from a newer session of an agent whose sessions resume.
func TestHandBackWhileTheAgentIsAway(t *testing.T) {
	ctx := context.Background()
	const reason = "Please sign in to Dinely"
	away := func(t *testing.T, a AgentInfo) (*Gateway, *Session, *Result) {
		g, _ := newTestGateway(t, func(o *Options) {
			o.ApprovalTimeout = 200 * time.Millisecond // an answer is kept as long
			o.MaxBlock = 50 * time.Millisecond
			o.DataDir = t.TempDir()
		})
		s := g.OpenSession(a)
		t.Cleanup(s.CloseNow)
		mustStatus(t, s.Connect(ctx, ConnectRequest{Task: "Lunch"}), StatusSettled)
		first := s.Handoff(ctx, HandoffRequest{Reason: reason})
		mustStatus(t, first, StatusPending)
		return g, s, first
	}

	t.Run("pending", func(t *testing.T) {
		_, _, first := away(t, agent)
		for _, want := range []string{
			fmt.Sprintf("Still waiting for the person to hand control back (%s). Nothing was done yet. Repeat the same call with approval_id %q: it returns as soon as they do;",
				reason, first.ApprovalID),
			"If you must end your turn instead, ask them to tell you once they have handed it back in Pinky, then repeat the call with that approval_id.",
		} {
			if !strings.Contains(first.Message, want) {
				t.Fatalf("pending message %q lacks %q", first.Message, want)
			}
		}
	})

	t.Run("with approval_id", func(t *testing.T) {
		g, s, first := away(t, agent)
		if err := g.HandBack("pixel", "signed in"); err != nil {
			t.Fatal(err)
		}
		handoffStatus(t, g, StatusSettled) // at once, before any call
		forgotten(t, g, first.ApprovalID)
		handoffStatus(t, g, StatusSettled) // not "expired"
		res := s.Handoff(ctx, HandoffRequest{Call: Call{ApprovalID: first.ApprovalID}, Reason: reason})
		mustStatus(t, res, StatusSettled)
		if res.Note != "signed in" || res.Screen == nil || !res.Full || res.Message != "The person handed control back." {
			t.Fatalf("late call: %+v", res)
		}
		if n := g.Needs(); len(n) != 0 {
			t.Fatalf("asked again: %+v", n)
		}
		handoffStatus(t, g, StatusSettled)
		g.rec.flush()
		aps, err := g.store.Approvals(ctx, g.Tasks()[0].ID)
		if err != nil {
			t.Fatal(err)
		}
		if len(aps) != 1 || aps[0].Kind != "handoff" || aps[0].Decision != "allow_once" || aps[0].Note != "signed in" ||
			aps[0].StepIndex != handoffSteps(g)[0].Index {
			t.Fatalf("recorded %+v", aps)
		}
		// The answer goes to one call: the next handoff asks the person.
		next := s.Handoff(ctx, HandoffRequest{Reason: "Please confirm the address"})
		mustStatus(t, next, StatusPending)
		if next.ApprovalID == first.ApprovalID {
			t.Fatalf("the next handoff reused %s", first.ApprovalID)
		}
	})

	t.Run("without approval_id", func(t *testing.T) {
		g, s, first := away(t, agent)
		if err := g.HandBack("pixel", "signed in"); err != nil {
			t.Fatal(err)
		}
		forgotten(t, g, first.ApprovalID)
		res := s.Handoff(ctx, HandoffRequest{Reason: reason})
		mustStatus(t, res, StatusSettled)
		if res.Note != "signed in" || res.Screen == nil {
			t.Fatalf("late call: %+v", res)
		}
		if n := g.Needs(); len(n) != 0 {
			t.Fatalf("asked again: %+v", n)
		}
	})

	t.Run("from a newer session", func(t *testing.T) {
		// A client that opens an MCP session for every call: the lease is
		// kept for the agent's next session (resume.go), whose call carries
		// an approval_id the center forgot for the session before.
		g, s, first := away(t, grok)
		s.Close()
		if err := g.HandBack("pixel", "signed in"); err != nil {
			t.Fatal(err)
		}
		forgotten(t, g, first.ApprovalID)
		res := call(t, g, grok).Handoff(ctx, HandoffRequest{Call: Call{ApprovalID: first.ApprovalID}, Reason: reason})
		mustStatus(t, res, StatusSettled)
		if res.Note != "signed in" || res.Screen == nil {
			t.Fatalf("late call: %+v", res)
		}
	})

	t.Run("declined", func(t *testing.T) {
		g, s, first := away(t, agent)
		if err := g.Decide(first.ApprovalID, Deny, "not now"); err != nil {
			t.Fatal(err)
		}
		handoffStatus(t, g, StatusDenied)
		forgotten(t, g, first.ApprovalID)
		res := s.Handoff(ctx, HandoffRequest{Call: Call{ApprovalID: first.ApprovalID}, Reason: reason})
		mustStatus(t, res, StatusDenied)
		if res.Note != "not now" || res.Message != "The person declined the handoff." {
			t.Fatalf("late call: %+v", res)
		}
		handoffStatus(t, g, StatusDenied)
	})

	t.Run("then stopped", func(t *testing.T) {
		// The task ends before the agent comes back: the step keeps the
		// hand-back.
		g, _, _ := away(t, agent)
		if err := g.HandBack("pixel", "signed in"); err != nil {
			t.Fatal(err)
		}
		if err := g.Stop("pixel"); err != nil {
			t.Fatal(err)
		}
		handoffStatus(t, g, StatusSettled)
	})

	t.Run("then acted", func(t *testing.T) {
		// An agent that went on without the answer does not get it later.
		g, s, first := away(t, agent)
		if err := g.HandBack("pixel", "signed in"); err != nil {
			t.Fatal(err)
		}
		forgotten(t, g, first.ApprovalID)
		mustStatus(t, s.Act(ctx, Call{}, Action{Tool: "launch", App: "Dinely"}), StatusSettled)
		res := s.Handoff(ctx, HandoffRequest{Reason: reason})
		mustStatus(t, res, StatusPending)
		if res.ApprovalID == first.ApprovalID {
			t.Fatalf("the old handoff came back: %+v", res)
		}
	})
}

// A lease waits as long as its handoff does, past the idle timeout, and
// the agent has the idle timeout again from the person's answer. After
// that, a late call is told to connect again, and the step still shows the
// hand-back.
func TestHandoffKeepsTheLease(t *testing.T) {
	ctx := context.Background()
	const idle = 300 * time.Millisecond
	g, _ := newTestGateway(t, func(o *Options) {
		o.IdleTimeout = idle
		o.ApprovalTimeout = 200 * time.Millisecond // an answer is kept as long
		o.MaxBlock = 50 * time.Millisecond
	})
	s, _ := connect(t, g, "Lunch")
	const reason = "Please sign in to Dinely"
	first := s.Handoff(ctx, HandoffRequest{Reason: reason})
	mustStatus(t, first, StatusPending)
	time.Sleep(3 * idle) // expireIdle runs every idle/20
	if n := g.Needs(); len(n) != 1 || n[0].ID != first.ApprovalID {
		t.Fatalf("the handoff went with an idle lease: %+v", n)
	}
	if err := g.HandBack("pixel", "signed in"); err != nil {
		t.Fatal(err)
	}
	res := s.Handoff(ctx, HandoffRequest{Call: Call{ApprovalID: first.ApprovalID}, Reason: reason})
	mustStatus(t, res, StatusSettled)
	if res.Note != "signed in" {
		t.Fatalf("handed back: %+v", res)
	}

	second := s.Handoff(ctx, HandoffRequest{Reason: reason})
	mustStatus(t, second, StatusPending)
	if err := g.HandBack("pixel", "done"); err != nil {
		t.Fatal(err)
	}
	waitUntil(t, "the lease to idle out", func() bool { return g.Devices()[0].TaskID == "" })
	res = s.Handoff(ctx, HandoffRequest{Call: Call{ApprovalID: second.ApprovalID}, Reason: reason})
	if res.Error != ErrInvalidArgument || !strings.Contains(res.Message, "call phone_connect first") {
		t.Fatalf("after the lease idled out: %+v", res)
	}
	steps := handoffSteps(g)
	if len(steps) != 2 || steps[0].Status != string(StatusSettled) || steps[1].Status != string(StatusSettled) {
		t.Fatalf("handoff steps %+v", steps)
	}
}

// The lease a closed session keeps for the agent's next one (resume.go)
// waits for its handoff as an open session's lease does: while the person
// has it, past the grace, and for the idle time from their answer, for a
// client that closes its session when the agent ends its turn.
func TestKeptLeaseWaitsForHandoff(t *testing.T) {
	ctx := context.Background()
	const grace = 100 * time.Millisecond
	const idle = 2 * time.Second
	g, _ := newTestGateway(t, func(o *Options) {
		o.ResumeGrace = grace
		o.IdleTimeout = idle
		o.ApprovalTimeout = 50 * time.Millisecond // an answer is kept as long
		o.MaxBlock = 50 * time.Millisecond
	})
	first := call(t, g, grok)
	mustStatus(t, first.Connect(ctx, ConnectRequest{Task: "Lunch"}), StatusSettled)
	const reason = "Please sign in to Dinely"
	h := first.Handoff(ctx, HandoffRequest{Reason: reason})
	mustStatus(t, h, StatusPending)
	first.Close()
	time.Sleep(5 * grace)
	if n := g.Needs(); len(n) != 1 || n[0].ID != h.ApprovalID {
		t.Fatalf("the handoff went with the closed session's grace: %+v", n)
	}
	if err := g.HandBack("pixel", "signed in"); err != nil {
		t.Fatal(err)
	}
	time.Sleep(5 * grace) // past the grace and the kept answer, within the idle time
	second := call(t, g, grok)
	res := second.Handoff(ctx, HandoffRequest{Call: Call{ApprovalID: h.ApprovalID}, Reason: reason})
	mustStatus(t, res, StatusSettled)
	if res.Note != "signed in" || res.Screen == nil {
		t.Fatalf("late call from the next session: %+v", res)
	}

	// With no call after the answer, the kept lease ends once the idle
	// time from the answer is over.
	const again = "Please confirm the address"
	h = second.Handoff(ctx, HandoffRequest{Reason: again})
	mustStatus(t, h, StatusPending)
	second.Close()
	answered := time.Now()
	if err := g.HandBack("pixel", "done"); err != nil {
		t.Fatal(err)
	}
	waitUntil(t, "the kept lease to end", func() bool { return g.Devices()[0].TaskID == "" })
	if waited := time.Since(answered); waited < idle {
		t.Fatalf("the kept lease ended %s after the answer, within the idle time", waited)
	}
	res = call(t, g, grok).Handoff(ctx, HandoffRequest{Call: Call{ApprovalID: h.ApprovalID}, Reason: again})
	if res.Error != ErrInvalidArgument || !strings.Contains(res.Message, "call phone_connect first") {
		t.Fatalf("after the kept lease ended: %+v", res)
	}
	steps := handoffSteps(g)
	if len(steps) != 2 || steps[0].Status != string(StatusSettled) || steps[1].Status != string(StatusSettled) {
		t.Fatalf("handoff steps %+v", steps)
	}
}
