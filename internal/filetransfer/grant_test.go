package filetransfer

import (
	"context"
	"crypto/ed25519"
	"crypto/rand"
	"encoding/base64"
	"encoding/json"
	"net/http/httptest"
	"os"
	"path/filepath"
	"testing"
	"time"
)

func TestVCorpScopeAndRenewal(t *testing.T) {
	pair, broker, phone, err := Provision("https://example.test", true)
	if err != nil {
		t.Fatal(err)
	}
	public, private, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	relay, err := NewRelay(t.TempDir(), []Pair{pair}, public)
	if err != nil {
		t.Fatal(err)
	}
	srv := httptest.NewServer(relay)
	defer srv.Close()
	phone.URL = srv.URL
	p, err := NewClient(phone)
	if err != nil {
		t.Fatal(err)
	}
	agent := func(scope, job string, expires time.Time) *Client {
		raw, err := json.Marshal(jobGrant{Pair: pair.ID, Scope: scope, Job: job, Exp: expires.Unix()})
		if err != nil {
			t.Fatal(err)
		}
		payload := grantPrefix + base64.RawURLEncoding.EncodeToString(raw)
		token := payload + "." + base64.RawURLEncoding.EncodeToString(ed25519.Sign(private, []byte(payload)))
		c, err := NewClient(Enrollment{URL: srv.URL, Key: deriveKey(broker.Key, "job", scope), Token: token, Scope: scope, Role: Agent})
		if err != nil {
			t.Fatal(err)
		}
		return c
	}
	ctx := context.Background()
	scope := randomToken()
	a := agent(scope, "job-a", time.Now().Add(time.Minute))
	b := agent(randomToken(), "job-b", time.Now().Add(time.Minute))
	if _, err := p.Create(ctx, Phone); err == nil {
		t.Fatal("a phone created an unsolicited task transfer")
	}
	if _, err := agent(scope, "job-a", time.Now().Add(-time.Minute)).List(ctx); err == nil {
		t.Fatal("expired grant was accepted")
	}
	out, err := a.Create(ctx, Agent)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := b.Get(ctx, out.ID); err == nil {
		t.Fatal("another job saw the transfer")
	}
	if _, err := b.Cancel(ctx, out.ID); err == nil {
		t.Fatal("another job cancelled the transfer")
	}
	dir := t.TempDir()
	source := filepath.Join(dir, "source.zip")
	if err := os.WriteFile(source, []byte("original scoped bytes"), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := a.Upload(ctx, out.ID, source, "source.zip"); err != nil {
		t.Fatal(err)
	}
	if _, err := p.Download(ctx, out.ID, filepath.Join(dir, "phone")); err != nil {
		t.Fatal(err)
	}
	if _, err := p.Acknowledge(ctx, out.ID, Delivery{Name: "source.zip", Location: "android-downloads-pinky"}); err != nil {
		t.Fatal(err)
	}
	request, err := a.Create(ctx, Phone)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := p.Upload(ctx, request.ID, source, "return.zip"); err != nil {
		t.Fatal(err)
	}
	a = agent(scope, "job-a", time.Now().Add(5*time.Minute))
	path := filepath.Join(dir, "agent")
	if _, err := a.Download(ctx, request.ID, path); err != nil {
		t.Fatal(err)
	}
	if got, err := os.ReadFile(path); err != nil || string(got) != "original scoped bytes" {
		t.Fatalf("renewed grant did not retrieve original bytes: %q, %v", got, err)
	}
}
