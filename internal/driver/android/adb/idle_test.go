package adb

import (
	"errors"
	"net/netip"
	"testing"
)

// TestIdleServer: a server may stop only with no phone connected and
// ready (or sideloading), as its one process, listening on its port, with
// no connection from another program; Pinky's own connections and the
// server's own to phones do not count. Any doubt keeps it running.
func TestIdleServer(t *testing.T) {
	const server, self, port = 100, 200, "5038"
	ap := netip.MustParseAddrPort
	listen := sock{pid: server, listen: true, local: ap("127.0.0.1:5038")}
	listen6 := sock{pid: server, listen: true, local: ap("[::1]:5038")}
	mine := []sock{
		{pid: self, local: ap("127.0.0.1:50002"), remote: ap("127.0.0.1:5038")},
		{pid: server, local: ap("127.0.0.1:5038"), remote: ap("127.0.0.1:50002")},
	}
	toPhone := sock{pid: server, local: ap("192.168.1.10:51000"), remote: ap("192.168.1.42:5555")}
	other := sock{pid: server, local: ap("127.0.0.1:5038"), remote: ap("127.0.0.1:50001")}
	one := []process{{pid: server, command: "adb -L tcp:5038 fork-server server --reply-fd 4"}}
	idle := []DeviceEntry{{Serial: "192.168.1.42:5555", State: StateOffline}, {Serial: "R58M", State: StateUnauthorized},
		{Serial: "adb-R58M-x._adb-tls-connect._tcp", State: StateConnecting}, {Serial: "Q1", State: StateAuthorizing},
		{Serial: "1-1", State: StateNoPerm}}
	join := func(s ...any) []sock {
		var out []sock
		for _, x := range s {
			switch v := x.(type) {
			case sock:
				out = append(out, v)
			case []sock:
				out = append(out, v...)
			}
		}
		return out
	}
	for _, tc := range []struct {
		name    string
		phones  []DeviceEntry
		procs   []process
		socks   []sock
		sockErr error
		want    error // nil: it may stop
	}{
		{"idle", idle, one, join(listen, listen6, mine, toPhone), nil, nil},
		{"no phones, no connections", nil, one, join(listen), nil, nil},
		{"a phone", []DeviceEntry{{Serial: "R58M", State: StateDevice}}, one, join(listen), nil, ErrServerHasPhones},
		{"an emulator", append(idle, DeviceEntry{Serial: "emulator-5554", State: StateDevice}), one, join(listen), nil, ErrServerHasPhones},
		{"sideloading", []DeviceEntry{{Serial: "R58M", State: StateSideload}}, one, join(listen), nil, ErrServerHasPhones},
		{"in recovery", []DeviceEntry{{Serial: "R58M", State: StateRecovery}}, one, join(listen), nil, ErrServerHasPhones},
		{"a state adb added later", []DeviceEntry{{Serial: "R58M", State: "host"}}, one, join(listen), nil, ErrServerHasPhones},
		{"another program", idle, one, join(listen, mine, other), nil, ErrServerInUse},
		{"no server process", idle, nil, join(listen), nil, ErrCannotTell},
		{"two server processes", idle, append(one, process{pid: 101}), join(listen), nil, ErrCannotTell},
		{"connections unreadable", idle, one, nil, errors.New("lsof: timed out"), ErrCannotTell},
		{"another process listens", idle, one, join(sock{pid: 999, listen: true, local: ap("127.0.0.1:5038")}), nil, ErrCannotTell},
		// lsof's "*:5038", left out (parseLsof): connections from other
		// computers would go unseen.
		{"listening on every address", idle, one, join(mine, other), nil, ErrCannotTell},
	} {
		t.Run(tc.name, func(t *testing.T) {
			asked := false
			pid, err := idleServer(tc.phones, tc.procs, port, self, func(s, me int) ([]sock, error) {
				asked = true
				if s != server || me != self {
					t.Errorf("sockets of %d and %d", s, me)
				}
				return tc.socks, tc.sockErr
			})
			if tc.want == nil {
				if err != nil || pid != server {
					t.Fatalf("idleServer = %d, %v; want %d", pid, err, server)
				}
				return
			}
			if !errors.Is(err, tc.want) {
				t.Fatalf("idleServer = %d, %v; want %v", pid, err, tc.want)
			}
			if errors.Is(tc.want, ErrServerHasPhones) && asked {
				t.Error("read the connections of a server with phones")
			}
		})
	}
}
