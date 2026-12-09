package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"log/slog"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/DIYgod/pinky/internal/api"
	"github.com/DIYgod/pinky/internal/driver"
	"github.com/DIYgod/pinky/internal/driver/android"
	"github.com/DIYgod/pinky/internal/driver/android/companion"
)

// bundledCompanion is the companion APK Pinky installs and its build, 0
// when the APK's version can't be read.
func bundledCompanion() (string, int, error) {
	apk, err := android.FindCompanionAPK()
	if err != nil {
		return "", 0, err
	}
	_, v, err := companion.APKVersion(apk)
	if err != nil {
		return apk, 0, nil
	}
	return apk, v.Code, nil
}

// companionUsage is what `pinky companion -h` prints, and what a command
// line the command cannot use ends with.
const companionUsage = `Usage: pinkyctl companion install [-replace] [phone id or name]

Installs or updates Pinky on an Android phone, Pinky's app for Android
phones, which reads the screen much faster than uiautomator. Pinky never
installs it on its own; with Update automatically on, the app updates an
installed one while the phone is free.

Android can't update a build signed with another key, such as one built
from the source. -replace removes it, which deletes its data on the phone
(saved API keys, scheduled tasks, Activity, Memory and settings), and
installs this one, once the phone took this one over USB. It removes
nothing where that build is newer than this one: Android refuses an older
build before anything else, so Pinky can't check that this one would
install. Uninstall that one on the phone, then run this again.
`

// companionUsageError ends `pinky companion` with the exit status of a
// usage error, 2, after saying why, if it has a why, and printing its
// usage, as `pinky task` does.
func companionUsageError(why string) error {
	if why != "" {
		fmt.Fprintf(os.Stderr, "pinky companion: %s\n\n", why)
	}
	fmt.Fprint(os.Stderr, companionUsage)
	return &exitError{code: 2}
}

// runCompanion is `pinky companion install [-replace] [phone]`: it installs
// or updates Pinky on the phone, which reads the screen much faster than
// uiautomator. Pinky never installs it on its own; with Update
// automatically on, the app updates an installed one while the phone is
// free (docs/notes/updates.md). A build signed with another key it replaces
// only with -replace, as removing it deletes the app's data on the phone,
// and not even then one that is newer than this one (companionInstallError).
func runCompanion(args []string) error {
	if len(args) > 0 {
		switch args[0] {
		case "help", "-h", "-help", "--help":
			fmt.Fprint(os.Stdout, companionUsage)
			return nil
		}
	}
	if len(args) == 0 {
		return companionUsageError("it needs a command: install")
	}
	if args[0] != "install" {
		return companionUsageError(fmt.Sprintf("it has no command %q: install is the one", args[0]))
	}
	fs := flag.NewFlagSet("pinky companion install", flag.ContinueOnError)
	fs.Usage = func() { fmt.Fprint(fs.Output(), companionUsage) }
	replace := fs.Bool("replace", false, "remove a build signed with another key, and its data on the phone, and install this one")
	if err := fs.Parse(args[1:]); err != nil {
		if errors.Is(err, flag.ErrHelp) {
			return err
		}
		return &exitError{code: 2} // the flag package said why
	}
	if fs.NArg() > 1 {
		return companionUsageError(fmt.Sprintf("install takes one phone at most, not %q", fs.Arg(1)))
	}
	apk, err := android.FindCompanionAPK()
	if err != nil {
		return fmt.Errorf("%w (build it with `make companion`, or set PINKY_COMPANION_APK)", err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Minute)
	defer cancel()
	logPath := ""
	if dirs, err := api.DefaultDirs(); err == nil && dirs.Ensure() == nil {
		logPath = filepath.Join(dirs.Data, "pinky.log")
	}
	cfg, closeLog := companionConfig(logPath, os.Stderr)
	defer closeLog()
	p := android.NewProvider(cfg)
	infos, err := p.List(ctx)
	if err != nil {
		return err
	}
	info, err := pickAndroid(infos, fs.Arg(0))
	if err != nil {
		return err
	}
	dev, err := p.OpenDevice(ctx, info.ID)
	if err != nil {
		return err
	}
	defer dev.Close()
	fmt.Printf("Installing %s on %s. If the phone asks whether to scan or allow the app (Google Play Protect), answer on the phone.\n", apk, info.Name)
	if *replace {
		res, err := dev.ReplaceCompanion(ctx)
		if res.Removed {
			fmt.Printf("Removed Pinky from %s, and its data with it, and then this build did not install: run this again, or install the APK on the phone by hand.\n", info.Name)
		}
		if err != nil {
			return companionInstallError(err, info.Name, true)
		}
		fmt.Println(replaceOutcome(res, info.Name))
	} else {
		res, err := dev.SetUpCompanion(ctx, false)
		if err != nil {
			return companionInstallError(err, info.Name, false)
		}
		if res.Installed {
			fmt.Printf("Installed Pinky on %s and checked that its service comes on.\n", info.Name)
		} else {
			fmt.Printf("%s already has this build of Pinky, and its service comes on.\n", info.Name)
		}
	}
	fmt.Println("Pinky turns the service on only while an agent works on the phone, and off again afterwards.")
	return nil
}

// replaceOutcome says what a -replace that succeeded on phone did. Where it
// removed nothing, as the app took this build in place after all or had it
// already, it says that the app's data is kept: the person ran -replace
// ready for the data to go.
func replaceOutcome(res driver.CompanionReplace, phone string) string {
	switch {
	case res.Replaced:
		return fmt.Sprintf("Replaced Pinky on %s, which was signed with another key, which deleted its data on the phone, and checked that its service comes on.", phone)
	case res.From == "":
		return fmt.Sprintf("Installed Pinky on %s and checked that its service comes on.", phone)
	case res.To == res.From:
		return fmt.Sprintf("%s already has this build of Pinky, and its service comes on. Nothing was removed: its data on the phone is kept.", phone)
	}
	return fmt.Sprintf("Updated Pinky on %s in place, as it needed no reinstall, so its data on the phone is kept, and checked that its service comes on.", phone)
}

// companionInstallError adds to the error of an install on phone, with
// -replace or without, what the person does about it: a build signed with
// another key that is newer than this one, which nothing Pinky does
// replaces (driver.ErrNewerElsewhere), they uninstall on the phone; one
// that -replace replaces they replace with it (driver.ErrNeedsReplace).
func companionInstallError(err error, phone string, replace bool) error {
	switch {
	case errors.Is(err, driver.ErrNewerElsewhere):
		return fmt.Errorf("%w\n\n%s has a newer Pinky, signed with another key, as a build from newer source can be. "+
			"Android won't replace it with an older build, so Pinky can't check that this one would install, and removed nothing. "+
			"To switch to this build, uninstall Pinky on the phone, which deletes its data there "+
			"(saved API keys, scheduled tasks, Activity, Memory and settings), then run this again.", err, phone)
	case errors.Is(err, driver.ErrNeedsReplace) && !replace:
		return fmt.Errorf("%w; run it again with -replace to remove it, which deletes its data on the phone, and install this one", err)
	}
	return err
}

// companionConfig is the Android driver's configuration for `pinky
// companion install`. What the driver keeps in the log at any level
// (Config.Infof), such as the line about what the install, update or
// reinstall did, goes to the app's log at logPath, pinky.log in Pinky's
// data folder, which Send Feedback attaches, and to fallback when that
// can't be opened. The log is appended to, never started over: the app may
// be writing to it. closeLog closes it.
func companionConfig(logPath string, fallback io.Writer) (cfg android.Config, closeLog func()) {
	w, closeLog := fallback, func() {}
	if logPath != "" {
		if f, err := os.OpenFile(logPath, os.O_WRONLY|os.O_CREATE|os.O_APPEND, 0o600); err == nil {
			w, closeLog = f, func() { _ = f.Close() }
		}
	}
	log := slog.New(slog.NewTextHandler(w, nil))
	cfg.Infof = func(format string, args ...any) {
		log.Info(fmt.Sprintf(format, args...), "platform", "android", "command", "pinky companion install")
	}
	return cfg, closeLog
}

// pickAndroid finds the phone a command names, or the only one online.
func pickAndroid(infos []driver.Info, want string) (driver.Info, error) {
	var online, names []string
	var match []driver.Info
	for _, in := range infos {
		if in.State != driver.StateOnline {
			continue
		}
		online = append(online, in.ID)
		names = append(names, fmt.Sprintf("%s (%s)", in.Name, in.ID))
		if want == "" || in.ID == want || strings.EqualFold(in.Name, want) {
			match = append(match, in)
		}
	}
	switch {
	case len(online) == 0:
		return driver.Info{}, errors.New("no Android phone is online; plug one in with USB debugging on")
	case len(match) == 1:
		return match[0], nil
	case len(match) == 0:
		return driver.Info{}, fmt.Errorf("no online Android phone is %q; online: %s", want, strings.Join(names, ", "))
	}
	return driver.Info{}, fmt.Errorf("several Android phones are online; name one: %s", strings.Join(names, ", "))
}
