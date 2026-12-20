package netmux

import (
	"bytes"
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/tls"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/pem"
	"io"
	"math/big"
	"net"
	"net/netip"
	"os"
	"path/filepath"
	"testing"
	"time"

	goios "github.com/danielpaulus/go-ios/ios"
	"howett.net/plist"
)

// testCert makes a self-signed certificate and its key, PEM-encoded as a
// pair record holds them.
func testCert(t *testing.T, name string) (certPEM, keyPEM []byte) {
	t.Helper()
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	tmpl := &x509.Certificate{
		SerialNumber: big.NewInt(1),
		Subject:      pkix.Name{CommonName: name},
		NotBefore:    time.Now().Add(-time.Hour),
		NotAfter:     time.Now().Add(time.Hour),
	}
	der, err := x509.CreateCertificate(rand.Reader, tmpl, tmpl, &key.PublicKey, key)
	if err != nil {
		t.Fatal(err)
	}
	kder, err := x509.MarshalECPrivateKey(key)
	if err != nil {
		t.Fatal(err)
	}
	return pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: der}),
		pem.EncodeToMemory(&pem.Block{Type: "EC PRIVATE KEY", Bytes: kder})
}

// fakeLockdown is lockdown on a phone, or something in its place, on the
// other end of a pipe.
type fakeLockdown struct {
	refuse  bool   // StartSession fails, as for another computer's HostID
	plain   bool   // the session goes on without TLS
	cert    []byte // the certificate and key its TLS shows
	key     []byte
	udid    string // the UDID it gives in the session
	request bool   // whether it got any request
}

func (f *fakeLockdown) serve(t *testing.T, c net.Conn) {
	defer c.Close()
	codec := goios.NewPlistCodec()
	var rw io.ReadWriter = c
	read := func() map[string]any {
		b, err := codec.Decode(rw)
		if err != nil {
			return nil
		}
		var m map[string]any
		if _, err := plist.Unmarshal(b, &m); err != nil {
			t.Errorf("lockdown got %q: %v", b, err)
			return nil
		}
		f.request = true
		return m
	}
	write := func(m map[string]any) {
		b, err := codec.Encode(m)
		if err != nil {
			t.Error(err)
			return
		}
		rw.Write(b)
	}
	req := read()
	if req == nil {
		return
	}
	if req["Request"] != "StartSession" {
		t.Errorf("first request %v, want StartSession", req["Request"])
		return
	}
	if f.refuse {
		write(map[string]any{"Request": "StartSession", "Error": "InvalidHostID"})
		return
	}
	write(map[string]any{"Request": "StartSession", "SessionID": "SESSION", "EnableSessionSSL": !f.plain})
	if !f.plain {
		pair, err := tls.X509KeyPair(f.cert, f.key)
		if err != nil {
			t.Error(err)
			return
		}
		tc := tls.Server(c, &tls.Config{Certificates: []tls.Certificate{pair}})
		if tc.Handshake() != nil {
			return
		}
		rw = tc
	}
	for {
		req := read()
		if req == nil {
			return
		}
		switch req["Request"] {
		case "GetValue":
			write(map[string]any{"Request": "GetValue", "Key": req["Key"], "Value": f.udid})
		case "StopSession":
			write(map[string]any{"Request": "StopSession"})
		}
	}
}

// TestVerifySession: lockdown is the phone when it takes a session with
// the phone's pair record, over TLS with the phone's certificate, and gives
// its UDID there (#377); not when it refuses the session, goes on without
// TLS, shows another certificate, gives another UDID, or the record has
// no device certificate to check it against, in which case it is not even
// asked.
func TestVerifySession(t *testing.T) {
	hostCert, hostKey := testCert(t, "host")
	devCert, devKey := testCert(t, "device")
	otherCert, otherKey := testCert(t, "someone else")
	rec := goios.PairRecord{HostID: testHostID, SystemBUID: "BUID", HostCertificate: hostCert, HostPrivateKey: hostKey, DeviceCertificate: devCert}
	noDevice := rec
	noDevice.DeviceCertificate = nil
	for _, c := range []struct {
		name    string
		rec     goios.PairRecord
		f       fakeLockdown
		want    bool
		request bool
	}{
		{"the phone", rec, fakeLockdown{cert: devCert, key: devKey, udid: "IPHONE"}, true, true},
		{"its UDID with spaces", rec, fakeLockdown{cert: devCert, key: devKey, udid: " IPHONE\n"}, true, true},
		{"another UDID", rec, fakeLockdown{cert: devCert, key: devKey, udid: "OTHER"}, false, true},
		{"another certificate", rec, fakeLockdown{cert: otherCert, key: otherKey, udid: "IPHONE"}, false, true},
		{"no TLS", rec, fakeLockdown{plain: true, udid: "IPHONE"}, false, true},
		{"refuses the session", rec, fakeLockdown{refuse: true}, false, true},
		{"no device certificate", noDevice, fakeLockdown{plain: true, udid: "IPHONE"}, false, false},
	} {
		t.Run(c.name, func(t *testing.T) {
			client, server := net.Pipe()
			deadline := time.Now().Add(5 * time.Second)
			client.SetDeadline(deadline)
			server.SetDeadline(deadline)
			f := c.f
			done := make(chan struct{})
			go func() { defer close(done); f.serve(t, server) }()
			if got := verifySession(client, c.rec, "IPHONE"); got != c.want {
				t.Errorf("verifySession = %v, want %v", got, c.want)
			}
			<-done
			if f.request != c.request {
				t.Errorf("lockdown asked: %v, want %v", f.request, c.request)
			}
		})
	}
}

// TestVerifyLockdownRecord: verifyLockdown reads the whole pair record,
// from PairDir when usbmuxd does not answer, and does not dial at all for
// a record without a device certificate or a phone without a record.
func TestVerifyLockdownRecord(t *testing.T) {
	m := New("unix:///nonexistent", nil)
	m.PairDir = t.TempDir()
	hostCert, hostKey := testCert(t, "host")
	devCert, _ := testCert(t, "device")
	rec := goios.PairRecord{HostID: testHostID, HostCertificate: hostCert, HostPrivateKey: hostKey, DeviceCertificate: devCert, WiFiMACAddress: "08:87:c7:2a:8a:db"}
	var buf bytes.Buffer
	if err := plist.NewEncoder(&buf).Encode(rec); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(m.PairDir, "IPHONE.plist"), buf.Bytes(), 0o600); err != nil {
		t.Fatal(err)
	}
	got, err := m.pairRecord("IPHONE")
	if err != nil || !bytes.Equal(got.DeviceCertificate, devCert) || got.HostID != testHostID {
		t.Fatalf("pairRecord = %+v, %v", got, err)
	}
	if info, err := m.readPair("IPHONE"); err != nil || info.HostID != testHostID || info.WiFiMAC != "08:87:c7:2a:8a:db" {
		t.Errorf("readPair = %+v, %v", info, err)
	}
	rec.DeviceCertificate = nil
	buf.Reset()
	if err := plist.NewEncoder(&buf).Encode(rec); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(m.PairDir, "BARE.plist"), buf.Bytes(), 0o600); err != nil {
		t.Fatal(err)
	}
	// An address nothing could answer at in time: were it dialed, the
	// context, done already, would end it, and it says false either way;
	// what matters is that neither returns true.
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	addr := netip.MustParseAddr("192.0.2.1")
	for _, id := range []string{"BARE", "MISSING"} {
		if m.verifyLockdown(ctx, addr, id) {
			t.Errorf("verifyLockdown(%s) = true", id)
		}
	}
	var none *Mux
	if none.verifyLockdown(ctx, addr, "IPHONE") {
		t.Error("a nil Mux verified a phone")
	}
}
