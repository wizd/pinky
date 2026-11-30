package filetransfer

import (
	"crypto/ed25519"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"regexp"
	"strings"
	"time"
)

const grantPrefix = "pinky-vcorp-v1."

var jobID = regexp.MustCompile(`^[a-zA-Z0-9_-]{1,80}$`)

type jobGrant struct {
	Pair  string `json:"pair"`
	Scope string `json:"scope"`
	Exp   int64  `json:"exp"`
	Job   string `json:"job"`
}

func verifyGrant(token string, issuer ed25519.PublicKey, now time.Time) (jobGrant, bool) {
	var grant jobGrant
	rest, ok := strings.CutPrefix(token, grantPrefix)
	if !ok || len(rest) > 1024 || len(issuer) != ed25519.PublicKeySize {
		return grant, false
	}
	payload, signature, ok := strings.Cut(rest, ".")
	if !ok {
		return grant, false
	}
	sig, err := base64.RawURLEncoding.Strict().DecodeString(signature)
	if err != nil || !ed25519.Verify(issuer, []byte(grantPrefix+payload), sig) {
		return grant, false
	}
	raw, err := base64.RawURLEncoding.Strict().DecodeString(payload)
	if err != nil || json.Unmarshal(raw, &grant) != nil {
		return grant, false
	}
	return grant, jobID.MatchString(grant.Job) && validID(grant.Pair) && validID(grant.Scope) && grant.Exp > now.Unix() && grant.Exp <= now.Add(15*time.Minute).Unix()
}

func deriveKey(key, label, value string) string {
	raw, _ := base64.RawURLEncoding.DecodeString(key)
	h := hmac.New(sha256.New, raw)
	h.Write([]byte("pinky-files/vcorp/v1/" + label + "/" + value))
	return base64.RawURLEncoding.EncodeToString(h.Sum(nil))
}
