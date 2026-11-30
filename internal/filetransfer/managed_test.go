package filetransfer

import (
	"crypto/ed25519"
	"crypto/rand"
	"encoding/base64"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"testing"
)

func TestManagedRelayPairLifecycle(t *testing.T) {
	registry := filepath.Join(t.TempDir(), "registry.json")
	relay, err := NewManagedRelay(t.TempDir(), registry)
	if err != nil {
		t.Fatal(err)
	}
	pair, _, phone, err := Provision("https://maker.example/pinky-file-relay", true)
	if err != nil {
		t.Fatal(err)
	}
	issuer, _, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	check := func(method string, status int) {
		t.Helper()
		req := httptest.NewRequest(method, "/v1/transfers", nil)
		req.Header.Set("Authorization", "Bearer "+phone.Token)
		out := httptest.NewRecorder()
		relay.ServeHTTP(out, req)
		if out.Code != status {
			t.Fatalf("%s got %d, want %d", method, out.Code, status)
		}
	}
	publish := func(pairs []Pair) {
		t.Helper()
		b, err := json.Marshal(map[string]any{"issuer": base64.RawURLEncoding.EncodeToString(issuer), "pairs": pairs})
		if err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(registry, b, 0o600); err != nil {
			t.Fatal(err)
		}
	}
	check(http.MethodGet, http.StatusUnauthorized)
	publish([]Pair{pair})
	check(http.MethodGet, http.StatusOK)
	check(http.MethodPost, http.StatusForbidden)
	publish(nil)
	check(http.MethodGet, http.StatusUnauthorized)
}
