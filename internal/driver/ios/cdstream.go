package ios

import (
	"context"
	"errors"
	"fmt"
	"time"

	goios "github.com/danielpaulus/go-ios/ios"
	"github.com/danielpaulus/go-ios/ios/xpc"
	"github.com/google/uuid"
)

// Streaming CoreDevice actions (displayinfoupdates, streamhingeangle): the
// phone answers once per change instead of once per request. Measured on
// an iPhone Duo, iOS 27.2, through Xcode 27.2's CoreDevice (651.32):
//
//   - The request's input wraps the action's own as "actualInput", next
//     to "streamProxy": {"sideChannel": <a UUID>}, the side channel the
//     elements come on. The phone says which key is missing otherwise.
//   - The elements come on the connection's client-to-server stream, the
//     one requests go on, as {"CoreDevice.XPCMessageKey.sideChannelStatus":
//     {"pushing": {"elements": [...]}}}; "finishStreaming" ends them and
//     "receivedError" reports a failure. The first comes at once with the
//     current value (3 ms over USB). An input the phone refuses gets a
//     CoreDevice.error on the server-to-client stream instead, and no
//     element.
//   - Only the client stream is read: go-ios lets one goroutine at a time
//     read the connection's frames, and a reader blocked on the other
//     stream keeps the frames it took for this one out of sight until the
//     next frame comes, which for a display that does not change is never.
//     So an input the phone refuses shows as no first element within
//     streamFirstWait.

const sideChannelStatus = "CoreDevice.XPCMessageKey.sideChannelStatus"

// streamFirstWait bounds the wait for a stream's first element.
const streamFirstWait = 5 * time.Second

// errStreamEnded is a stream the phone finished.
var errStreamEnded = errors.New("the phone ended the stream")

// streamCoreDevice opens a connection of its own to service, starts a
// streaming action and calls each with every element until each returns
// false, the stream ends or ctx ends. It returns nil when each stopped it.
func streamCoreDevice(ctx context.Context, entry goios.DeviceEntry, service, feature, action string, input map[string]any, each func(map[string]any) bool) error {
	svc, err := dialCoreDevice(entry, service)
	if err != nil {
		return err
	}
	defer svc.Close()
	conn := svc.conn
	stop := context.AfterFunc(ctx, func() { conn.Close() })
	defer stop()
	req := coreDeviceRequest(svc.devID, feature, action, map[string]any{
		"actualInput": input,
		"streamProxy": map[string]any{"sideChannel": uuid.New()},
	})
	if err := conn.Send(req, xpc.HeartbeatRequestFlag); err != nil {
		return fmt.Errorf("%s: send %s: %w", service, action, ctxErr(ctx, err))
	}
	first := time.AfterFunc(streamFirstWait, func() { conn.Close() })
	defer first.Stop()
	got := false
	for {
		m, err := conn.ReceiveOnClientServerStream()
		if err != nil {
			if !got && ctx.Err() == nil {
				return fmt.Errorf("%s: %s: no answer within %v (%w)", service, action, streamFirstWait, err)
			}
			return fmt.Errorf("%s: %s: %w", service, action, ctxErr(ctx, err))
		}
		els, err := streamElements(m)
		if err != nil {
			return fmt.Errorf("%s: %s: %w", service, action, err)
		}
		for _, el := range els {
			if !got {
				got = true
				first.Stop()
			}
			if !each(el) {
				return nil
			}
		}
	}
}

// streamElements reads one message of a stream's side channel.
func streamElements(m map[string]any) ([]map[string]any, error) {
	st, ok := m[sideChannelStatus].(map[string]any)
	if !ok {
		return nil, fmt.Errorf("unexpected message %v", shortMap(m))
	}
	if p, ok := st["pushing"].(map[string]any); ok {
		list, _ := p["elements"].([]any)
		out := make([]map[string]any, 0, len(list))
		for _, e := range list {
			if el, ok := e.(map[string]any); ok {
				out = append(out, el)
			}
		}
		return out, nil
	}
	if _, ok := st["finishStreaming"]; ok {
		return nil, errStreamEnded
	}
	if e, ok := st["receivedError"].(map[string]any); ok {
		if d, _ := e["errorDescription"].(string); d != "" {
			return nil, errors.New(d)
		}
		return nil, fmt.Errorf("the phone reported %v", shortMap(e))
	}
	return nil, fmt.Errorf("unexpected status %v", shortMap(st))
}

// shortMap prints a map for an error, cut short.
func shortMap(m map[string]any) string { return clip(fmt.Sprintf("%v", m), 200) }
