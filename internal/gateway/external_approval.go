package gateway

import (
	"context"
	"time"

	"github.com/DIYgod/pinky/internal/approval"
)

// AskExternalApproval opens a blocking approval request in the gateway's
// approval center (used by PC desktop controls over vcorplink) so the person
// answers it in the Pinky app or webapproval UI.
func (g *Gateway) AskExternalApproval(ctx context.Context, req approval.Request) (bool, error) {
	if req.Timeout <= 0 {
		req.Timeout = 5 * time.Minute
	}
	info := g.approvals.Open(req)
	out, err := g.approvals.Wait(ctx, info.ID, req.Timeout)
	if err != nil {
		g.approvals.Withdraw(info.ID, "request cancelled")
		return false, err
	}
	if out.State == approval.Open {
		g.approvals.Withdraw(info.ID, "timed out")
		return false, nil
	}
	return out.State == approval.Used && out.Decision.Allows(), nil
}
