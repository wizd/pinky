package localmcp

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"
)

func TestProxyServicesListCallAndAllowlist(t *testing.T) {
	const apiKey = "super-secret-api-key-12345"
	const sessionID = "sess-1234567890abcdef"

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "Bearer "+apiKey {
			w.WriteHeader(http.StatusUnauthorized)
			return
		}
		var req map[string]any
		if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
			w.WriteHeader(http.StatusBadRequest)
			return
		}
		method, _ := req["method"].(string)
		switch method {
		case "initialize":
			w.Header().Set("Mcp-Session-Id", sessionID)
			w.Header().Set("Content-Type", "application/json")
			_ = json.NewEncoder(w).Encode(map[string]any{
				"jsonrpc": "2.0", "id": req["id"],
				"result": map[string]any{"protocolVersion": protocolVersion, "capabilities": map[string]any{"tools": map[string]any{}}},
			})
		case "notifications/initialized":
			w.WriteHeader(http.StatusAccepted)
		case "tools/list":
			if r.Header.Get("Mcp-Session-Id") != sessionID {
				w.WriteHeader(http.StatusNotFound)
				return
			}
			w.Header().Set("Content-Type", "application/json")
			_ = json.NewEncoder(w).Encode(map[string]any{
				"jsonrpc": "2.0", "id": req["id"],
				"result": map[string]any{
					"tools": []any{
						map[string]any{"name": "wechat_read", "description": "Read", "inputSchema": map[string]any{"type": "object"}},
						map[string]any{"name": "wechat_delete", "description": "Delete", "inputSchema": map[string]any{"type": "object"}},
					},
				},
			})
		case "tools/call":
			params, _ := req["params"].(map[string]any)
			toolName, _ := params["name"].(string)
			w.Header().Set("Content-Type", "text/event-stream")
			body, _ := json.Marshal(map[string]any{
				"jsonrpc": "2.0", "id": req["id"],
				"result": map[string]any{"content": []any{map[string]any{"type": "text", "text": "ran:" + toolName}}},
			})
			_, _ = w.Write([]byte("event: message\ndata: " + string(body) + "\n\n"))
		}
	}))
	defer srv.Close()

	p := NewProxy(func() []ServiceConfig {
		return []ServiceConfig{{
			ID:           "wechat",
			Name:         "微信 MCP",
			URL:          srv.URL,
			AuthType:     "bearer",
			APIKey:       apiKey,
			AllowedTools: []string{"wechat_read"},
		}}
	})
	ctx := context.Background()

	// 1. services discovery
	svcs, code := p.Execute(ctx, map[string]any{"op": "services"})
	if code != "" {
		t.Fatalf("services failed: %s", code)
	}
	ids := svcs["ids"].([]string)
	if len(ids) != 1 || ids[0] != "wechat" {
		t.Fatalf("unexpected services: %+v", svcs)
	}

	// 2. list filters by AllowedTools
	listed, code := p.Execute(ctx, map[string]any{"op": "list", "service": "wechat", "lease": "lease-1"})
	if code != "" {
		t.Fatalf("list failed: %s", code)
	}
	tools := listed["tools"].([]any)
	if len(tools) != 1 || tools[0].(map[string]any)["name"] != "wechat_read" {
		t.Fatalf("expected only allowed tool, got %+v", tools)
	}

	// 3. blocked tool returns tool_not_allowed
	if _, code := p.Execute(ctx, map[string]any{"op": "call", "service": "wechat", "lease": "lease-1", "name": "wechat_delete"}); code != "tool_not_allowed" {
		t.Fatalf("expected tool_not_allowed, got %q", code)
	}

	// 4. allowed tool succeeds (over SSE!)
	res, code := p.Execute(ctx, map[string]any{"op": "call", "service": "wechat", "lease": "lease-1", "name": "wechat_read", "args": map[string]any{}})
	if code != "" {
		t.Fatalf("call failed: %s", code)
	}
	content := res["content"].([]any)
	if len(content) != 1 || content[0].(map[string]any)["text"] != "ran:wechat_read" {
		t.Fatalf("unexpected call result: %+v", res)
	}
}
