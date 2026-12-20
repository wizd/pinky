package gateway

import (
	"context"
	"errors"
	"strings"
	"testing"
)

// A read that fails after the person hands back still tells the agent the
// handoff ended, with the person's note: the handoff is closed, and no later
// call can return them.
func TestHandBackWhenTheReadFails(t *testing.T) {
	s, dev, _ := failGateway(t)
	g := s.g
	res := make(chan *Result, 1)
	go func() { res <- s.Handoff(context.Background(), HandoffRequest{Reason: "Please sign in"}) }()
	waitNeedKind(t, g, NeedHandoff)
	dev.mu.Lock()
	dev.readErr = errors.New("uiautomator dump: null root node returned by UiTestAutomationBridge")
	dev.mu.Unlock()
	if err := g.HandBack(dev.Info().ID, "signed in"); err != nil {
		t.Fatal(err)
	}
	r := <-res
	if r.Note != "signed in" || !strings.Contains(r.Message, "The person handed control back") ||
		!strings.Contains(r.Message, "null root node") {
		t.Fatalf("handed back, then the read failed: %+v", r)
	}
}
