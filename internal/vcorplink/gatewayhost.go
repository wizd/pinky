package vcorplink

import (
	"context"
	"fmt"
	"strings"
	"time"

	"github.com/DIYgod/pinky/internal/approval"
	"github.com/DIYgod/pinky/internal/desktop"
	"github.com/DIYgod/pinky/internal/driver"
	"github.com/DIYgod/pinky/internal/gateway"
	"github.com/DIYgod/pinky/internal/mcp"
	sdk "github.com/modelcontextprotocol/go-sdk/mcp"
)

// GatewayHost is a Pinky in this process: the link talks to the gateway
// and its MCP server directly, over in-memory transports.
type GatewayHost struct {
	G   *gateway.Gateway
	MCP *mcp.Server
}

// Phones lists the gateway's phones.
func (h *GatewayHost) Phones(context.Context) ([]Phone, error) {
	devs := h.G.Devices()
	out := make([]Phone, 0, len(devs))
	for _, d := range devs {
		out = append(out, Phone{ID: d.Info.ID, Name: d.Info.Name, Platform: string(d.Info.Platform), Model: d.Info.Model,
			Online: d.Info.State == driver.StateOnline && !d.Paused})
	}
	return out, nil
}

// Connect starts an MCP session on the server and returns the client's end.
// The session lasts until the client closes it.
func (h *GatewayHost) Connect(context.Context) (sdk.Transport, error) {
	st, ct := sdk.NewInMemoryTransports()
	go h.MCP.Serve(context.Background(), st)
	return ct, nil
}

// ApproveApps routes cloud desktop app access requests through Pinky's native approval center.
func (h *GatewayHost) ApproveApps(ctx context.Context, req desktop.AppApprovalRequest) (bool, error) {
	if h.G == nil {
		return false, nil
	}
	agent := clientTitle
	if req.Grant != nil {
		agent = grantTitlePrefix + req.Grant.For
	}
	title := fmt.Sprintf("Allow desktop access to %s?", strings.Join(req.Apps, ", "))
	detail := agent
	if req.Title != "" {
		detail += " · " + req.Title
	}
	if req.Reason != "" {
		detail += " · " + req.Reason
	}
	return h.G.AskExternalApproval(ctx, approval.Request{
		Kind:       approval.KindRequest,
		Binding:    approval.Binding{Session: "vcorp-desk-" + req.JobID, Device: "desktop", Tool: "apps", Args: strings.Join(req.Apps, ",")},
		Rule:       "Desktop apps",
		Title:      title,
		Detail:     detail,
		App:        strings.Join(req.Apps, ", "),
		Agent:      agent,
		TaskID:     req.JobID,
		DeviceName: "This computer",
		Timeout:    5 * time.Minute,
	})
}

// ApproveAction routes sensitive desktop GUI actions (send, delete, publish) through Pinky's approval center.
func (h *GatewayHost) ApproveAction(ctx context.Context, req desktop.ActionApprovalRequest) (bool, error) {
	if h.G == nil {
		return false, nil
	}
	agent := clientTitle
	if req.Grant != nil {
		agent = grantTitlePrefix + req.Grant.For
	}
	title := fmt.Sprintf("%s \"%s\" in %s?", req.Cmd, req.Target, req.App)
	detail := agent
	if req.Title != "" {
		detail += " · " + req.Title
	}
	return h.G.AskExternalApproval(ctx, approval.Request{
		Kind:       approval.KindAction,
		Binding:    approval.Binding{Session: "vcorp-desk-" + req.JobID, Device: "desktop", Tool: "desktop:" + req.Cmd, Args: req.App + ":" + req.Target},
		Rule:       "Desktop action",
		Title:      title,
		Detail:     detail,
		App:        req.App,
		Agent:      agent,
		TaskID:     req.JobID,
		DeviceName: "This computer",
		Timeout:    5 * time.Minute,
	})
}
