//go:build darwin || linux

package adb

import (
	"bufio"
	"context"
	"errors"
	"io"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"testing"
	"time"
)

// TestStopIdleServer: a server another program started (as adb's own
// start-server starts one) stops only while nothing uses it: not with a
// phone connected, nor while another program holds a connection, and
// Pinky's own connection does not count. KillServer, the person's say-so,
// stops it all the same.
func TestStopIdleServer(t *testing.T) {
	t.Setenv("ADB_SERVER_SOCKET", "")
	t.Setenv("ANDROID_ADB_SERVER_ADDRESS", "")
	port := freePort(t)
	t.Setenv("ANDROID_ADB_SERVER_PORT", port)
	t.Setenv("PINKY_HOME", t.TempDir())
	t.Setenv("PINKY_FAKE_ADB", "1")
	t.Setenv("PINKY_FAKE_ADB_VERSION", "37.0.0-fake")
	phones := filepath.Join(t.TempDir(), "devices")
	t.Setenv("PINKY_FAKE_ADB_DEVICES", phones)
	adb := fakeADB(t, t.TempDir())
	ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
	defer cancel()
	c := &Client{}
	t.Cleanup(func() { c.kill(context.Background()) })
	setPhones := func(s string) {
		if err := os.WriteFile(phones, []byte(s), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	const emulator = "emulator-5554\tdevice product:sdk_gphone64_arm64 model:sdk_gphone64_arm64 device:emu64a transport_id:1\n"
	stop := func() error {
		// lsof may take longer than it may on a busy computer: ask again.
		var err error
		for range 3 {
			if err = c.StopIdleServer(ctx); !errors.Is(err, ErrCannotTell) {
				return err
			}
		}
		return err
	}

	startOthersServer(t, adb, port)
	setPhones(emulator)
	if err := stop(); !errors.Is(err, ErrServerHasPhones) {
		t.Fatalf("StopIdleServer with a phone connected: %v, want ErrServerHasPhones", err)
	}
	if !c.alive(ctx) {
		t.Fatal("the server with a phone stopped")
	}

	// Only a phone that is gone; another program holds a connection, and so
	// does Pinky.
	setPhones("192.168.1.42:5555\toffline\n")
	hold := holdServer(t, adb)
	mine, err := net.Dial("tcp", ServerAddr())
	if err != nil {
		t.Fatal(err)
	}
	defer mine.Close()
	if err := stop(); !errors.Is(err, ErrServerInUse) {
		t.Fatalf("StopIdleServer with another program connected: %v, want ErrServerInUse", err)
	}
	if !c.alive(ctx) {
		t.Fatal("the server in use stopped")
	}
	hold.Process.Kill()
	hold.Wait()
	// The server's side of the connection closes a moment later.
	deadline := time.Now().Add(5 * time.Second)
	for {
		err = stop()
		if !errors.Is(err, ErrServerInUse) || time.Now().After(deadline) {
			break
		}
		time.Sleep(100 * time.Millisecond)
	}
	if err != nil {
		t.Fatalf("StopIdleServer with only Pinky connected: %v", err)
	}
	if c.alive(ctx) {
		t.Fatal("after StopIdleServer, the server answers")
	}
	// Nothing runs: nothing to stop.
	if err := c.StopIdleServer(ctx); err != nil {
		t.Errorf("StopIdleServer without a server: %v", err)
	}

	// The person asks: a server with a phone, and a program on it, stops.
	startOthersServer(t, adb, port)
	setPhones(emulator)
	holdServer(t, adb)
	if err := c.KillServer(ctx); err != nil {
		t.Fatalf("KillServer: %v", err)
	}
	if c.alive(ctx) {
		t.Fatal("after KillServer, the server answers")
	}
	if err := c.KillServer(ctx); err != nil {
		t.Errorf("KillServer without a server: %v", err)
	}
}

// startOthersServer starts the fake adb's server on port as adb's own
// start-server starts one, for another program: "adb" for the program,
// the pipe at 4.
func startOthersServer(t *testing.T, adb, port string) {
	t.Helper()
	r, w, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	null, err := os.Open(os.DevNull)
	if err != nil {
		t.Fatal(err)
	}
	cmd := &exec.Cmd{Path: adb, Args: []string{"adb", "-L", "tcp:" + port, "fork-server", "server", "--reply-fd", "4"},
		ExtraFiles: []*os.File{null, w}}
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	w.Close()
	null.Close()
	done := make(chan struct{})
	go func() { cmd.Wait(); close(done) }()
	t.Cleanup(func() { cmd.Process.Kill(); <-done })
	var b [3]byte
	if _, err := io.ReadFull(r, b[:]); err != nil || string(b[:]) != "OK\n" {
		t.Fatalf("the other program's server: %q %v", b, err)
	}
	r.Close()
}

// holdServer has another program connect to the server and hold the
// connection, as Android Studio does, until the test ends or kills it.
func holdServer(t *testing.T, adb string) *exec.Cmd {
	t.Helper()
	hold := exec.Command(adb, "pinky-hold", ServerAddr())
	out, err := hold.StdoutPipe()
	if err != nil {
		t.Fatal(err)
	}
	if err := hold.Start(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { hold.Process.Kill(); hold.Wait() })
	if line, err := bufio.NewReader(out).ReadString('\n'); err != nil || line == "" {
		t.Fatalf("the other program did not connect: %q %v", line, err)
	}
	return hold
}
