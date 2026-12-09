package video_test

import (
	"bytes"
	"errors"
	"image"
	"testing"

	"github.com/DIYgod/pinky/internal/driver"
	"github.com/DIYgod/pinky/internal/recording/recordingtest"
	"github.com/DIYgod/pinky/internal/video"
)

// TestKeep checks that the picture Keep kept converts as it was after the
// decoder went on to later pictures, and after a Flush, in software and
// with the platform's decoder.
func TestKeep(t *testing.T) {
	if err := video.Load(); err != nil {
		if errors.Is(err, video.ErrNotFound) {
			t.Skip(err)
		}
		t.Fatal(err)
	}
	pkts := recordingtest.Packets(driver.H264, recordingtest.H264())
	for _, c := range []struct {
		name     string
		software bool
	}{{"software", true}, {"default", false}} {
		t.Run(c.name, func(t *testing.T) {
			dec, err := video.NewDecoder(driver.H264, video.DecoderOptions{Software: c.software})
			if err != nil {
				t.Fatal(err)
			}
			defer dec.Close()
			if err := dec.Keep(); err == nil {
				t.Error("Keep before a picture succeeded")
			}
			if _, ok := dec.Kept(); ok {
				t.Error("Kept reports a picture before Keep")
			}
			if err := dec.ConvertKept(image.NewRGBA(image.Rect(0, 0, 96, 64))); err == nil {
				t.Error("ConvertKept before Keep succeeded")
			}

			const keep = 12 // the picture to keep, counting from 1
			var pics []*image.RGBA
			for _, p := range pkts {
				if err := dec.Send(p); err != nil {
					t.Fatal(err)
				}
				for {
					pic, ok, err := dec.Receive()
					if err != nil {
						t.Fatal(err)
					}
					if !ok {
						break
					}
					img := image.NewRGBA(image.Rect(0, 0, pic.Width, pic.Height))
					if err := dec.Convert(img); err != nil {
						t.Fatal(err)
					}
					if pics = append(pics, img); len(pics) == keep {
						if err := dec.Keep(); err != nil {
							t.Fatal(err)
						}
					}
				}
			}
			if len(pics) < keep+5 {
				t.Fatalf("decoded %d pictures, want at least %d", len(pics), keep+5)
			}
			if pic, ok := dec.Kept(); ok {
				t.Logf("kept a hardware picture: %v", pic.Hardware)
			}
			want, last := pics[keep-1], pics[len(pics)-1]
			if bytes.Equal(want.Pix, last.Pix) {
				t.Fatal("the test stream's pictures don't change")
			}
			convertKept := func(when string) {
				t.Helper()
				pic, ok := dec.Kept()
				if !ok || pic.Width != 96 || pic.Height != 64 {
					t.Fatalf("%s: Kept() = %+v, %v; want a 96x64 picture", when, pic, ok)
				}
				got := image.NewRGBA(image.Rect(0, 0, pic.Width, pic.Height))
				if err := dec.ConvertKept(got); err != nil {
					t.Fatalf("%s: %v", when, err)
				}
				if !bytes.Equal(got.Pix, want.Pix) {
					t.Errorf("%s: the kept picture is not picture %d", when, keep)
				}
			}
			convertKept("after the stream")
			dec.Flush()
			convertKept("after Flush")

			dec.Close()
			if err := dec.Keep(); err == nil {
				t.Error("Keep after Close succeeded")
			}
			if err := dec.ConvertKept(image.NewRGBA(image.Rect(0, 0, 96, 64))); err == nil {
				t.Error("ConvertKept after Close succeeded")
			}
		})
	}
}
