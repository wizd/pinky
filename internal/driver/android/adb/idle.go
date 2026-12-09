package adb

import (
	"context"
	"errors"
	"fmt"
	"net"
	"time"
)

// Stopping another program's adb server. A server outlives the program
// that started it, and on macOS it keeps that program's Local Network
// access, or the lack of it: a server some tool started while Pinky was
// not running may reach no phone on the network, though Pinky does. Pinky
// stops such a server by itself only when nothing would notice
// (StopIdleServer): no phone on it is connected and ready, and no other
// program is connected to it. Android Studio's device list, scrcpy, `adb
// logcat`, `adb wait-for-device` and a connection through a forwarded
// port each hold a connection to the server while they run; a script that
// runs one adb command at a time does not, and its next command finds the
// server Pinky started. The person may stop any server (KillServer), as
// `adb kill-server` does.

// ErrServerHasPhones is StopIdleServer's error for a server with a phone
// that is connected and ready, or in recovery, sideload or rescue (an
// update being sideloaded): it leaves that one running.
var ErrServerHasPhones = errors.New("phones are connected to the adb server")

// ErrCannotTell is StopIdleServer's error when Pinky cannot tell whether
// the server is in use, as when it cannot read the server's connections:
// it leaves that one running.
var ErrCannotTell = errors.New("cannot tell whether the adb server is in use")

// StopIdleServer stops the server at the client's address, whoever started
// it, when nothing uses it, and waits until it no longer answers: it
// leaves running a server with a phone connected (ErrServerHasPhones), one
// another program is connected to (ErrServerInUse; Pinky's own
// connections do not count), and one it cannot tell about (ErrCannotTell):
// a server on another computer, more than one server process, or one whose
// connections it cannot read, as on Windows, where it reads no command
// lines. With no server running, it does nothing. A program may connect
// between the check and the stop; that one finds the server gone, as after
// `adb kill-server`.
func (c *Client) StopIdleServer(ctx context.Context) error {
	host, port, err := net.SplitHostPort(c.addr())
	if err != nil || !isLoopback(host) {
		return fmt.Errorf("%w: the server is not on this computer", ErrCannotTell)
	}
	phones, err := c.Devices(ctx)
	switch {
	case errors.Is(err, ErrServerNotRunning):
		return nil
	case err != nil:
		return fmt.Errorf("%w: listing its phones: %v", ErrCannotTell, err)
	}
	procs, err := serverProcesses(port)
	if err != nil {
		return fmt.Errorf("%w: listing the processes: %v", ErrCannotTell, err)
	}
	pid, err := idleServer(phones, procs, port, myPID(), sockets)
	if err != nil {
		return err
	}
	if err := c.kill(ctx); err != nil {
		return fmt.Errorf("adb: stopping the adb server (process %d): %w", pid, err)
	}
	if err := c.waitStopped(ctx, 5*time.Second); err != nil {
		return fmt.Errorf("adb: the adb server (process %d) did not stop: %w", pid, err)
	}
	return nil
}

// idleServer decides whether the server for port may stop, from the
// phones it has, the server processes for port (serverProcesses), and the
// TCP sockets of that process and of self (socketsOf): it returns the
// process, or why the server keeps running.
func idleServer(phones []DeviceEntry, procs []process, port string, self int,
	socketsOf func(server, self int) ([]sock, error)) (int, error) {
	n := 0
	for _, d := range phones {
		if !idleState(d.State) {
			n++
		}
	}
	if n > 0 {
		return 0, fmt.Errorf("%w (%d)", ErrServerHasPhones, n)
	}
	if len(procs) != 1 {
		return 0, fmt.Errorf("%w: %d adb server processes for port %s", ErrCannotTell, len(procs), port)
	}
	pid := procs[0].pid
	socks, err := socketsOf(pid, self)
	if err != nil {
		return 0, fmt.Errorf("%w: reading the connections of process %d: %v", ErrCannotTell, pid, err)
	}
	// Its connections count only once it is the process that listens on the
	// port. On macOS a server that listens on every address (started with
	// -a) is not seen listening (parseLsof), and keeps running.
	if l, ok := listener(socks, port); !ok || l != pid {
		return 0, fmt.Errorf("%w: process %d is not seen listening on port %s", ErrCannotTell, pid, port)
	}
	if n := otherClients(socks, pid, self); n > 0 {
		return 0, fmt.Errorf("%w (%d connection(s) from other processes)", ErrServerInUse, n)
	}
	return pid, nil
}

// idleState reports whether a phone in this state loses nothing when its
// server stops: it was not connected and ready anyway. A state adb may add
// later counts as in use.
func idleState(state string) bool {
	switch state {
	case StateOffline, StateUnauthorized, StateAuthorizing, StateConnecting, StateNoPerm:
		return true
	}
	return false
}

// KillServer stops the server at the client's address, whoever started it
// and whoever uses it, as `adb kill-server` does, and waits until it no
// longer answers: every phone and program on it loses its connection. With
// no server running, it does nothing.
func (c *Client) KillServer(ctx context.Context) error {
	if err := c.kill(ctx); err != nil {
		return fmt.Errorf("adb: stopping the adb server: %w", err)
	}
	if err := c.waitStopped(ctx, 5*time.Second); err != nil {
		return fmt.Errorf("adb: the adb server did not stop: %w", err)
	}
	return nil
}

// waitStopped waits, for at most d, until nothing answers at the client's
// address.
func (c *Client) waitStopped(ctx context.Context, d time.Duration) error {
	ctx, cancel := context.WithTimeout(ctx, d)
	defer cancel()
	for {
		if _, err := c.Version(ctx); errors.Is(err, ErrServerNotRunning) {
			return nil
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(50 * time.Millisecond):
		}
	}
}
