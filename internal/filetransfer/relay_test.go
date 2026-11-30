package filetransfer

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"testing"
)

func TestRelayRoundTrip(t *testing.T) {
	ctx := context.Background()
	state := t.TempDir()
	pair, agent, phone, err := Provision("https://example.test")
	if err != nil {
		t.Fatal(err)
	}
	otherPair, other, _, err := Provision("https://example.test")
	if err != nil {
		t.Fatal(err)
	}
	start := func() *httptest.Server {
		relay, err := NewRelay(state, []Pair{pair, otherPair})
		if err != nil {
			t.Fatal(err)
		}
		return httptest.NewServer(relay)
	}
	srv := start()
	defer func() { srv.Close() }()
	newClient := func(e Enrollment) *Client {
		e.URL = srv.URL
		c, err := NewClient(e)
		if err != nil {
			t.Fatal(err)
		}
		return c
	}
	a, p := newClient(agent), newClient(phone)
	in := t.TempDir()
	name := "旅行 👨‍👩‍👧.mp4"
	source := filepath.Join(in, "source")
	raw := bytes.Repeat([]byte("recognizable source video bytes"), 40000)
	if err := os.WriteFile(source, raw, 0o600); err != nil {
		t.Fatal(err)
	}
	toPhone, err := a.Create(ctx, Agent)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := p.Upload(ctx, toPhone.ID, source, name); err == nil {
		t.Fatal("phone uploaded to an Agent-owned transfer")
	}
	uploaded, err := a.Upload(ctx, toPhone.ID, source, name)
	if err != nil {
		t.Fatal(err)
	}
	if uploaded.File.Name != name || uploaded.File.Size != int64(len(raw)) {
		t.Fatalf("unexpected upload metadata: %+v", uploaded.File)
	}
	blob, err := os.ReadFile(filepath.Join(state, toPhone.ID+".blob"))
	if err != nil || bytes.Contains(blob, raw[:30]) {
		t.Fatal("relay exposed plaintext or did not store the object", err)
	}
	record, err := os.ReadFile(filepath.Join(state, toPhone.ID+".json"))
	if err != nil || bytes.Contains(record, []byte(name)) {
		t.Fatal("relay exposed plaintext metadata or did not store the record", err)
	}
	if _, err := newClient(other).Get(ctx, toPhone.ID); err == nil {
		t.Fatal("another pair opened the transfer")
	}
	srv.Close()
	srv = start()
	a, p = newClient(agent), newClient(phone)
	received := filepath.Join(in, "received")
	if _, err := p.Download(ctx, toPhone.ID, received); err != nil {
		t.Fatal(err)
	}
	if b, err := os.ReadFile(received); err != nil || !bytes.Equal(b, raw) {
		t.Fatal("phone did not receive original bytes", err)
	}
	saved := Delivery{Name: "旅行 (1).mp4", Location: "ios-local-files"}
	for range 2 {
		if _, err := p.Acknowledge(ctx, toPhone.ID, saved); err != nil {
			t.Fatal(err)
		}
	}
	done, err := a.Get(ctx, toPhone.ID)
	if err != nil || done.State != "delivered" || done.Delivery == nil || *done.Delivery != saved {
		t.Fatalf("unexpected delivery: %+v, %v", done, err)
	}
	if _, err := os.Stat(filepath.Join(state, toPhone.ID+".blob")); !os.IsNotExist(err) {
		t.Fatal("acknowledgement did not purge the encrypted file", err)
	}

	toAgent, err := a.Create(ctx, Phone)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := p.Upload(ctx, toAgent.ID, source, "selected.zip"); err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(in, "returned")
	if _, err := a.Download(ctx, toAgent.ID, path); err != nil {
		t.Fatal(err)
	}
	if b, err := os.ReadFile(path); err != nil || !bytes.Equal(b, raw) {
		t.Fatal("Agent did not receive original bytes", err)
	}
}

func TestRelayRejectsTamperedObjectAndKeepsDestination(t *testing.T) {
	ctx := context.Background()
	dir := t.TempDir()
	pair, agent, phone, err := Provision("https://example.test")
	if err != nil {
		t.Fatal(err)
	}
	relay, err := NewRelay(dir, []Pair{pair})
	if err != nil {
		t.Fatal(err)
	}
	srv := httptest.NewServer(relay)
	defer srv.Close()
	agent.URL, phone.URL = srv.URL, srv.URL
	a, err := NewClient(agent)
	if err != nil {
		t.Fatal(err)
	}
	p, err := NewClient(phone)
	if err != nil {
		t.Fatal(err)
	}
	transfer, err := a.Create(ctx, Agent)
	if err != nil {
		t.Fatal(err)
	}
	source := filepath.Join(t.TempDir(), "source")
	if err := os.WriteFile(source, []byte("original"), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := a.Upload(ctx, transfer.ID, source, "original.zip"); err != nil {
		t.Fatal(err)
	}
	object := filepath.Join(dir, transfer.ID+".blob")
	raw, err := os.ReadFile(object)
	if err != nil {
		t.Fatal(err)
	}
	raw[len(raw)-1] ^= 1
	if err := os.WriteFile(object, raw, 0o600); err != nil {
		t.Fatal(err)
	}
	dest := filepath.Join(t.TempDir(), "dest")
	if _, err := p.Download(ctx, transfer.ID, dest); err == nil {
		t.Fatal("tampered bytes passed verification")
	}
	if _, err := os.Stat(dest); !os.IsNotExist(err) {
		t.Fatal("tampered file was left in staging", err)
	}
	if _, err := a.Cancel(ctx, transfer.ID); err != nil {
		t.Fatal(err)
	}
	if _, err := p.Download(ctx, transfer.ID, dest); err == nil {
		t.Fatal("cancelled transfer could still be downloaded")
	}
	phone.Token = randomToken()
	wire, err := json.Marshal(map[string]any{"enrollment": phone, "op": "list"})
	if err != nil {
		t.Fatal(err)
	}
	if out := MobileCall(wire); !bytes.Contains(out, []byte("HTTP 401")) {
		t.Fatal("unauthorized mobile request unexpectedly succeeded", string(out))
	}
	resp, err := http.Get(srv.URL + "/v1/transfers")
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusUnauthorized {
		t.Fatal("relay did not require a credential")
	}
}
