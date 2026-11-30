// pinky-files runs the independent file relay or an Agent's stdio MCP server.
package main

import (
	"context"
	"crypto/ed25519"
	"crypto/x509"
	"encoding/json"
	"encoding/pem"
	"errors"
	"flag"
	"fmt"
	"io"
	"net"
	"net/http"
	"os"
	"os/signal"
	"path/filepath"
	"time"

	"github.com/DIYgod/pinky/internal/filetransfer"
	"github.com/modelcontextprotocol/go-sdk/mcp"
)

func main() {
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt)
	defer stop()
	if err := run(ctx, os.Args[1:]); err != nil {
		fmt.Fprintln(os.Stderr, "pinky-files:", err)
		os.Exit(1)
	}
}

func run(ctx context.Context, args []string) error {
	if len(args) == 0 {
		return errors.New("usage: pinky-files init|serve|mcp|call")
	}
	flags := flag.NewFlagSet(args[0], flag.ContinueOnError)
	switch args[0] {
	case "init":
		dir := flags.String("dir", "", "new output directory")
		address := flags.String("url", "", "public HTTPS relay URL")
		vcorp := flags.Bool("vcorp", false, "require VCorp task grants for Agent access")
		if err := flags.Parse(args[1:]); err != nil {
			return err
		}
		return provision(*dir, *address, *vcorp)
	case "serve":
		listen := flags.String("listen", "127.0.0.1:8472", "listen address")
		data := flags.String("data", "", "private relay state directory")
		pairs := flags.String("pairs", "", "relay credentials JSON")
		cert := flags.String("cert", "", "TLS certificate")
		key := flags.String("key", "", "TLS key")
		issuer := flags.String("vcorp-issuer", "", "VCorp Ed25519 public key PEM")
		registry := flags.String("managed-registry", "", "managed VCorp public key and phone hashes JSON")
		internalHTTP := flags.Bool("internal-http", false, "allow HTTP on a private container network behind HTTPS")
		if err := flags.Parse(args[1:]); err != nil {
			return err
		}
		return serve(ctx, *listen, *data, *pairs, *cert, *key, *issuer, *registry, *internalHTTP)
	case "mcp":
		path := flags.String("enrollment", "", "private agent enrollment JSON")
		if err := flags.Parse(args[1:]); err != nil {
			return err
		}
		var enrollment filetransfer.Enrollment
		if err := readJSON(*path, &enrollment); err != nil {
			return err
		}
		if enrollment.Role != filetransfer.Agent {
			return errors.New("an agent enrollment is required")
		}
		client, err := filetransfer.NewClient(enrollment)
		if err != nil {
			return err
		}
		return agentServer(client).Run(ctx, &mcp.StdioTransport{})
	case "call":
		name := flags.String("tool", "", "Agent file tool name")
		arguments := flags.String("arguments", "{}", "JSON tool arguments")
		if err := flags.Parse(args[1:]); err != nil {
			return err
		}
		var enrollment filetransfer.Enrollment
		if err := json.NewDecoder(io.LimitReader(os.Stdin, 8192)).Decode(&enrollment); err != nil {
			return errors.New("read Agent enrollment JSON from standard input")
		}
		if enrollment.Role != filetransfer.Agent {
			return errors.New("an Agent enrollment is required")
		}
		client, err := filetransfer.NewClient(enrollment)
		if err != nil {
			return err
		}
		return call(ctx, client, *name, json.RawMessage(*arguments), os.Stdout)
	default:
		return errors.New("usage: pinky-files init|serve|mcp|call")
	}
}

func provision(dir, address string, vcorp bool) error {
	pair, agent, phone, err := filetransfer.Provision(address, vcorp)
	if err != nil {
		return err
	}
	if err := os.Mkdir(dir, 0o700); err != nil {
		return err
	}
	for _, f := range []struct {
		name string
		data any
	}{
		{"relay.json", []filetransfer.Pair{pair}},
		{"agent.json", agent},
		{"phone.json", phone},
	} {
		b, err := json.MarshalIndent(f.data, "", "  ")
		if err != nil {
			return err
		}
		if err := os.WriteFile(filepath.Join(dir, f.name), append(b, '\n'), 0o600); err != nil {
			return err
		}
	}
	return nil
}

func readJSON(path string, dest any) error {
	b, err := os.ReadFile(path)
	if err != nil {
		return err
	}
	return json.Unmarshal(b, dest)
}

func serve(ctx context.Context, listen, data, config, cert, key, issuerPath, registry string, internalHTTP bool) error {
	host, _, err := net.SplitHostPort(listen)
	if err != nil {
		return err
	}
	if (cert == "") != (key == "") {
		return errors.New("provide both -cert and -key")
	}
	if cert == "" && !net.ParseIP(host).IsLoopback() && !(internalHTTP && registry != "") {
		return errors.New("TLS is required for a non-loopback listener")
	}
	if registry != "" {
		if config != "" || issuerPath != "" {
			return errors.New("managed registry replaces -pairs and -vcorp-issuer")
		}
		relay, err := filetransfer.NewManagedRelay(data, registry)
		if err != nil {
			return err
		}
		return runRelay(ctx, listen, cert, key, relay)
	}
	var pairs []filetransfer.Pair
	if err := readJSON(config, &pairs); err != nil {
		return err
	}
	var issuer ed25519.PublicKey
	if issuerPath != "" {
		b, err := os.ReadFile(issuerPath)
		if err != nil {
			return err
		}
		block, _ := pem.Decode(b)
		if block == nil {
			return errors.New("invalid VCorp public key PEM")
		}
		key, err := x509.ParsePKIXPublicKey(block.Bytes)
		if err != nil {
			return err
		}
		var ok bool
		if issuer, ok = key.(ed25519.PublicKey); !ok {
			return errors.New("VCorp issuer key must be Ed25519")
		}
	}
	relay, err := filetransfer.NewRelay(data, pairs, issuer)
	if err != nil {
		return err
	}
	return runRelay(ctx, listen, cert, key, relay)
}

func runRelay(ctx context.Context, listen, cert, key string, relay *filetransfer.Relay) error {
	srv := &http.Server{Addr: listen, Handler: relay, ReadHeaderTimeout: 5 * time.Second,
		ReadTimeout: 30 * time.Minute, WriteTimeout: 30 * time.Minute, IdleTimeout: time.Minute, MaxHeaderBytes: 16 << 10}
	go func() {
		ticker := time.NewTicker(time.Minute)
		defer ticker.Stop()
		for {
			select {
			case <-ctx.Done():
				_ = srv.Close()
				return
			case <-ticker.C:
				relay.Prune()
			}
		}
	}()
	var err error
	if cert == "" {
		err = srv.ListenAndServe()
	} else {
		err = srv.ListenAndServeTLS(cert, key)
	}
	if errors.Is(err, http.ErrServerClosed) {
		return nil
	}
	return err
}

// call provides the same tools to sandboxes whose entry point is a shell.
func call(ctx context.Context, c *filetransfer.Client, name string, args json.RawMessage, out io.Writer) error {
	if !json.Valid(args) {
		return errors.New("invalid tool arguments JSON")
	}
	st, ct := mcp.NewInMemoryTransports()
	server, err := agentServer(c).Connect(ctx, st, nil)
	if err != nil {
		return err
	}
	defer server.Close()
	client, err := mcp.NewClient(&mcp.Implementation{Name: "pinky-files-cli", Version: "1"}, nil).Connect(ctx, ct, nil)
	if err != nil {
		return err
	}
	defer client.Close()
	result, err := client.CallTool(ctx, &mcp.CallToolParams{Name: name, Arguments: args})
	if err != nil {
		return err
	}
	if result.IsError {
		for _, content := range result.Content {
			if text, ok := content.(*mcp.TextContent); ok {
				return errors.New(text.Text)
			}
		}
		return errors.New("file tool failed")
	}
	return json.NewEncoder(out).Encode(result.StructuredContent)
}

type transferID struct {
	ID string `json:"id" jsonschema:"Transfer ID"`
}

type localFile struct {
	Path string `json:"path" jsonschema:"Absolute path on the Agent client host"`
	ID   string `json:"id,omitempty" jsonschema:"Existing transfer ID when retrying an upload or receiving a file"`
}

func tool[In, Out any](s *mcp.Server, name, desc string, fn func(context.Context, In) (Out, error)) {
	mcp.AddTool(s, &mcp.Tool{Name: name, Description: desc}, func(ctx context.Context, _ *mcp.CallToolRequest, in In) (*mcp.CallToolResult, Out, error) {
		out, err := fn(ctx, in)
		return nil, out, err
	})
}

func agentServer(c *filetransfer.Client) *mcp.Server {
	s := mcp.NewServer(&mcp.Implementation{Name: "pinky-files", Version: "0.1.0"}, nil)
	tool(s, "phone_file_send", "Offer a local original file to the paired phone. Ready means the person can receive it.", func(ctx context.Context, in localFile) (filetransfer.Item, error) {
		if !filepath.IsAbs(in.Path) {
			return filetransfer.Item{}, errors.New("use an absolute source path")
		}
		if in.ID == "" {
			if info, err := os.Stat(in.Path); err != nil || !info.Mode().IsRegular() || info.Size() > filetransfer.MaxFile {
				return filetransfer.Item{}, errors.New("select a readable regular file up to 1 GiB")
			}
			t, err := c.Create(ctx, filetransfer.Agent)
			if err != nil {
				return filetransfer.Item{}, err
			}
			in.ID = t.ID
		}
		out, err := c.Upload(ctx, in.ID, in.Path, "")
		if err != nil {
			return out, fmt.Errorf("transfer %s: %w", in.ID, err)
		}
		return out, nil
	})
	tool(s, "phone_file_request", "Ask the paired phone's owner to select an original file.", func(ctx context.Context, _ struct{}) (filetransfer.Transfer, error) {
		return c.Create(ctx, filetransfer.Phone)
	})
	tool(s, "phone_file_list", "Show files waiting to be sent, received, or acknowledged.", func(ctx context.Context, _ struct{}) (struct {
		Items []filetransfer.Item `json:"items"`
	}, error) {
		items, err := c.List(ctx)
		return struct {
			Items []filetransfer.Item `json:"items"`
		}{items}, err
	})
	tool(s, "phone_file_status", "Check a file transfer by ID.", func(ctx context.Context, in transferID) (filetransfer.Item, error) {
		return c.Get(ctx, in.ID)
	})
	tool(s, "phone_file_cancel", "Cancel a pending file transfer.", func(ctx context.Context, in transferID) (filetransfer.Item, error) {
		return c.Cancel(ctx, in.ID)
	})
	tool(s, "phone_file_receive", "Verify and save the phone's original file to a new absolute path on this Agent host.", func(ctx context.Context, in localFile) (filetransfer.Metadata, error) {
		return receive(ctx, c, in)
	})
	return s
}

func receive(ctx context.Context, c *filetransfer.Client, in localFile) (filetransfer.Metadata, error) {
	if !filepath.IsAbs(in.Path) {
		return filetransfer.Metadata{}, errors.New("use an absolute destination path")
	}
	dir, err := os.MkdirTemp(filepath.Dir(in.Path), ".pinky-receive-")
	if err != nil {
		return filetransfer.Metadata{}, err
	}
	defer os.RemoveAll(dir)
	stage := filepath.Join(dir, "verified")
	m, err := c.Download(ctx, in.ID, stage)
	if err != nil {
		return m, err
	}
	if err := os.Link(stage, in.Path); err != nil {
		return m, err
	}
	if _, err := c.Acknowledge(ctx, in.ID, filetransfer.Delivery{Name: filepath.Base(in.Path), Location: "agent"}); err != nil {
		return m, fmt.Errorf("file was verified and saved at %s, but acknowledgement failed: %w", in.Path, err)
	}
	return m, nil
}
