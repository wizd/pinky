package filetransfer

import (
	"crypto/ed25519"
	"crypto/rand"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"
)

const (
	lifetime    = 24 * time.Hour
	maxInFlight = 16
)

// Pair contains only the relay's authentication material. The encryption key
// is generated locally and is present exclusively in the two enrollments.
type Pair struct {
	ID        string `json:"id"`
	AgentHash string `json:"agentHash,omitempty"`
	PhoneHash string `json:"phoneHash"`
	VCorp     bool   `json:"vcorp,omitempty"`
}

func randomToken() string {
	var b [32]byte
	rand.Read(b[:])
	return base64.RawURLEncoding.EncodeToString(b[:])
}

func tokenHash(token string) string {
	sum := sha256.Sum256([]byte(token))
	return hex.EncodeToString(sum[:])
}

func Provision(address string, vcorp ...bool) (Pair, Enrollment, Enrollment, error) {
	id := randomToken()
	agent := Enrollment{URL: address, Token: randomToken(), Key: randomToken(), Role: Agent, Pair: id}
	phone := Enrollment{URL: address, Token: randomToken(), Key: agent.Key, Role: Phone, Pair: id}
	pair := Pair{ID: id, AgentHash: tokenHash(agent.Token), PhoneHash: tokenHash(phone.Token)}
	if len(vcorp) != 0 && vcorp[0] {
		pair.VCorp, agent.VCorp, phone.VCorp = true, true, true
		pair.AgentHash, agent.Token = "", ""
	}
	return pair, agent, phone, agent.validate()
}

type relayEntry struct {
	Transfer
	Pair      string `json:"pair"`
	uploading bool
}

type Relay struct {
	dir      string
	pairs    []Pair
	issuer   ed25519.PublicKey
	registry string
	mu       sync.Mutex
	entries  map[string]*relayEntry
}

func NewRelay(dir string, pairs []Pair, issuer ...ed25519.PublicKey) (*Relay, error) {
	if len(pairs) == 0 {
		return nil, errors.New("at least one pair is required")
	}
	return newRelay(dir, pairs, "", issuer...)
}

// NewManagedRelay reads the issuer public key and phone credential hashes
// from an atomically replaced registry maintained by the pairing service.
func NewManagedRelay(dir, registry string) (*Relay, error) {
	if registry == "" {
		return nil, errors.New("a managed registry path is required")
	}
	return newRelay(dir, nil, registry)
}

func newRelay(dir string, pairs []Pair, registry string, issuer ...ed25519.PublicKey) (*Relay, error) {
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return nil, err
	}
	r := &Relay{dir: dir, pairs: pairs, registry: registry, entries: make(map[string]*relayEntry)}
	if len(issuer) != 0 {
		r.issuer = issuer[0]
	}
	for _, pair := range pairs {
		if pair.VCorp && (len(r.issuer) != ed25519.PublicKeySize || pair.AgentHash != "") {
			return nil, errors.New("VCorp pairs require an issuer and cannot have a static Agent credential")
		}
	}
	files, err := os.ReadDir(dir)
	if err != nil {
		return nil, err
	}
	for _, f := range files {
		if f.IsDir() || filepath.Ext(f.Name()) != ".json" {
			continue
		}
		raw, err := os.ReadFile(filepath.Join(dir, f.Name()))
		if err != nil {
			return nil, err
		}
		var entry relayEntry
		if json.Unmarshal(raw, &entry) != nil || f.Name() != entry.ID+".json" || !validID(entry.ID) {
			return nil, errors.New("invalid transfer record: " + f.Name())
		}
		r.entries[entry.ID] = &entry
	}
	r.Prune()
	// Any partial uploads or uncommitted objects belong to a previous process.
	for _, f := range files {
		id := strings.TrimSuffix(f.Name(), ".blob")
		entry := r.entries[id]
		if !f.IsDir() && (strings.HasPrefix(f.Name(), ".upload-") || strings.HasPrefix(f.Name(), ".state-") ||
			(validID(id) && (entry == nil || entry.State != "ready"))) {
			if err := os.Remove(filepath.Join(dir, f.Name())); err != nil && !os.IsNotExist(err) {
				return nil, err
			}
		}
	}
	return r, nil
}

func validID(id string) bool {
	b, err := base64.RawURLEncoding.Strict().DecodeString(id)
	return err == nil && len(b) == 32
}

type access struct {
	pair, role, scope, job string
	vcorp                  bool
}

func (a access) permits(e *relayEntry) bool {
	return e != nil && e.Pair == a.pair && (a.role == Phone || e.Scope == a.scope)
}

func (r *Relay) authenticate(req *http.Request) access {
	token, ok := strings.CutPrefix(req.Header.Get("Authorization"), "Bearer ")
	if !ok {
		return access{}
	}
	if !validID(token) && !strings.HasPrefix(token, grantPrefix) {
		return access{}
	}
	pairs, issuer := r.credentials()
	if grant, ok := verifyGrant(token, issuer, time.Now()); ok {
		for _, p := range pairs {
			if p.ID == grant.Pair && p.VCorp {
				return access{pair: p.ID, role: Agent, scope: grant.Scope, job: grant.Job, vcorp: true}
			}
		}
	}
	if !validID(token) {
		return access{}
	}
	hash := []byte(tokenHash(token))
	for _, p := range pairs {
		switch {
		case !p.VCorp && subtle.ConstantTimeCompare(hash, []byte(p.AgentHash)) == 1:
			return access{pair: p.ID, role: Agent}
		case subtle.ConstantTimeCompare(hash, []byte(p.PhoneHash)) == 1:
			return access{pair: p.ID, role: Phone, vcorp: p.VCorp}
		}
	}
	return access{}
}

func (r *Relay) credentials() ([]Pair, ed25519.PublicKey) {
	if r.registry == "" {
		return r.pairs, r.issuer
	}
	f, err := os.Open(r.registry)
	if err != nil {
		return nil, nil
	}
	defer f.Close()
	const maxRegistry = 1 << 20
	raw, err := io.ReadAll(io.LimitReader(f, maxRegistry+1))
	var registry struct {
		Issuer string `json:"issuer"`
		Pairs  []Pair `json:"pairs"`
	}
	if err != nil || len(raw) > maxRegistry || json.Unmarshal(raw, &registry) != nil || !validID(registry.Issuer) {
		return nil, nil
	}
	for _, pair := range registry.Pairs {
		hash, err := hex.DecodeString(pair.PhoneHash)
		if !pair.VCorp || pair.AgentHash != "" || !validID(pair.ID) || err != nil || len(hash) != sha256.Size {
			return nil, nil
		}
	}
	publicKey, _ := base64.RawURLEncoding.DecodeString(registry.Issuer)
	return registry.Pairs, ed25519.PublicKey(publicKey)
}

func (r *Relay) ServeHTTP(w http.ResponseWriter, req *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	if !strings.HasPrefix(req.URL.Path, "/v1/") {
		http.NotFound(w, req)
		return
	}
	a := r.authenticate(req)
	if a.role == "" {
		http.Error(w, "invalid credentials", http.StatusUnauthorized)
		return
	}
	p := strings.Split(strings.TrimPrefix(req.URL.Path, "/v1/"), "/")
	switch {
	case len(p) == 1 && p[0] == "transfers" && req.Method == http.MethodGet:
		r.list(w, a)
	case len(p) == 1 && p[0] == "transfers" && req.Method == http.MethodPost:
		r.create(w, req, a)
	case len(p) == 2 && p[0] == "transfers" && validID(p[1]) && req.Method == http.MethodGet:
		r.get(w, a, p[1])
	case len(p) == 3 && p[0] == "transfers" && validID(p[1]) && p[2] == "object" && req.Method == http.MethodPut:
		r.upload(w, req, a, p[1])
	case len(p) == 3 && p[0] == "transfers" && validID(p[1]) && p[2] == "object" && req.Method == http.MethodGet:
		r.download(w, req, a, p[1])
	case len(p) == 3 && p[0] == "transfers" && validID(p[1]) && req.Method == http.MethodPost && (p[2] == "ack" || p[2] == "cancel"):
		r.finish(w, req, a, p[1], p[2])
	default:
		http.NotFound(w, req)
	}
}

func (r *Relay) list(w http.ResponseWriter, a access) {
	r.mu.Lock()
	defer r.mu.Unlock()
	out := make([]Transfer, 0)
	for _, e := range r.entries {
		if a.permits(e) && time.Now().Before(e.Expires) {
			out = append(out, e.Transfer)
		}
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Expires.After(out[j].Expires) })
	replyJSON(w, out)
}

func (r *Relay) create(w http.ResponseWriter, req *http.Request, a access) {
	if a.vcorp && a.role == Phone {
		http.Error(w, "wait for a VCorp task to request a file", http.StatusForbidden)
		return
	}
	var body struct {
		Sender string `json:"sender"`
	}
	if json.NewDecoder(http.MaxBytesReader(w, req.Body, 1024)).Decode(&body) != nil ||
		(body.Sender != a.role && !(a.role == Agent && body.Sender == Phone)) {
		http.Error(w, "invalid sender", http.StatusBadRequest)
		return
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	n := 0
	for _, e := range r.entries {
		if e.Pair == a.pair && time.Now().Before(e.Expires) {
			n++
		}
	}
	if n >= maxInFlight {
		http.Error(w, "transfer quota reached", http.StatusTooManyRequests)
		return
	}
	entry := &relayEntry{Transfer: Transfer{ID: randomToken(), Sender: body.Sender, Scope: a.scope, Job: a.job, State: "waiting", Expires: time.Now().UTC().Add(lifetime)}, Pair: a.pair}
	if err := r.save(entry); err != nil {
		http.Error(w, "cannot create transfer", http.StatusInternalServerError)
		return
	}
	replyJSON(w, entry.Transfer)
}

func (r *Relay) get(w http.ResponseWriter, a access, id string) {
	r.mu.Lock()
	defer r.mu.Unlock()
	entry := r.find(a, id)
	if entry == nil {
		http.Error(w, "transfer not found", http.StatusNotFound)
		return
	}
	replyJSON(w, entry.Transfer)
}

func (r *Relay) upload(w http.ResponseWriter, req *http.Request, a access, id string) {
	meta := req.Header.Get("Pinky-Metadata")
	raw, err := base64.RawURLEncoding.DecodeString(meta)
	size, sizeErr := strconv.ParseInt(req.Header.Get("Pinky-Object-Size"), 10, 64)
	if err != nil || len(raw) < sealOverhead || len(raw) > maxMetadata || sizeErr != nil || size < 0 || size > maxObject {
		http.Error(w, "invalid encrypted upload", http.StatusBadRequest)
		return
	}
	r.mu.Lock()
	entry := r.find(a, id)
	if entry == nil || entry.Sender != a.role || entry.State != "waiting" || entry.uploading {
		r.mu.Unlock()
		http.Error(w, "transfer is unavailable for upload", http.StatusConflict)
		return
	}
	entry.uploading = true
	r.mu.Unlock()
	defer func() {
		r.mu.Lock()
		entry.uploading = false
		r.mu.Unlock()
	}()
	tmp, err := os.CreateTemp(r.dir, ".upload-")
	if err != nil {
		http.Error(w, "cannot stage upload", http.StatusInternalServerError)
		return
	}
	defer os.Remove(tmp.Name())
	n, copyErr := io.Copy(tmp, io.LimitReader(req.Body, size+1))
	closeErr := tmp.Close()
	if n != size || copyErr != nil || closeErr != nil {
		http.Error(w, "incomplete upload", http.StatusBadRequest)
		return
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.find(a, id) != entry || entry.State != "waiting" {
		http.Error(w, "transfer is no longer active", http.StatusConflict)
		return
	}
	dst := filepath.Join(r.dir, id+".blob")
	if err := os.Rename(tmp.Name(), dst); err != nil {
		http.Error(w, "cannot store upload", http.StatusInternalServerError)
		return
	}
	next := *entry
	next.State, next.Metadata, next.ObjectSize, next.uploading = "ready", meta, size, false
	if err := r.save(&next); err != nil {
		_ = os.Remove(dst)
		http.Error(w, "cannot commit upload", http.StatusInternalServerError)
		return
	}
	replyJSON(w, next.Transfer)
}

func (r *Relay) download(w http.ResponseWriter, req *http.Request, a access, id string) {
	r.mu.Lock()
	e := r.find(a, id)
	if e == nil || e.State != "ready" || e.Sender == a.role {
		r.mu.Unlock()
		http.Error(w, "transfer is unavailable for download", http.StatusNotFound)
		return
	}
	f, err := os.Open(filepath.Join(r.dir, id+".blob"))
	r.mu.Unlock()
	if err != nil {
		http.Error(w, "upload unavailable", http.StatusInternalServerError)
		return
	}
	defer f.Close()
	w.Header().Set("Content-Type", "application/octet-stream")
	http.ServeContent(w, req, "", time.Time{}, f)
}

func (r *Relay) finish(w http.ResponseWriter, req *http.Request, a access, id, action string) {
	var sealed string
	if action == "ack" {
		var body struct {
			Receipt string `json:"receipt"`
		}
		if json.NewDecoder(http.MaxBytesReader(w, req.Body, 8192)).Decode(&body) != nil {
			http.Error(w, "invalid receipt", http.StatusBadRequest)
			return
		}
		raw, err := base64.RawURLEncoding.DecodeString(body.Receipt)
		if err != nil || len(raw) < sealOverhead || len(raw) > maxMetadata {
			http.Error(w, "invalid receipt", http.StatusBadRequest)
			return
		}
		sealed = body.Receipt
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	entry := r.find(a, id)
	if entry == nil {
		http.Error(w, "transfer not found", http.StatusNotFound)
		return
	}
	state := "cancelled"
	if action == "ack" {
		state = "delivered"
	}
	if entry.State == state && (action != "ack" || entry.Sender != a.role) {
		replyJSON(w, entry.Transfer)
		return
	}
	if entry.State == "delivered" || entry.State == "cancelled" || (action == "ack" && (entry.Sender == a.role || entry.State != "ready")) {
		http.Error(w, "invalid transfer state", http.StatusConflict)
		return
	}
	next := *entry
	next.State, next.Metadata, next.ObjectSize, next.Receipt = state, "", 0, sealed
	next.uploading = false
	if err := r.save(&next); err != nil {
		http.Error(w, "cannot update transfer", http.StatusInternalServerError)
		return
	}
	_ = os.Remove(filepath.Join(r.dir, id+".blob"))
	replyJSON(w, next.Transfer)
}

func (r *Relay) find(a access, id string) *relayEntry {
	e := r.entries[id]
	if !a.permits(e) || !time.Now().Before(e.Expires) {
		return nil
	}
	return e
}

func (r *Relay) save(entry *relayEntry) error {
	f, err := os.CreateTemp(r.dir, ".state-")
	if err != nil {
		return err
	}
	defer os.Remove(f.Name())
	writeErr := json.NewEncoder(f).Encode(entry)
	closeErr := f.Close()
	if err := errors.Join(writeErr, closeErr); err != nil {
		return err
	}
	if err := os.Rename(f.Name(), filepath.Join(r.dir, entry.ID+".json")); err != nil {
		return err
	}
	r.entries[entry.ID] = entry
	return nil
}

func (r *Relay) Prune() {
	r.mu.Lock()
	defer r.mu.Unlock()
	for id, entry := range r.entries {
		if !entry.uploading && !time.Now().Before(entry.Expires) {
			if err := os.Remove(filepath.Join(r.dir, id+".blob")); err != nil && !os.IsNotExist(err) {
				continue
			}
			if err := os.Remove(filepath.Join(r.dir, id+".json")); err == nil || os.IsNotExist(err) {
				delete(r.entries, id)
			}
		}
	}
}

func replyJSON(w http.ResponseWriter, value any) {
	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(value)
}
