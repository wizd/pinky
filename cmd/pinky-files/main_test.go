package main

import (
	"context"
	"net/http/httptest"
	"os"
	"path/filepath"
	"testing"

	"github.com/DIYgod/pinky/internal/filetransfer"
	"github.com/modelcontextprotocol/go-sdk/mcp"
)

func TestAgentMCP(t *testing.T) {
	ctx := context.Background()
	pair, agent, phone, err := filetransfer.Provision("https://example.test")
	if err != nil {
		t.Fatal(err)
	}
	relay, err := filetransfer.NewRelay(t.TempDir(), []filetransfer.Pair{pair})
	if err != nil {
		t.Fatal(err)
	}
	http := httptest.NewServer(relay)
	defer http.Close()
	agent.URL, phone.URL = http.URL, http.URL
	a, err := filetransfer.NewClient(agent)
	if err != nil {
		t.Fatal(err)
	}
	p, err := filetransfer.NewClient(phone)
	if err != nil {
		t.Fatal(err)
	}

	server, client := mcp.NewInMemoryTransports()
	ss, err := agentServer(a).Connect(ctx, server, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer ss.Close()
	cs, err := mcp.NewClient(&mcp.Implementation{Name: "file-test", Version: "1"}, nil).Connect(ctx, client, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer cs.Close()
	call := func(name string, in any) {
		t.Helper()
		result, err := cs.CallTool(ctx, &mcp.CallToolParams{Name: name, Arguments: in})
		if err != nil || result.IsError {
			t.Fatalf("%s failed: %+v, %v", name, result, err)
		}
	}
	dir := t.TempDir()
	input := filepath.Join(dir, "report.pdf")
	if err := os.WriteFile(input, []byte("original file bytes"), 0o600); err != nil {
		t.Fatal(err)
	}
	call("phone_file_send", map[string]string{"path": input})
	call("phone_file_request", map[string]string{})
	items, err := p.List(ctx)
	if err != nil || len(items) != 2 || items[0].Sender != filetransfer.Phone || items[1].File == nil {
		t.Fatalf("unexpected phone inbox: %+v, %v", items, err)
	}
	if _, err := p.Upload(ctx, items[0].ID, input, "original.pdf"); err != nil {
		t.Fatal(err)
	}
	output := filepath.Join(dir, "returned.pdf")
	call("phone_file_receive", map[string]string{"id": items[0].ID, "path": output})
	got, err := os.ReadFile(output)
	if err != nil || string(got) != "original file bytes" {
		t.Fatalf("MCP did not receive the original: %q, %v", got, err)
	}
	item, err := p.Get(ctx, items[0].ID)
	if err != nil || item.State != "delivered" {
		t.Fatalf("missing delivery acknowledgement: %+v, %v", item, err)
	}
}
