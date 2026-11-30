package filetransfer

import (
	"bytes"
	"context"
	"crypto/cipher"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"
)

type Client struct {
	e    Enrollment
	aead cipher.AEAD
	http *http.Client
}

func NewClient(e Enrollment) (*Client, error) {
	if err := e.validate(); err != nil {
		return nil, err
	}
	if e.Token == "" {
		return nil, errors.New("VCorp Agent access requires a task grant")
	}
	a, err := newCipher(e.Key)
	if err != nil {
		return nil, err
	}
	return &Client{e: e, aead: a, http: &http.Client{
		Timeout: 30 * time.Minute,
		CheckRedirect: func(*http.Request, []*http.Request) error {
			return http.ErrUseLastResponse
		},
	}}, nil
}

func (c *Client) cipher(t Transfer) (cipher.AEAD, error) {
	if c.e.Role == Agent && c.e.Scope != t.Scope {
		return nil, errors.New("transfer belongs to a different task")
	}
	if t.Scope == "" {
		if c.e.VCorp {
			return nil, errors.New("VCorp transfer has no task scope")
		}
		return c.aead, nil
	}
	if !validID(t.Scope) {
		return nil, errors.New("invalid transfer scope")
	}
	key := c.e.Key
	if c.e.Role == Phone {
		key = deriveKey(key, "job", t.Scope)
	}
	return newCipher(deriveKey(key, "transfer", t.ID))
}

func (c *Client) request(ctx context.Context, method, path string, body io.Reader, headers map[string]string) (*http.Response, error) {
	req, err := http.NewRequestWithContext(ctx, method, strings.TrimRight(c.e.URL, "/")+"/v1/transfers"+path, body)
	if err != nil {
		return nil, err
	}
	req.Header.Set("Authorization", "Bearer "+c.e.Token)
	for key, value := range headers {
		req.Header.Set(key, value)
	}
	res, err := c.http.Do(req)
	if err != nil {
		return nil, err
	}
	if res.StatusCode != http.StatusOK {
		raw, _ := io.ReadAll(io.LimitReader(res.Body, 256))
		res.Body.Close()
		return nil, fmt.Errorf("relay returned HTTP %d: %s", res.StatusCode, strings.TrimSpace(string(raw)))
	}
	return res, nil
}

func (c *Client) json(ctx context.Context, method, path string, body io.Reader, out any) error {
	res, err := c.request(ctx, method, path, body, nil)
	if err != nil {
		return err
	}
	defer res.Body.Close()
	return json.NewDecoder(io.LimitReader(res.Body, 128<<10)).Decode(out)
}

func (c *Client) Create(ctx context.Context, sender string) (Transfer, error) {
	body, _ := json.Marshal(map[string]string{"sender": sender})
	var t Transfer
	err := c.json(ctx, http.MethodPost, "", bytes.NewReader(body), &t)
	if err != nil {
		return t, err
	}
	if !validID(t.ID) || t.Scope != c.e.Scope || t.Sender != sender {
		return Transfer{}, errors.New("relay returned a different transfer")
	}
	return t, nil
}

func (c *Client) List(ctx context.Context) ([]Item, error) {
	var entries []Transfer
	if err := c.json(ctx, http.MethodGet, "", nil, &entries); err != nil {
		return nil, err
	}
	items := make([]Item, 0, len(entries))
	for _, t := range entries {
		item, err := c.item(t)
		if err != nil {
			items = append(items, Item{Transfer: Transfer{ID: t.ID, Sender: t.Sender, State: "invalid", Expires: t.Expires}})
			continue
		}
		items = append(items, item)
	}
	return items, nil
}

func (c *Client) Get(ctx context.Context, id string) (Item, error) {
	if !validID(id) {
		return Item{}, errors.New("invalid transfer ID")
	}
	var t Transfer
	if err := c.json(ctx, http.MethodGet, "/"+id, nil, &t); err != nil {
		return Item{}, err
	}
	if t.ID != id {
		return Item{}, errors.New("relay returned a different transfer")
	}
	return c.item(t)
}

func (c *Client) item(t Transfer) (Item, error) {
	if !validID(t.ID) || (t.Sender != Agent && t.Sender != Phone) {
		return Item{}, errors.New("invalid transfer record")
	}
	aead, err := c.cipher(t)
	if err != nil {
		return Item{}, err
	}
	m, err := openMetadata(aead, t)
	if err != nil {
		return Item{}, err
	}
	var delivery *Delivery
	if t.State == "delivered" {
		sealed, err := base64.RawURLEncoding.DecodeString(t.Receipt)
		if err != nil {
			return Item{}, err
		}
		raw, err := aead.Open(nil, nil, sealed, associated(t, -2))
		if err != nil {
			return Item{}, errors.New("delivery receipt failed authentication")
		}
		delivery = new(Delivery)
		if err := json.Unmarshal(raw, delivery); err != nil {
			return Item{}, err
		}
	}
	t.Metadata = ""
	t.Receipt = ""
	return Item{Transfer: t, File: m, Delivery: delivery}, nil
}

func (c *Client) Upload(ctx context.Context, id, path, name string) (Item, error) {
	if name == "" {
		name = filepath.Base(path)
	}
	if !validName(name) {
		return Item{}, errors.New("invalid file name")
	}
	item, err := c.Get(ctx, id)
	if err != nil {
		return Item{}, err
	}
	if item.State != "waiting" || item.Sender != c.e.Role {
		return Item{}, errors.New("transfer is unavailable for upload")
	}
	aead, err := c.cipher(item.Transfer)
	if err != nil {
		return Item{}, err
	}
	f, err := os.Open(path)
	if err != nil {
		return Item{}, err
	}
	defer f.Close()
	info, err := f.Stat()
	if err != nil {
		return Item{}, err
	}
	if !info.Mode().IsRegular() || info.Size() > MaxFile {
		return Item{}, errors.New("select a regular file up to 1 GiB")
	}
	digest := sha256.New()
	size, err := io.Copy(digest, io.LimitReader(f, MaxFile+1))
	if err != nil || size != info.Size() {
		return Item{}, errors.New("cannot read the source file at its original size")
	}
	if _, err := f.Seek(0, io.SeekStart); err != nil {
		return Item{}, err
	}
	m := Metadata{Name: name, Size: size, SHA256: hex.EncodeToString(digest.Sum(nil))}
	raw, _ := json.Marshal(m)
	headers := map[string]string{
		"Content-Type":      "application/octet-stream",
		"Pinky-Metadata":    base64.RawURLEncoding.EncodeToString(aead.Seal(nil, nil, raw, associated(item.Transfer, -1))),
		"Pinky-Object-Size": strconv.FormatInt(encryptedSize(size), 10),
	}
	reader, writer := io.Pipe()
	defer reader.Close()
	done := make(chan error, 1)
	go func() {
		err := encryptFile(writer, f, aead, item.Transfer, m)
		_ = writer.CloseWithError(err)
		done <- err
	}()
	res, err := c.request(ctx, http.MethodPut, "/"+id+"/object", reader, headers)
	_ = reader.Close()
	streamErr := <-done
	if err != nil {
		return Item{}, err
	}
	defer res.Body.Close()
	if streamErr != nil {
		return Item{}, streamErr
	}
	var t Transfer
	if err := json.NewDecoder(io.LimitReader(res.Body, 8192)).Decode(&t); err != nil {
		return Item{}, err
	}
	if t.ID != id || t.State != "ready" {
		return Item{}, errors.New("relay did not commit the expected transfer")
	}
	return c.item(t)
}

// Download verifies the complete file into a private, caller-owned staging
// path. The caller publishes it to its system destination, then acknowledges.
func (c *Client) Download(ctx context.Context, id, path string) (Metadata, error) {
	item, err := c.Get(ctx, id)
	if err != nil {
		return Metadata{}, err
	}
	if item.File == nil || item.Sender == c.e.Role {
		return Metadata{}, errors.New("transfer is unavailable for download")
	}
	aead, err := c.cipher(item.Transfer)
	if err != nil {
		return Metadata{}, err
	}
	res, err := c.request(ctx, http.MethodGet, "/"+id+"/object", nil, nil)
	if err != nil {
		return Metadata{}, err
	}
	defer res.Body.Close()
	f, err := os.OpenFile(path, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0o600)
	if err != nil {
		return Metadata{}, err
	}
	readErr := decryptFile(f, res.Body, aead, item.Transfer, *item.File)
	if err := errors.Join(readErr, f.Close()); err != nil {
		_ = os.Remove(path)
		return Metadata{}, err
	}
	return *item.File, nil
}

func (c *Client) Acknowledge(ctx context.Context, id string, delivery Delivery) (Item, error) {
	if !validName(delivery.Name) || delivery.Location == "" || len(delivery.Location) > 256 {
		return Item{}, errors.New("invalid delivery details")
	}
	item, err := c.Get(ctx, id)
	if err != nil {
		return Item{}, err
	}
	if item.Sender == c.e.Role {
		return Item{}, errors.New("only the recipient can acknowledge delivery")
	}
	aead, err := c.cipher(item.Transfer)
	if err != nil {
		return Item{}, err
	}
	raw, _ := json.Marshal(delivery)
	sealed := base64.RawURLEncoding.EncodeToString(aead.Seal(nil, nil, raw, associated(item.Transfer, -2)))
	body, _ := json.Marshal(map[string]string{"receipt": sealed})
	return c.finish(ctx, id, "ack", bytes.NewReader(body))
}

func (c *Client) Cancel(ctx context.Context, id string) (Item, error) {
	return c.finish(ctx, id, "cancel", nil)
}

func (c *Client) finish(ctx context.Context, id, op string, body io.Reader) (Item, error) {
	if !validID(id) {
		return Item{}, errors.New("invalid transfer ID")
	}
	var t Transfer
	if err := c.json(ctx, http.MethodPost, "/"+id+"/"+op, body, &t); err != nil {
		return Item{}, err
	}
	if t.ID != id {
		return Item{}, errors.New("relay returned a different transfer")
	}
	return c.item(t)
}
