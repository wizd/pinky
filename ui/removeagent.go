package ui

import (
	"context"
	"errors"
	"slices"
	"time"

	mg "github.com/egoist/mygo/ui"

	"github.com/DIYgod/pinky/cmd/pinky/locales"
	"github.com/DIYgod/pinky/internal/gateway"
	"github.com/DIYgod/pinky/internal/mcp"
)

// Removing an agent: Remove on the row of an agent the person allowed, in
// Settings › Agents' Connected agents. An alert says what goes; the client
// then asks the gateway to remove the agent (internal/gateway/
// removeagent.go), which forgets what the person allowed it, stops what it
// does on the phones and asks the person again at its next connection, and
// reads the list again. An agent whose first connection waits for the
// person has no Remove, as it has no Change: its card refuses it. Nor has
// Pinky's own agent, which the person starts and which is never asked
// about.

// agentRemover is the gateway's RemoveAgent.
type agentRemover interface {
	RemoveAgent(ctx context.Context, name string) error
}

// agentRemoval is Remove's state: the agent the alert asks about, and the
// agents being removed.
type agentRemoval struct {
	asking bool
	name   string
	busy   map[string]bool
}

// removeAgentButton is Remove on the row of an agent the person allowed.
func (a *app) removeAgentButton(c *mg.Context, name string) {
	if _, ok := a.api.(agentRemover); !ok || name == mcp.BuiltinName {
		return
	}
	rm := &a.agents.rm
	busy := rm.busy[name]
	if button(c.Key("remove-agent-"+name), locales.SettingsAgentsRemove(), btnOpt{small: true}).
		Label(locales.SettingsAgentsRemoveLabel(name)).Disabled(busy).Clicked() && !busy {
		rm.asking, rm.name = true, name
	}
}

// removeAgentDialog asks before removing the agent whose Remove was
// clicked. Cancel is the default: Remove is destructive.
func (a *app) removeAgentDialog(c *mg.Context) {
	rm := &a.agents.rm
	if !rm.asking {
		return
	}
	name := rm.name
	if mg.AlertDialogWith(c.Key("remove-agent"), &rm.asking, locales.SettingsAgentsRemoveTitle(name),
		locales.SettingsAgentsRemoveMessage(name),
		mg.AlertButton{Label: locales.SettingsCancel()},
		mg.AlertButton{Label: locales.SettingsAgentsRemove(), Destructive: true}) == 1 {
		a.removeAgent(name)
	}
}

// removeAgent removes an agent, then reads the list again. An agent the
// gateway no longer knows went meanwhile, which is what the person wanted.
func (a *app) removeAgent(name string) {
	r, ok := a.api.(agentRemover)
	st := &a.agents
	if !ok || st.rm.busy[name] {
		return
	}
	if st.rm.busy == nil {
		st.rm.busy = map[string]bool{}
	}
	st.rm.busy[name] = true
	go func() {
		ctx, cancel := context.WithTimeout(a.ctx, 30*time.Second)
		defer cancel()
		err := r.RemoveAgent(ctx, name)
		if errors.Is(err, gateway.ErrUnknownAgent) {
			err = nil
		}
		a.post(func() {
			delete(st.rm.busy, name)
			if err != nil {
				logf("pinky: remove agent %s: %v", name, err)
				a.toasts = append(a.toasts, locales.SettingsAgentsRemoveFailed(name, err.Error()))
				return
			}
			// It leaves the list at once, and what was being chosen for
			// it goes: should it come back, it starts afresh.
			st.list = slices.DeleteFunc(st.list, func(ag gateway.AgentView) bool { return ag.Name == name })
			if st.editing == name {
				st.editing = ""
			}
			st.forget(name)
			a.toasts = append(a.toasts, locales.SettingsAgentsRemoveDone(name))
			st.load(a)
		})
	}()
}
