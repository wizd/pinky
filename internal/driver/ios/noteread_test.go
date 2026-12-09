package ios

import (
	"bytes"
	"context"
	"errors"
	"log/slog"
	"strings"
	"testing"
	"time"
)

func TestNoteRead(t *testing.T) {
	var buf bytes.Buffer
	d := &Device{log: slog.New(slog.NewTextHandler(&buf, nil))}
	d.info.ID = "phone"
	ctx := context.Background()
	quick := ObserveStats{Source: "remoteax", Elements: 12, Complete: true}

	d.noteRead(ctx, 400*time.Millisecond, quick, nil)
	if buf.Len() != 0 {
		t.Errorf("a quick read was logged: %s", buf.String())
	}

	slow := quick
	slow.Trace = []string{"0s input 1.2s ago, trusted true", "4.1s walk: 12 elements, err <nil>"}
	d.noteRead(ctx, 5*time.Second, slow, nil)
	if got := buf.String(); !strings.Contains(got, "total=5s") || !strings.Contains(got, "walk: 12 elements") {
		t.Errorf("slow read logged as %q; want its total and trace", got)
	}

	buf.Reset()
	failed := ObserveStats{Source: "inspector", RAXError: errors.New("remote accessibility: no answer within 5s")}
	d.noteRead(ctx, time.Second, failed, nil)
	if got := buf.String(); !strings.Contains(got, "remoteax_err") || !strings.Contains(got, "no answer within 5s") {
		t.Errorf("a read without remoteAXService logged as %q; want why", got)
	}

	buf.Reset()
	cancelled, cancel := context.WithCancel(ctx)
	cancel()
	d.noteRead(cancelled, 10*time.Second, failed, context.Canceled)
	if buf.Len() != 0 {
		t.Errorf("a read the caller gave up on was logged: %s", buf.String())
	}
}

func TestNoteReadSamples(t *testing.T) {
	var buf bytes.Buffer
	d := &Device{log: slog.New(slog.NewTextHandler(&buf, nil))}
	d.info.ID, d.info.Connection = "phone", "wifi"
	ctx := context.Background()
	read := ObserveStats{Source: "remoteax", Elements: 24, Complete: true, Walk: 700 * time.Millisecond,
		Shot: 1200 * time.Millisecond, ShotFrom: "video", OCR: 300 * time.Millisecond,
		Capture: "after the app", CaptureWait: 40 * time.Millisecond,
		Trace: []string{"0s input 9s ago, trusted false", "700ms walk: 24 elements, err <nil>"}}

	d.noteRead(ctx, 900*time.Millisecond, read, nil)
	if buf.Len() != 0 {
		t.Errorf("a read under %v was logged: %s", sampleRead, buf.String())
	}

	d.noteRead(ctx, 2*time.Second, read, nil)
	got := buf.String()
	for _, want := range []string{"connection=wifi", "total=2s", "walk=700ms", "picture=1.2s", "from=video", "ocr=300ms",
		`capture="after the app"`, "capture_wait=40ms", "walk: 24 elements"} {
		if !strings.Contains(got, want) {
			t.Errorf("a read of 2s logged as %q; want %s in it", got, want)
		}
	}

	buf.Reset()
	d.noteRead(ctx, 2*time.Second, read, nil)
	if buf.Len() != 0 {
		t.Errorf("a second read of 2s within %v was logged: %s", sampleEvery, buf.String())
	}
	d.noteRead(ctx, 4*time.Second, read, nil)
	if !strings.Contains(buf.String(), "total=4s") {
		t.Errorf("a read of 4s right after a sample logged as %q; want it logged", buf.String())
	}

	buf.Reset()
	d.mu.Lock()
	d.sampledAt = time.Now().Add(-sampleEvery)
	d.mu.Unlock()
	d.noteRead(ctx, 2*time.Second, read, nil)
	if !strings.Contains(buf.String(), "total=2s") {
		t.Errorf("a read of 2s %v after the last sample logged as %q; want it logged", sampleEvery, buf.String())
	}
}

func TestReadParts(t *testing.T) {
	p := readParts{ready: 3 * time.Millisecond, tree: 1950 * time.Millisecond, lock: 120 * time.Millisecond,
		display: 80 * time.Millisecond, asked: 300 * time.Millisecond, app: 1960 * time.Millisecond, done: 2050 * time.Millisecond}
	got := p.String()
	for _, want := range []string{"session 3ms", "tree 1.95s", "lock state 120ms", "display info 80ms", "capture asked 300ms",
		"app 1.96s", "all 2.05s"} {
		if !strings.Contains(got, want) {
			t.Errorf("parts read as %q; want %s in it", got, want)
		}
	}
	if strings.Contains(got, "picture") {
		t.Errorf("parts of a read without a picture read as %q", got)
	}
	p.picture = 2030 * time.Millisecond
	if got := p.String(); !strings.Contains(got, "app 1.96s, picture 2.03s, all 2.05s") {
		t.Errorf("parts of a read with a picture read as %q", got)
	}
}
