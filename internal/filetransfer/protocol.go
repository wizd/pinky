// Package filetransfer implements Pinky's independent, encrypted file exchange.
package filetransfer

import (
	"bytes"
	"crypto/aes"
	"crypto/cipher"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/url"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"
)

const (
	Agent = "agent"
	Phone = "phone"

	MaxFile      = 1 << 30
	blockSize    = 1 << 20
	sealOverhead = 28 // AES-GCM's random nonce and authentication tag.
	maxObject    = MaxFile + (MaxFile/blockSize)*sealOverhead
	maxMetadata  = 4096
)

type Enrollment struct {
	URL   string `json:"url"`
	Token string `json:"token"`
	Key   string `json:"key"`
	Role  string `json:"role"`
	Scope string `json:"scope,omitempty"`
	VCorp bool   `json:"vcorp,omitempty"`
	Pair  string `json:"pair,omitempty"`
}

type Transfer struct {
	ID         string    `json:"id"`
	Sender     string    `json:"sender"`
	State      string    `json:"state"`
	Expires    time.Time `json:"expires"`
	Metadata   string    `json:"metadata,omitempty"`
	Receipt    string    `json:"receipt,omitempty"`
	ObjectSize int64     `json:"objectSize,omitempty"`
	Scope      string    `json:"scope,omitempty"`
	Job        string    `json:"job,omitempty"`
}

type Metadata struct {
	Name   string `json:"name"`
	Size   int64  `json:"size"`
	SHA256 string `json:"sha256"`
}

type Item struct {
	Transfer
	File     *Metadata `json:"file,omitempty"`
	Delivery *Delivery `json:"delivery,omitempty"`
}

type Delivery struct {
	Name     string `json:"name"`
	Location string `json:"location"`
}

func (e Enrollment) validate() error {
	u, err := url.Parse(e.URL)
	if err != nil || u.Hostname() == "" || u.User != nil || u.RawQuery != "" || u.Fragment != "" {
		return errors.New("invalid relay address")
	}
	if u.Scheme != "https" && !(u.Scheme == "http" && (u.Hostname() == "localhost" || u.Hostname() == "127.0.0.1" || u.Hostname() == "::1")) {
		return errors.New("relay address must use HTTPS")
	}
	if e.Role != Agent && e.Role != Phone {
		return errors.New("invalid enrollment role")
	}
	if e.Scope != "" {
		if e.Role != Agent || !validID(e.Scope) || !strings.HasPrefix(e.Token, grantPrefix) {
			return errors.New("invalid VCorp enrollment")
		}
	} else if !validID(e.Token) && !(e.VCorp && e.Role == Agent && e.Token == "") {
		return errors.New("invalid relay credential")
	}
	return nil
}

func newCipher(key string) (cipher.AEAD, error) {
	b, err := base64.RawURLEncoding.DecodeString(key)
	if err != nil || len(b) != 32 {
		return nil, errors.New("invalid encryption key")
	}
	block, err := aes.NewCipher(b)
	if err != nil {
		return nil, err
	}
	return cipher.NewGCMWithRandomNonce(block)
}

func validName(name string) bool {
	return name != "" && name != "." && name != ".." && len(name) <= 255 && utf8.ValidString(name) &&
		!strings.ContainsAny(name, "/\\:") && strings.IndexFunc(name, unicode.IsControl) < 0
}

func associated(t Transfer, part int64) []byte {
	if t.Job != "" {
		return fmt.Appendf(nil, "pinky-files/vcorp/v1/%s/%s/%s/%d", t.Job, t.ID, t.Sender, part)
	}
	return fmt.Appendf(nil, "pinky-files/v1/%s/%s/%d", t.ID, t.Sender, part)
}

func encryptedSize(size int64) int64 {
	return size + ((size+blockSize-1)/blockSize)*sealOverhead
}

func openMetadata(a cipher.AEAD, t Transfer) (*Metadata, error) {
	if t.State != "ready" {
		return nil, nil
	}
	b, err := base64.RawURLEncoding.DecodeString(t.Metadata)
	if err != nil {
		return nil, err
	}
	raw, err := a.Open(nil, nil, b, associated(t, -1))
	if err != nil {
		return nil, errors.New("file details failed authentication")
	}
	var m Metadata
	if err := json.Unmarshal(raw, &m); err != nil {
		return nil, err
	}
	digest, err := hex.DecodeString(m.SHA256)
	if err != nil || len(digest) != sha256.Size || !validName(m.Name) || m.Size < 0 || m.Size > MaxFile || encryptedSize(m.Size) != t.ObjectSize {
		return nil, errors.New("invalid encrypted file details")
	}
	return &m, nil
}

func encryptFile(w io.Writer, r io.Reader, a cipher.AEAD, t Transfer, m Metadata) error {
	digest := sha256.New()
	plain := make([]byte, blockSize)
	sealed := make([]byte, 0, blockSize+sealOverhead)
	for i, remaining := int64(0), m.Size; remaining > 0; i++ {
		part := plain[:min(blockSize, remaining)]
		if _, err := io.ReadFull(r, part); err != nil {
			return err
		}
		digest.Write(part)
		if _, err := w.Write(a.Seal(sealed[:0], nil, part, associated(t, i))); err != nil {
			return err
		}
		remaining -= int64(len(part))
	}
	if hex.EncodeToString(digest.Sum(nil)) != m.SHA256 {
		return errors.New("source file changed during upload")
	}
	return exactEnd(r)
}

func decryptFile(w io.Writer, r io.Reader, a cipher.AEAD, t Transfer, m Metadata) error {
	digest := sha256.New()
	sealed := make([]byte, blockSize+sealOverhead)
	plain := make([]byte, 0, blockSize)
	for i, remaining := int64(0), m.Size; remaining > 0; i++ {
		part := sealed[:min(blockSize, remaining)+sealOverhead]
		if _, err := io.ReadFull(r, part); err != nil {
			return err
		}
		data, err := a.Open(plain[:0], nil, part, associated(t, i))
		if err != nil {
			return errors.New("file chunk failed authentication")
		}
		digest.Write(data)
		if _, err := w.Write(data); err != nil {
			return err
		}
		remaining -= int64(len(data))
	}
	expected, _ := hex.DecodeString(m.SHA256)
	if !bytes.Equal(digest.Sum(nil), expected) {
		return errors.New("file checksum mismatch")
	}
	return exactEnd(r)
}

func exactEnd(r io.Reader) error {
	var extra [1]byte
	if n, err := io.ReadFull(r, extra[:]); n != 0 || err != io.EOF {
		return errors.New("file size changed")
	}
	return nil
}
