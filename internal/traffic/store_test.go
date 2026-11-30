package traffic

import (
	"bytes"
	"compress/flate"
	"compress/gzip"
	"compress/zlib"
	"io"
	"testing"
	"time"
)

// Bodies decompresses gzip and deflate, deflate both as HTTP means it (a
// zlib stream) and raw, as some servers send it. A body it cannot decode
// keeps its encoding, so that the gateway says what it is instead of
// showing its bytes, or nothing.
func TestStoreDecodesBodies(t *testing.T) {
	const text = `{"ok":true}`
	pack := func(w io.WriteCloser, buf *bytes.Buffer, s string) []byte {
		w.Write([]byte(s))
		w.Close()
		return buf.Bytes()
	}
	var gz, empty, zl, raw bytes.Buffer
	gzipped := pack(gzip.NewWriter(&gz), &gz, text)
	emptyGzip := pack(gzip.NewWriter(&empty), &empty, "")
	zlibbed := pack(zlib.NewWriter(&zl), &zl, text)
	fw, _ := flate.NewWriter(&raw, flate.DefaultCompression)
	rawDeflate := pack(fw, &raw, text)
	// A gzip header with no DEFLATE stream after it.
	brokenGzip := append(gzipped[:10:10], 0xff, 0xff, 0xff)
	for _, c := range []struct {
		name, enc string
		body      []byte
		want      string // the body as read
		wantEnc   string // the encoding it is still in
	}{
		{"plain", "", []byte(text), text, ""},
		{"identity", "identity", []byte(text), text, ""},
		{"gzip", "gzip", gzipped, text, ""},
		{"empty gzip", "gzip", emptyGzip, "", ""},
		{"zlib deflate", "deflate", zlibbed, text, ""},
		{"raw deflate", "Deflate", rawDeflate, text, ""},
		{"br", "br", []byte("\x1b\x0f\x00\xf8"), "\x1b\x0f\x00\xf8", "br"},
		{"broken gzip header", "gzip", []byte("not gzip"), "not gzip", "gzip"},
		{"broken gzip data", "gzip", brokenGzip, string(brokenGzip), "gzip"},
		{"broken deflate", "deflate", []byte{0xff, 0xff, 0xff, 0xff}, "\xff\xff\xff\xff", "deflate"},
	} {
		s := NewStore(0, 0)
		id := s.Add(Request{Device: "pixel", Start: time.Now()}, Bodies{Response: c.body, ResponseEncoding: c.enc})
		b, err := s.Bodies("pixel", id, BodyMax)
		if err != nil {
			t.Fatal(err)
		}
		if string(b.Response) != c.want || b.ResponseEncoding != c.wantEnc {
			t.Errorf("%s: %q in %q, want %q in %q", c.name, b.Response, b.ResponseEncoding, c.want, c.wantEnc)
		}
	}
}
