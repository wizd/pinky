package filetransfer

import (
	"context"
	"encoding/json"
	"errors"
)

// MobileCall is the shared protocol client for the native phone screens.
// Native code obtains user consent, imports system-selected files into a
// private staging path, and publishes verified downloads before acknowledging.
func MobileCall(raw []byte) []byte {
	var req struct {
		Enrollment Enrollment `json:"enrollment"`
		Op         string     `json:"op"`
		ID         string     `json:"id"`
		Path       string     `json:"path"`
		Name       string     `json:"name"`
	}
	var result any
	err := json.Unmarshal(raw, &req)
	if err == nil {
		result, err = func() (any, error) {
			if req.Enrollment.Role != Phone {
				return nil, errors.New("a phone enrollment is required")
			}
			c, err := NewClient(req.Enrollment)
			if err != nil {
				return nil, err
			}
			ctx := context.Background()
			switch req.Op {
			case "list":
				return c.List(ctx)
			case "new":
				return c.Create(ctx, Phone)
			case "upload":
				return c.Upload(ctx, req.ID, req.Path, req.Name)
			case "download":
				return c.Download(ctx, req.ID, req.Path)
			case "ack":
				return c.Acknowledge(ctx, req.ID, Delivery{Name: req.Name, Location: req.Path})
			case "cancel":
				return c.Cancel(ctx, req.ID)
			default:
				return nil, errors.New("invalid phone operation")
			}
		}()
	}
	var reply map[string]any
	if err != nil {
		reply = map[string]any{"error": err.Error()}
	} else {
		reply = map[string]any{"result": result}
	}
	b, _ := json.Marshal(reply)
	return b
}
