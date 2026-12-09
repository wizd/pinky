package ios

import (
	"bytes"
	"errors"
	"log/slog"
	"strings"
	"testing"

	"github.com/DIYgod/pinky/internal/driver/ios/cryptex"
)

// cryptexdFake is cryptexd's side of installCryptexOver: the cryptexes it
// lists. It notes in calls what it is asked to do.
type cryptexdFake struct {
	calls     *[]string
	installed []cryptex.RemoteCryptex
}

func (f cryptexdFake) ListCryptexes() ([]cryptex.RemoteCryptex, error) {
	*f.calls = append(*f.calls, "cryptexd list")
	return f.installed, nil
}

func (f cryptexdFake) UnmountImage() error {
	*f.calls = append(*f.calls, "cryptexd unmount")
	return nil
}

func (f cryptexdFake) MountImage(dir string) error {
	*f.calls = append(*f.calls, "cryptexd install "+dir)
	return nil
}

// imageMounterFake is the image mounter's side: the personalized images it
// lists, and how it fails.
type imageMounterFake struct {
	calls               *[]string
	images              [][]byte
	listErr, unmountErr error
}

func (f imageMounterFake) ListImages() ([][]byte, error) {
	*f.calls = append(*f.calls, "image mounter list")
	return f.images, f.listErr
}

func (f imageMounterFake) UnmountImage() error {
	*f.calls = append(*f.calls, "image mounter unmount")
	return f.unmountErr
}

func (f imageMounterFake) Close() error {
	*f.calls = append(*f.calls, "image mounter close")
	return nil
}

// TestInstallCryptexOver: what a cryptex install keeps, takes off first and
// leaves alone, by what cryptexd and the image mounter have mounted. A
// personalized image is taken off only when cryptexd lists no image, as it
// sits where the cryptex goes (GitHub issue #272); a look at the image
// mounter that fails is logged and does not stop the install.
func TestInstallCryptexOver(t *testing.T) {
	img := diskImage{Dir: "/x", Build: "27B52", Version: "27.2.52.0"}
	ddi := func(version string) cryptex.RemoteCryptex {
		return cryptex.RemoteCryptex{Identifier: ddiCryptex, Version: version}
	}
	other := cryptex.RemoteCryptex{Identifier: "com.example.other", Version: "1.0"}
	personalized := [][]byte{[]byte("a signature")}
	boom := errors.New("boom")
	const (
		taking = `level=INFO msg="iphone: taking off a personalized developer disk image to make room for the cryptex" images=1`
		noLook = `level=WARN msg="iphone: could not look for a personalized developer disk image; installing the cryptex anyway" err=boom`
	)
	for _, c := range []struct {
		name                         string
		cryptexes                    []cryptex.RemoteCryptex
		images                       [][]byte
		openErr, listErr, unmountErr error
		calls                        string
		want                         mountResult
		err                          error  // what the error is, if any
		says                         string // and what it says
		log                          string // the line logged, if any
	}{
		{
			name: "the same cryptex", cryptexes: []cryptex.RemoteCryptex{other, ddi("27.2.52.0")}, images: personalized,
			calls: "cryptexd list",
			want:  mountResult{How: mountCryptex, Already: true},
		},
		{
			name: "an older cryptex", cryptexes: []cryptex.RemoteCryptex{ddi("27.1.5228.8")}, images: personalized,
			calls: "cryptexd list, cryptexd unmount, cryptexd install /x",
			want:  mountResult{How: mountCryptex, Replaced: "27.1.5228.8"},
		},
		{
			name: "a newer cryptex", cryptexes: []cryptex.RemoteCryptex{ddi("28.0.1.0")}, images: personalized,
			calls: "cryptexd list",
			want:  mountResult{How: mountCryptex}, err: errNewerImageMounted,
		},
		{
			name: "a personalized image", cryptexes: []cryptex.RemoteCryptex{other}, images: personalized,
			calls: "cryptexd list, image mounter list, image mounter unmount, image mounter close, cryptexd install /x",
			want:  mountResult{How: mountCryptex, Replaced: mountPersonalized}, log: taking,
		},
		{
			name:  "no image",
			calls: "cryptexd list, image mounter list, image mounter close, cryptexd install /x",
			want:  mountResult{How: mountCryptex},
		},
		{
			name: "a personalized image that stays", images: personalized, unmountErr: boom,
			calls: "cryptexd list, image mounter list, image mounter unmount, image mounter close",
			want:  mountResult{How: mountCryptex}, err: errPersonalizedStays, says: errPersonalizedStays.Error() + "; taking it off: boom", log: taking,
		},
		{
			name: "no image mounter", images: personalized, openErr: boom,
			calls: "cryptexd list, cryptexd install /x",
			want:  mountResult{How: mountCryptex}, log: noLook,
		},
		{
			name: "no list from the image mounter", images: personalized, listErr: boom,
			calls: "cryptexd list, image mounter list, image mounter close, cryptexd install /x",
			want:  mountResult{How: mountCryptex}, log: noLook,
		},
	} {
		t.Run(c.name, func(t *testing.T) {
			var calls []string
			var buf bytes.Buffer
			log := slog.New(slog.NewTextHandler(&buf, nil))
			open := func() (personalizedMounter, error) {
				if c.openErr != nil {
					return nil, c.openErr
				}
				return imageMounterFake{calls: &calls, images: c.images, listErr: c.listErr, unmountErr: c.unmountErr}, nil
			}
			r, err := installCryptexOver(cryptexdFake{calls: &calls, installed: c.cryptexes}, open, img, log)
			if got := strings.Join(calls, ", "); got != c.calls {
				t.Errorf("calls: %s\nwant:  %s", got, c.calls)
			}
			if r != c.want {
				t.Errorf("result %+v, want %+v", r, c.want)
			}
			switch {
			case c.err == nil && err != nil:
				t.Errorf("error %v, want none", err)
			case c.err != nil && !errors.Is(err, c.err):
				t.Errorf("error %v, want %v", err, c.err)
			case c.says != "" && (err == nil || err.Error() != c.says):
				t.Errorf("error %v, want %q", err, c.says)
			}
			if out := strings.TrimSpace(buf.String()); (c.log == "" && out != "") || !strings.Contains(out, c.log) {
				t.Errorf("log:\n%s\nwant: %s", out, c.log)
			}
		})
	}
}
