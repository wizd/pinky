package ios

import (
	"bufio"
	"bytes"
	"context"
	"encoding/binary"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"maps"
	"net"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	goios "github.com/danielpaulus/go-ios/ios"
	dtx "github.com/danielpaulus/go-ios/ios/dtx_codec"
	"github.com/danielpaulus/go-ios/ios/nskeyedarchiver"
	"gvisor.dev/gvisor/pkg/buffer"
	"gvisor.dev/gvisor/pkg/tcpip"
	"gvisor.dev/gvisor/pkg/tcpip/adapters/gonet"
	"gvisor.dev/gvisor/pkg/tcpip/header"
	"gvisor.dev/gvisor/pkg/tcpip/network/ipv6"
	"gvisor.dev/gvisor/pkg/tcpip/stack"

	"github.com/DIYgod/pinky/internal/driver"
)

// The goodbye to remoteAXService and the cleanup of a session left on the
// phone (GitHub issue #283): a fake remoteAXService (raxPhone) reached
// straight (listenRAX) or through a real Tunnel whose far end is a network
// stack of the test's (tunnelPhone), and a fake process list and process
// control (fakeAXD).

const (
	raxTestPort  = 50001 // remoteAXService's port in the fake service list
	testAXAuditd = "/usr/libexec/axauditd"

	// testWait bounds how long a test waits for what should happen; only a
	// failure waits it out. It is generous: on a busy machine the race
	// detector slows the fakes' network stacks down to near a second for a
	// connection.
	testWait = 10 * time.Second
	// testHoldWait stands in for tunnelHoldWait where a test tells a Close
	// that ended as it should from one that sat out its wait.
	testHoldWait = 3 * testWait
)

// raxPhone is a fake remoteAXService. It answers deviceAPIVersion, takes
// clientNeedsAccessibility:, and on NO lets the session go as a phone does,
// by closing the connection, bye later (never while bye is negative). With
// answer set it first answers a NO that asks for an answer, as phones do.
// With ask set it asks the host hostAPIVersion, and goes on only once the
// host answered.
type raxPhone struct {
	// set before the phone serves
	answer    bool
	answerErr bool   // with answer: the answer to NO is an error
	onVersion func() // called as deviceAPIVersion arrives, before the answer

	mu     sync.Mutex
	bye    time.Duration
	ask    bool
	onNo   func() // called as NO arrives
	conns  []*raxPhoneConn
	events *eventLog // gets "connect" for each connection
	added  chan struct{}
}

func (p *raxPhone) setBye(d time.Duration) {
	p.mu.Lock()
	p.bye = d
	p.mu.Unlock()
}

// raxPhoneConn is one connection to the fake service.
type raxPhoneConn struct {
	c   net.Conn
	wmu sync.Mutex

	mu        sync.Mutex
	needs     []bool // clientNeedsAccessibility: arguments, in order
	version   string // the host's answer to hostAPIVersion, "" without one
	closing   bool   // the phone closes the connection
	hostFirst bool   // the host closed the connection while the phone held it

	gotYes   chan struct{} // closed when the first YES arrived
	gotNo    chan struct{} // closed when NO arrived
	answered chan struct{} // closed when the host answered hostAPIVersion
	ended    chan struct{} // closed when the connection ended, for the phone too
}

// raxPhoneSaw is what one connection saw, once it ended.
type raxPhoneSaw struct {
	needs     []bool
	version   string
	hostFirst bool
}

func (p *raxPhone) serve(c net.Conn) {
	pc := &raxPhoneConn{c: c, gotYes: make(chan struct{}), gotNo: make(chan struct{}), answered: make(chan struct{}), ended: make(chan struct{})}
	p.mu.Lock()
	p.conns = append(p.conns, pc)
	if p.added == nil {
		p.added = make(chan struct{})
	}
	close(p.added)
	p.added = make(chan struct{})
	ev := p.events
	p.mu.Unlock()
	if ev != nil {
		ev.add("connect")
	}
	defer close(pc.ended)
	defer c.Close()
	r := bufio.NewReader(c)
	for {
		msg, err := dtx.ReadMessage(r)
		if err != nil {
			pc.mu.Lock()
			if !pc.closing {
				pc.hostFirst = true
			}
			pc.mu.Unlock()
			return
		}
		if len(msg.Payload) == 0 {
			continue // an acknowledgement
		}
		if msg.ConversationIndex > 0 { // the host's answer to hostAPIVersion
			pc.mu.Lock()
			first := pc.version == ""
			pc.version = fmt.Sprint(msg.Payload[0])
			pc.mu.Unlock()
			if first {
				close(pc.answered)
			}
			continue
		}
		switch sel, _ := msg.Payload[0].(string); sel {
		case "deviceAPIVersion":
			if p.onVersion != nil {
				p.onVersion()
			}
			pc.reply(msg, uint64(26))
		case "clientNeedsAccessibility:":
			yes, err := needsArg(msg)
			if err != nil {
				panic(err)
			}
			pc.mu.Lock()
			firstYes := yes && !slices.Contains(pc.needs, true)
			pc.needs = append(pc.needs, yes)
			pc.mu.Unlock()
			if firstYes {
				close(pc.gotYes)
			}
			if !yes {
				switch {
				case !p.answer || !msg.ExpectsReply:
				case p.answerErr:
					pc.answerErr(msg, "refused")
				default:
					pc.send(dtx.BuildAckMessage(msg), nil) // a void method's answer
				}
				close(pc.gotNo)
				go p.letGo(pc)
			}
		}
	}
}

func needsArg(msg dtx.Message) (bool, error) {
	args := msg.Auxiliary.GetArguments()
	if len(args) != 1 {
		return false, fmt.Errorf("clientNeedsAccessibility: with %d arguments", len(args))
	}
	b, _ := args[0].([]byte)
	v, err := nskeyedarchiver.Unarchive(b)
	if err != nil || len(v) != 1 {
		return false, fmt.Errorf("clientNeedsAccessibility: argument %v, %v", v, err)
	}
	yes, ok := v[0].(bool)
	if !ok {
		return false, fmt.Errorf("clientNeedsAccessibility: with %T", v[0])
	}
	return yes, nil
}

func (pc *raxPhoneConn) send(b []byte, err error) {
	if err != nil {
		panic(err)
	}
	pc.wmu.Lock()
	defer pc.wmu.Unlock()
	pc.c.Write(b)
}

func (pc *raxPhoneConn) reply(to dtx.Message, v any) {
	payload, err := nskeyedarchiver.ArchiveBin(v)
	if err != nil {
		panic(err)
	}
	pc.send(dtx.Encode(to.Identifier, to.ConversationIndex+1, to.ChannelCode, false, dtx.ResponseWithReturnValueInPayload, payload, dtx.NewPrimitiveDictionary()))
}

// answerErr answers to with an error.
func (pc *raxPhoneConn) answerErr(to dtx.Message, why string) {
	payload, err := nskeyedarchiver.ArchiveBin(why)
	if err != nil {
		panic(err)
	}
	pc.send(dtx.Encode(to.Identifier, to.ConversationIndex+1, to.ChannelCode, false, dtx.DtxTypeError, payload, dtx.NewPrimitiveDictionary()))
}

// letGo ends the session after NO, as the phone was set to.
func (p *raxPhone) letGo(pc *raxPhoneConn) {
	p.mu.Lock()
	bye, ask, onNo := p.bye, p.ask, p.onNo
	p.mu.Unlock()
	if onNo != nil {
		onNo()
	}
	if ask {
		sel, err := nskeyedarchiver.ArchiveBin("hostAPIVersion")
		if err != nil {
			panic(err)
		}
		pc.send(dtx.Encode(100, 0, 0, true, dtx.Methodinvocation, sel, dtx.NewPrimitiveDictionary()))
		select {
		case <-pc.answered:
		case <-pc.ended:
			return
		}
	}
	if bye < 0 {
		return
	}
	select {
	case <-time.After(bye):
	case <-pc.ended:
		return
	}
	pc.drop()
}

// drop has the phone close the connection.
func (pc *raxPhoneConn) drop() {
	pc.mu.Lock()
	pc.closing = true
	pc.mu.Unlock()
	pc.c.Close()
}

func (pc *raxPhoneConn) dropping() bool {
	pc.mu.Lock()
	defer pc.mu.Unlock()
	return pc.closing
}

// saw waits for the connection to end, and returns what it saw.
func (pc *raxPhoneConn) saw(t *testing.T) raxPhoneSaw {
	t.Helper()
	select {
	case <-pc.ended:
	case <-time.After(testWait):
		t.Fatal("the phone's connection did not end")
	}
	pc.mu.Lock()
	defer pc.mu.Unlock()
	return raxPhoneSaw{needs: slices.Clone(pc.needs), version: pc.version, hostFirst: pc.hostFirst}
}

// waitYes waits for the phone to have read the host's YES, which the host
// sends without waiting for it to arrive.
func (pc *raxPhoneConn) waitYes(t *testing.T) {
	t.Helper()
	select {
	case <-pc.gotYes:
	case <-time.After(testWait):
		t.Fatal("the phone got no YES")
	}
}

func (pc *raxPhoneConn) waitNo(t *testing.T) {
	t.Helper()
	select {
	case <-pc.gotNo:
	case <-time.After(testWait):
		t.Fatal("the phone got no NO")
	}
}

// conn returns the phone's i-th connection, once it is there.
func (p *raxPhone) conn(t *testing.T, i int) *raxPhoneConn {
	t.Helper()
	deadline := time.After(testWait)
	for {
		p.mu.Lock()
		if i < len(p.conns) {
			pc := p.conns[i]
			p.mu.Unlock()
			return pc
		}
		if p.added == nil {
			p.added = make(chan struct{})
		}
		added := p.added
		p.mu.Unlock()
		select {
		case <-added:
		case <-deadline:
			t.Fatalf("no connection %d to the phone", i)
		}
	}
}

func (p *raxPhone) closeAll() {
	p.mu.Lock()
	cs := slices.Clone(p.conns)
	p.mu.Unlock()
	for _, pc := range cs {
		pc.c.Close()
	}
}

// eventLog keeps what happened, in order, across goroutines.
type eventLog struct {
	mu sync.Mutex
	ev []string
}

func (l *eventLog) add(e string) {
	l.mu.Lock()
	l.ev = append(l.ev, e)
	l.mu.Unlock()
}

func (l *eventLog) list() []string {
	l.mu.Lock()
	defer l.mu.Unlock()
	return slices.Clone(l.ev)
}

// logBuffer collects log lines from several goroutines.
type logBuffer struct {
	mu sync.Mutex
	b  bytes.Buffer
}

func (l *logBuffer) Write(p []byte) (int, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.b.Write(p)
}

func (l *logBuffer) String() string {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.b.String()
}

// raxTestUDID is a phone of the test's own: its remoteAXService sessions
// log to the buffer returned, and its evidence goes when the test ends.
func raxTestUDID(t *testing.T) (string, *logBuffer) {
	udid := "rax-test/" + t.Name()
	buf := &logBuffer{}
	raxLogTo(udid, slog.New(slog.NewTextHandler(buf, &slog.HandlerOptions{Level: slog.LevelDebug})))
	takeOrphan(udid)
	t.Cleanup(func() {
		takeOrphan(udid)
		axState.Lock()
		delete(axState.logs, udid)
		axState.Unlock()
	})
	return udid, buf
}

// orphanOf returns the evidence kept for the phone udid, keeping it.
func orphanOf(udid string) (axOrphan, bool) {
	axState.Lock()
	defer axState.Unlock()
	o, ok := axState.orphans[udid]
	return o, ok
}

// fakeAXD stands in for the phone's process list and DVT's process control
// (axProcesses, axKill) until the test ends. A kill ends the process, and
// launchd starts axauditd again under the next pid, unless keep is set.
type fakeAXD struct {
	mu         sync.Mutex
	procs      map[uint64]string
	listErr    error
	killErr    error
	keep       bool
	lists      int
	kills      []uint64
	events     *eventLog // gets "kill <pid>"
	beforeKill func()    // called as a kill begins, if set
}

func newFakeAXD(t *testing.T, procs map[uint64]string) *fakeAXD {
	f := &fakeAXD{procs: procs}
	list, kill := axProcesses, axKill
	axProcesses = func(ctx context.Context, e goios.DeviceEntry) (map[uint64]string, error) {
		f.mu.Lock()
		defer f.mu.Unlock()
		f.lists++
		if f.listErr != nil {
			return nil, f.listErr
		}
		return maps.Clone(f.procs), nil
	}
	axKill = func(ctx context.Context, e goios.DeviceEntry, pid uint64) error {
		if f.beforeKill != nil {
			f.beforeKill()
		}
		f.mu.Lock()
		defer f.mu.Unlock()
		f.kills = append(f.kills, pid)
		if f.events != nil {
			f.events.add(fmt.Sprintf("kill %d", pid))
		}
		if f.killErr != nil {
			return f.killErr
		}
		if !f.keep {
			if isAXAuditd(f.procs[pid]) {
				f.procs[pid+1] = f.procs[pid]
			}
			delete(f.procs, pid)
		}
		return nil
	}
	t.Cleanup(func() { axProcesses, axKill = list, kill })
	return f
}

func (f *fakeAXD) counts() (lists int, kills []uint64) {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.lists, slices.Clone(f.kills)
}

func raxRSD() goios.RsdHandshakeResponse {
	return goios.RsdHandshakeResponse{Services: map[string]goios.RsdServiceEntry{raxService: {Port: raxTestPort}}}
}

// listenRAX serves p on a forwarder of the test's, without a Tunnel: each
// connection starts with the device's address and port, as go-ios writes
// them to a userspace tunnel's forwarder. It returns the entry that dials it.
func listenRAX(t *testing.T, udid string, p *raxPhone) goios.DeviceEntry {
	t.Helper()
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		ln.Close()
		p.closeAll()
	})
	go func() {
		for {
			c, err := ln.Accept()
			if err != nil {
				return
			}
			go func() {
				var pre [20]byte
				if _, err := io.ReadFull(c, pre[:]); err != nil {
					c.Close()
					return
				}
				p.serve(c)
			}()
		}
	}()
	return goios.DeviceEntry{
		Properties: goios.DeviceProperties{SerialNumber: udid},
		Address:    testTunnelDevice.String(), Rsd: raxRSD(),
		UserspaceTUN: true, UserspaceTUNHost: "127.0.0.1", UserspaceTUNPort: ln.Addr().(*net.TCPAddr).Port,
	}
}

// dialTestRAX opens a session on entry, as raxReady does, and closes it
// when the test ends.
func dialTestRAX(t *testing.T, entry goios.DeviceEntry) *raxSession {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 2*testWait)
	defer cancel()
	s, err := dialRAX(ctx, entry, testWait)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(s.Close)
	return s
}

// waitDaemonRead waits until the session knows which axauditd serves it.
func waitDaemonRead(t *testing.T, s *raxSession) {
	t.Helper()
	eventually(t, "axauditd's pid", testWait, func() bool {
		s.mu.Lock()
		defer s.mu.Unlock()
		return s.daemonRead
	})
}

func eventually(t *testing.T, what string, wait time.Duration, cond func() bool) {
	t.Helper()
	for deadline := time.Now().Add(wait); !cond(); time.Sleep(5 * time.Millisecond) {
		if time.Now().After(deadline) {
			t.Fatalf("timed out waiting for %s", what)
		}
	}
}

// refusing reports whether f's wait began: it takes no new calls.
func refusing(f *inFlight) bool {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.closed
}

// tunnelPhone is the device's end of a real Tunnel: a network stack at the
// device's address, behind a pipe that stands for the lockdown stream.
// Each packet to the device waits delay first, as on a slow link.
type tunnelPhone struct {
	tn    *Tunnel
	pipe  net.Conn // the device's end of the stream
	stack *stack.Stack
	nic   tcpip.NICID
	delay atomic.Int64 // nanoseconds
}

func newTunnelPhone(t *testing.T, udid string) *tunnelPhone {
	t.Helper()
	a, b := net.Pipe()
	var p tunnelParams
	p.ServerAddress, p.ServerRSDPort = testTunnelDevice.String(), 58783
	p.ClientParameters.Address, p.ClientParameters.MTU = testTunnelHost.String(), 1280
	tn, err := newTunnel(udid, a, p)
	if err != nil {
		t.Fatal(err)
	}
	s, link, nic, err := newStack(testTunnelDevice, 1280)
	if err != nil {
		t.Fatal(err)
	}
	ph := &tunnelPhone{tn: tn, pipe: b, stack: s, nic: nic}
	ctx, cancel := context.WithCancel(context.Background())
	go func() { // from the device to the host
		for {
			pkt := link.ReadContext(ctx)
			if pkt == nil {
				return
			}
			buf := pkt.ToBuffer()
			data := buf.Flatten()
			buf.Release()
			pkt.DecRef()
			if _, err := b.Write(data); err != nil {
				return
			}
		}
	}()
	go func() { // from the host to the device
		hdr := make([]byte, header.IPv6MinimumSize)
		for {
			if _, err := io.ReadFull(b, hdr); err != nil {
				return
			}
			pkt := make([]byte, header.IPv6MinimumSize+int(binary.BigEndian.Uint16(hdr[4:6])))
			copy(pkt, hdr)
			if _, err := io.ReadFull(b, pkt[header.IPv6MinimumSize:]); err != nil {
				return
			}
			if d := ph.delay.Load(); d > 0 {
				time.Sleep(time.Duration(d))
			}
			pb := stack.NewPacketBuffer(stack.PacketBufferOptions{Payload: buffer.MakeWithData(pkt)})
			link.InjectInbound(ipv6.ProtocolNumber, pb)
			pb.DecRef()
		}
	}()
	t.Cleanup(func() {
		tn.Close()
		b.Close()
		cancel()
		link.Close()
		s.Close()
	})
	return ph
}

// listen serves connections to port on the device.
func (ph *tunnelPhone) listen(t *testing.T, port uint16, serve func(net.Conn)) {
	t.Helper()
	addr := tcpip.FullAddress{NIC: ph.nic, Addr: tcpip.AddrFrom16(testTunnelDevice.As16()), Port: port}
	ln, err := gonet.ListenTCP(ph.stack, addr, ipv6.ProtocolNumber)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { ln.Close() })
	go func() {
		for {
			c, err := ln.Accept()
			if err != nil {
				return
			}
			go serve(c)
		}
	}()
}

// entry routes go-ios through the tunnel to a service list with
// remoteAXService.
func (ph *tunnelPhone) entry(udid string) goios.DeviceEntry {
	return ph.tn.Entry(goios.DeviceEntry{Properties: goios.DeviceProperties{SerialNumber: udid}}, raxRSD())
}

// dial connects to port on the device through the tunnel's forwarder, as
// go-ios does.
func (ph *tunnelPhone) dial(t *testing.T, port int) net.Conn {
	t.Helper()
	c, err := net.Dial("tcp", ph.tn.listener.Addr().String())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { c.Close() })
	pre := make([]byte, 20)
	copy(pre, testTunnelDevice.AsSlice())
	binary.LittleEndian.PutUint32(pre[16:], uint32(port))
	if _, err := c.Write(pre); err != nil {
		t.Fatal(err)
	}
	return c
}

// testDeviceOn is a Device whose link is ph's tunnel, with nothing else open.
func testDeviceOn(udid string, ph *tunnelPhone) *Device {
	l := &link{udid: udid, tunnel: ph.tn, entry: ph.entry(udid)}
	return &Device{info: driver.Info{ID: udid}, l: l, done: make(chan struct{}), openedAt: time.Now()}
}

// Close tells the phone the client no longer needs accessibility (NO) and,
// from a phone that does not answer the NO, waits for the phone to close
// the connection, which is how it lets the session go, before it closes
// it. Nothing is then kept to end later. The old Close closed the
// connection right after NO: the phone found the host gone while it still
// held the session. A goodbye that waited for the answer alone (PR #284's)
// would sit out byeWait here, and take the session for one left on the
// phone.
func TestRAXCloseWaitsForGoodbye(t *testing.T) {
	udid, _ := raxTestUDID(t)
	newFakeAXD(t, map[uint64]string{321: testAXAuditd})
	phone := &raxPhone{bye: 150 * time.Millisecond}
	s := dialTestRAX(t, listenRAX(t, udid, phone))
	pc := phone.conn(t, 0)
	waitDaemonRead(t, s)

	s.byeWait = testWait // the phone, not the bound, is to end the wait
	start := time.Now()
	s.Close()
	took := time.Since(start)
	if !pc.dropping() {
		t.Fatalf("Close returned after %s, before the phone let the session go", took)
	}
	saw := pc.saw(t)
	if !slices.Equal(saw.needs, []bool{true, false}) {
		t.Fatalf("clientNeedsAccessibility: %v", saw.needs)
	}
	if saw.hostFirst {
		t.Fatal("the host closed the connection before the phone let the session go")
	}
	if took >= s.byeWait/2 {
		t.Errorf("Close took %s: it did not end as the phone closed the connection", took)
	}
	if o, ok := orphanOf(udid); ok {
		t.Errorf("evidence after a goodbye: %+v", o)
	}
}

// A phone that neither answers the NO nor closes the connection holds Close
// up for byeWait at most. Close then logs it, and remembers the axauditd
// that served the session; the next session on that phone ends that
// axauditd before it connects, and the one after does not.
func TestRAXSilentGoodbyeEndsDaemonBeforeNextSession(t *testing.T) {
	udid, logs := raxTestUDID(t)
	events := &eventLog{}
	axd := newFakeAXD(t, map[uint64]string{90: "/usr/libexec/backboardd", 321: testAXAuditd})
	axd.events = events
	phone := &raxPhone{bye: -1, events: events}
	entry := listenRAX(t, udid, phone)
	s := dialTestRAX(t, entry)
	waitDaemonRead(t, s)

	s.byeWait = 100 * time.Millisecond
	start := time.Now()
	s.Close()
	if took := time.Since(start); took < s.byeWait || took > s.byeWait+testWait/2 {
		t.Errorf("Close took %s with a phone that kept the session", took)
	}
	if !strings.Contains(logs.String(), "remoteAXService did not end the session") {
		t.Errorf("no warning in\n%s", logs)
	}
	if o, ok := orphanOf(udid); !ok || o.pid != 321 {
		t.Fatalf("evidence %+v, %v", o, ok)
	}

	phone.setBye(0)
	// The fake phone notes a connection once it read its first bytes: a
	// session that connected before the cleanup would show before the kill.
	axd.beforeKill = func() { time.Sleep(200 * time.Millisecond) }
	dialTestRAX(t, entry).Close()
	if got, want := events.list(), []string{"connect", "kill 321", "connect"}; !slices.Equal(got, want) {
		t.Fatalf("%q, want %q", got, want)
	}
	if !strings.Contains(logs.String(), "ended the axauditd holding a session left on the phone") {
		t.Errorf("no line about the end in\n%s", logs)
	}
	if o, ok := orphanOf(udid); ok {
		t.Fatalf("evidence outlived the cleanup: %+v", o)
	}
	dialTestRAX(t, entry).Close()
	if _, kills := axd.counts(); !slices.Equal(kills, []uint64{321}) {
		t.Fatalf("ended %v", kills)
	}
}

// A phone may ask the host hostAPIVersion as it lets the session go; the
// session answers until the connection closes, so the phone gets its
// answer and closes it. The old session stopped answering at Close.
func TestRAXAnswersHostAPIVersionDuringGoodbye(t *testing.T) {
	udid, _ := raxTestUDID(t)
	newFakeAXD(t, map[uint64]string{321: testAXAuditd})
	phone := &raxPhone{ask: true}
	s := dialTestRAX(t, listenRAX(t, udid, phone))
	pc := phone.conn(t, 0)
	waitDaemonRead(t, s)

	s.byeWait = testWait / 2 // the phone waits for the answer
	s.Close()
	saw := pc.saw(t)
	if saw.version != "7" {
		t.Fatalf("hostAPIVersion answered %q during the goodbye", saw.version)
	}
	if saw.hostFirst {
		t.Fatal("the host closed the connection before the phone let the session go")
	}
	if o, ok := orphanOf(udid); ok {
		t.Errorf("evidence after a goodbye: %+v", o)
	}
}

// A phone answers the NO (within a millisecond, by PR #284's author's log)
// and may leave the connection to the host. Close takes the answer as the
// goodbye: it closes the connection itself, long before byeWait, and keeps
// nothing to end later. A goodbye that waited for the phone to close the
// connection sat out byeWait here and took the session for one left on
// the phone, so the next session would have ended an axauditd for nothing.
func TestRAXGoodbyeEndsAtTheAnswer(t *testing.T) {
	udid, logs := raxTestUDID(t)
	newFakeAXD(t, map[uint64]string{321: testAXAuditd})
	phone := &raxPhone{answer: true, bye: -1}
	s := dialTestRAX(t, listenRAX(t, udid, phone))
	pc := phone.conn(t, 0)
	waitDaemonRead(t, s)

	s.byeWait = testWait // the answer, not the bound, is to end the wait
	start := time.Now()
	s.Close()
	took := time.Since(start)
	saw := pc.saw(t) // the phone never closes it: the host must
	if !slices.Equal(saw.needs, []bool{true, false}) {
		t.Fatalf("clientNeedsAccessibility: %v", saw.needs)
	}
	if !saw.hostFirst {
		t.Error("the phone closed the connection, not the host")
	}
	if took >= s.byeWait/2 {
		t.Errorf("Close took %s: it did not end at the phone's answer", took)
	}
	if o, ok := orphanOf(udid); ok {
		t.Errorf("evidence after an answered goodbye: %+v", o)
	}
	if strings.Contains(logs.String(), "did not end the session") {
		t.Errorf("a warning after an answered goodbye:\n%s", logs)
	}
}

// A phone that answers the NO with an error did not take it: Close waits on
// for the phone to close the connection, and when it does not within
// byeWait, logs it and remembers the session, as for a phone that answers
// nothing.
func TestRAXGoodbyeAnsweredWithAnError(t *testing.T) {
	udid, logs := raxTestUDID(t)
	newFakeAXD(t, map[uint64]string{321: testAXAuditd})
	phone := &raxPhone{answer: true, answerErr: true, bye: -1}
	s := dialTestRAX(t, listenRAX(t, udid, phone))
	waitDaemonRead(t, s)

	s.byeWait = 300 * time.Millisecond
	start := time.Now()
	s.Close()
	if took := time.Since(start); took < s.byeWait {
		t.Errorf("Close took %s: it took the error for a goodbye", took)
	}
	if !strings.Contains(logs.String(), "remoteAXService did not end the session") {
		t.Errorf("no warning in\n%s", logs)
	}
	if o, ok := orphanOf(udid); !ok || o.pid != 321 {
		t.Errorf("evidence %+v, %v", o, ok)
	}
}

// A session whose connection already ended says goodbye without waiting:
// no answer can come any more, and the phone that closed the connection let
// the session go. When the reader stopped on bytes it could not read, the
// stream may still be up, so the phone is still told NO. Nothing is kept to
// end later either way. A goodbye that watched only for the answer and the
// bound (PR #284's) sat out byeWait on such a session, and took it for one
// left on the phone.
func TestRAXCloseAfterTheConnectionEnded(t *testing.T) {
	for _, tc := range []struct {
		name string
		end  func(pc *raxPhoneConn)
		want []bool // what the phone was told
	}{
		{"the phone closed it", (*raxPhoneConn).drop, []bool{true}},
		{"the reader gave up", func(pc *raxPhoneConn) { pc.send(make([]byte, 32), nil) }, []bool{true, false}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			udid, logs := raxTestUDID(t)
			newFakeAXD(t, map[uint64]string{321: testAXAuditd})
			phone := &raxPhone{bye: -1}
			s := dialTestRAX(t, listenRAX(t, udid, phone))
			pc := phone.conn(t, 0)
			waitDaemonRead(t, s)

			pc.waitYes(t) // or the phone may end the connection before it reads YES
			tc.end(pc)
			select {
			case <-s.conn.Closed():
			case <-time.After(testWait):
				t.Fatal("the session did not see its connection end")
			}
			s.byeWait = testWait
			start := time.Now()
			s.Close()
			took := time.Since(start)
			if saw := pc.saw(t); !slices.Equal(saw.needs, tc.want) {
				t.Errorf("clientNeedsAccessibility: %v, want %v", saw.needs, tc.want)
			}
			if took >= s.byeWait/2 {
				t.Errorf("Close took %s on a connection that had ended", took)
			}
			if o, ok := orphanOf(udid); ok {
				t.Errorf("evidence: %+v", o)
			}
			if strings.Contains(logs.String(), "did not end the session") {
				t.Errorf("a warning:\n%s", logs)
			}
		})
	}
}

// What go-ios wrote on a connection through the tunnel just before the
// tunnel closes reaches the device, and so does the connection's end: Close
// lets the forwarder pass both on and the stack's queue out first, over a
// link that takes 5 ms a packet. The old Close stopped the writer at once.
func TestTunnelCloseDeliversLastWrite(t *testing.T) {
	ph := newTunnelPhone(t, "tunnel-flush")
	ph.tn.flushWait = testWait // what is let out, not how fast
	type read struct {
		b   []byte
		err error
	}
	got := make(chan read, 1)
	ph.listen(t, 50002, func(c net.Conn) {
		defer c.Close()
		c.Write([]byte("hi"))
		c.SetReadDeadline(time.Now().Add(testWait))
		b, err := io.ReadAll(c)
		got <- read{b, err}
	})
	c := ph.dial(t, 50002)
	hi := make([]byte, 2)
	if _, err := io.ReadFull(c, hi); err != nil {
		t.Fatalf("read the device's hello: %v", err)
	}
	ph.delay.Store(int64(5 * time.Millisecond))
	c.Write([]byte("bye"))
	c.Close()
	ph.tn.Close()
	select {
	case r := <-got:
		if string(r.b) != "bye" || r.err != nil {
			t.Fatalf("the device read %q, %v; want \"bye\" and the end", r.b, r.err)
		}
	case <-time.After(2 * testWait):
		t.Fatal("the device's read did not end")
	}
}

// A goodbye under way holds the tunnel's Close until it ends, and a closing
// tunnel takes no new one. A broken tunnel waits for nothing, held or not,
// also when it breaks while Close waits; Close stays safe to call again.
func TestTunnelCloseWaitsForGoodbyes(t *testing.T) {
	t.Run("held", func(t *testing.T) {
		ph := newTunnelPhone(t, "tunnel-held")
		ph.tn.holdWait = testHoldWait
		release, ok := ph.tn.hold()
		if !ok {
			t.Fatal("an open tunnel refused a hold")
		}
		closed := make(chan struct{})
		go func() { ph.tn.Close(); close(closed) }()
		for deadline := time.After(testWait); !refusing(&ph.tn.holds); {
			select {
			case <-closed:
				t.Fatal("Close did not wait for the goodbye under way")
			case <-deadline:
				t.Fatal("Close did not begin to wait")
			case <-time.After(5 * time.Millisecond):
			}
		}
		if _, ok := ph.tn.hold(); ok {
			t.Error("a closing tunnel took a new hold")
		}
		select {
		case <-closed:
			t.Fatal("Close did not wait for the goodbye under way")
		case <-time.After(100 * time.Millisecond):
		}
		release()
		select {
		case <-closed:
		case <-time.After(testWait):
			t.Fatal("Close did not end after the goodbye")
		}
		ph.tn.Close()
	})
	t.Run("broken", func(t *testing.T) {
		ph := newTunnelPhone(t, "tunnel-broken")
		ph.tn.holdWait = testHoldWait
		if _, ok := ph.tn.hold(); !ok { // never released
			t.Fatal("an open tunnel refused a hold")
		}
		ph.pipe.Close() // the stream to the device ends: the tunnel fails
		select {
		case <-ph.tn.Done():
		case <-time.After(testWait):
			t.Fatal("a broken tunnel waited for a goodbye")
		}
		ph.tn.Close()
		ph.tn.Close()
	})
	t.Run("breaks while closing", func(t *testing.T) {
		ph := newTunnelPhone(t, "tunnel-breaks")
		ph.tn.holdWait = testHoldWait
		if _, ok := ph.tn.hold(); !ok { // never released
			t.Fatal("an open tunnel refused a hold")
		}
		closed := make(chan struct{})
		go func() { ph.tn.Close(); close(closed) }()
		eventually(t, "Close to wait for the goodbye", testWait, func() bool { return refusing(&ph.tn.holds) })
		ph.pipe.Close()
		select {
		case <-closed:
		case <-time.After(testWait):
			t.Fatal("Close went on waiting for the goodbye after the tunnel broke")
		}
	})
}

// A broken session's goodbye does not hold up the read that dropped it:
// Close returns at once, and the goodbye goes on in the background. The
// tunnel's Close waits for it, so the phone still gets NO through the
// tunnel and lets the session go.
func TestRAXBrokenSessionGoodbyeBeforeTunnelCloses(t *testing.T) {
	udid, _ := raxTestUDID(t)
	newFakeAXD(t, map[uint64]string{321: testAXAuditd})
	ph := newTunnelPhone(t, udid)
	ph.tn.holdWait = testHoldWait
	phone := &raxPhone{bye: time.Second}
	ph.listen(t, raxTestPort, phone.serve)
	t.Cleanup(phone.closeAll)
	s := dialTestRAX(t, ph.entry(udid))
	if s.tun != ph.tn {
		t.Fatal("the session does not know its tunnel")
	}
	pc := phone.conn(t, 0)
	waitDaemonRead(t, s)

	s.byeWait = testWait
	s.mu.Lock()
	s.broken = true // a request timed out
	s.mu.Unlock()
	s.Close()
	if pc.dropping() {
		t.Error("closing a broken session waited for the phone to let it go")
	}
	start := time.Now()
	ph.tn.Close()
	if took := time.Since(start); took >= testWait {
		t.Errorf("the tunnel's Close took %s: the goodbye did not let it go", took)
	}
	saw := pc.saw(t)
	if !slices.Equal(saw.needs, []bool{true, false}) || saw.hostFirst {
		t.Fatalf("the phone saw %+v", saw)
	}
	if o, ok := orphanOf(udid); ok {
		t.Errorf("evidence after a goodbye: %+v", o)
	}
}

// sessionLocksFree reports whether d's svcMu and axMu are both free, as
// they are meant to be while a goodbye waits for the phone.
func sessionLocksFree(d *Device) bool {
	for _, mu := range []*sync.Mutex{&d.svcMu, &d.axMu} {
		if !mu.TryLock() {
			return false
		}
		mu.Unlock()
	}
	return true
}

// Quitting (Device.Close) and resting say goodbye to remoteAXService before
// they close the tunnel, and the phone gets it and lets the session go.
// Neither holds svcMu or axMu while it waits for the phone.
func TestDeviceSaysGoodbyeBeforeTunnelCloses(t *testing.T) {
	for _, path := range []string{"close", "rest"} {
		t.Run(path, func(t *testing.T) {
			udid, _ := raxTestUDID(t)
			newFakeAXD(t, map[uint64]string{321: testAXAuditd})
			ph := newTunnelPhone(t, udid)
			d := testDeviceOn(udid, ph)
			var svc atomic.Int32 // 1: svcMu and axMu free as the phone got NO; 2: held
			phone := &raxPhone{bye: 100 * time.Millisecond, onNo: func() {
				if sessionLocksFree(d) {
					svc.Store(1)
				} else {
					svc.Store(2)
				}
			}}
			ph.listen(t, raxTestPort, phone.serve)
			t.Cleanup(phone.closeAll)
			d.rax = dialTestRAX(t, d.l.entry)
			pc := phone.conn(t, 0)
			waitDaemonRead(t, d.rax)
			d.rax.byeWait = testWait

			switch path {
			case "close":
				d.Close()
			case "rest":
				if !d.restIfIdle(time.Now().Add(2 * restIdle)) {
					t.Fatal("did not rest")
				}
			}
			select {
			case <-ph.tn.Done():
			default:
				t.Fatal("the tunnel is still open")
			}
			saw := pc.saw(t)
			if !slices.Equal(saw.needs, []bool{true, false}) || saw.hostFirst {
				t.Fatalf("the phone saw %+v", saw)
			}
			if svc.Load() != 1 {
				t.Error("svcMu or axMu was held while the phone said goodbye")
			}
			if o, ok := orphanOf(udid); ok {
				t.Errorf("evidence after a goodbye: %+v", o)
			}
		})
	}
}

// A session raxReady dialed while its device closed, which Close did not
// see, says goodbye with svcMu and axMu free, as Close's own does: the other
// services and the steps that look at the sessions do not wait for the
// phone. raxReady used to close it under svcMu.
func TestRAXReadyGoodbyeAfterCloseDuringDial(t *testing.T) {
	udid, _ := raxTestUDID(t)
	newFakeAXD(t, map[uint64]string{321: testAXAuditd})
	ph := newTunnelPhone(t, udid)
	d := testDeviceOn(udid, ph)
	var svc atomic.Int32 // 1: svcMu and axMu free as the phone got NO; 2: held
	phone := &raxPhone{bye: 100 * time.Millisecond,
		onVersion: func() { // Close's turn at the sessions came and went
			d.mu.Lock()
			d.closed = true
			d.mu.Unlock()
		},
		onNo: func() {
			if sessionLocksFree(d) {
				svc.Store(1)
			} else {
				svc.Store(2)
			}
		}}
	ph.listen(t, raxTestPort, phone.serve)
	t.Cleanup(phone.closeAll)

	ctx, cancel := context.WithTimeout(context.Background(), 2*testWait)
	defer cancel()
	if _, err := d.raxReady(ctx); !errors.Is(err, driver.ErrOffline) {
		t.Fatalf("raxReady: %v", err)
	}
	saw := phone.conn(t, 0).saw(t)
	if !slices.Equal(saw.needs, []bool{true, false}) || saw.hostFirst {
		t.Fatalf("the phone saw %+v", saw)
	}
	if svc.Load() != 1 {
		t.Error("svcMu or axMu was held while the phone said goodbye")
	}
	if d.rax != nil {
		t.Error("the closed device kept the session")
	}
	if o, ok := orphanOf(udid); ok {
		t.Errorf("evidence after a goodbye: %+v", o)
	}
}

// Unlocking drops remoteAXService's session for one made on the lock
// screen (freshAX), and the old one says goodbye with svcMu and axMu free,
// as Close's does: settling and typing do not wait for the phone meanwhile.
func TestFreshAXGoodbyeOutsideLocks(t *testing.T) {
	udid, _ := raxTestUDID(t)
	newFakeAXD(t, map[uint64]string{321: testAXAuditd})
	ph := newTunnelPhone(t, udid)
	d := testDeviceOn(udid, ph)
	var svc atomic.Int32 // 1: svcMu and axMu free as the phone got NO; 2: held
	phone := &raxPhone{bye: 100 * time.Millisecond, onNo: func() {
		if sessionLocksFree(d) {
			svc.Store(1)
		} else {
			svc.Store(2)
		}
	}}
	ph.listen(t, raxTestPort, phone.serve)
	t.Cleanup(phone.closeAll)
	d.rax = dialTestRAX(t, d.l.entry)
	pc := phone.conn(t, 0)
	waitDaemonRead(t, d.rax)
	d.rax.byeWait = testWait

	devicePower{d}.freshAX()
	saw := pc.saw(t)
	if !slices.Equal(saw.needs, []bool{true, false}) || saw.hostFirst {
		t.Fatalf("the phone saw %+v", saw)
	}
	if svc.Load() != 1 {
		t.Error("svcMu or axMu was held while the phone said goodbye")
	}
	if d.rax != nil {
		t.Error("freshAX kept the session")
	}
	if o, ok := orphanOf(udid); ok {
		t.Errorf("evidence after a goodbye: %+v", o)
	}
}

// A session whose tunnel breaks under it may be left on the phone: Pinky
// remembers the axauditd that served it, once. A session the phone closed
// itself, with the tunnel up, is how the phone lets one go: nothing is kept.
func TestRAXEvidence(t *testing.T) {
	t.Run("the tunnel breaks", func(t *testing.T) {
		udid, logs := raxTestUDID(t)
		newFakeAXD(t, map[uint64]string{321: testAXAuditd})
		ph := newTunnelPhone(t, udid)
		phone := &raxPhone{}
		ph.listen(t, raxTestPort, phone.serve)
		t.Cleanup(phone.closeAll)
		s := dialTestRAX(t, ph.entry(udid))
		waitDaemonRead(t, s)

		ph.pipe.Close() // Wi-Fi drops, or the Mac sleeps
		const noted = "remoteAXService session may be left on the phone"
		// The line follows the evidence; once it is there, so is the evidence.
		eventually(t, "the evidence", testWait, func() bool { return strings.Contains(logs.String(), noted) })
		if o, ok := orphanOf(udid); !ok || o.pid != 321 {
			t.Fatalf("evidence %+v, %v", o, ok)
		}
		s.Close()
		if n := strings.Count(logs.String(), noted); n != 1 {
			t.Errorf("noted %d times:\n%s", n, logs)
		}
	})
	t.Run("the phone closes it", func(t *testing.T) {
		udid, _ := raxTestUDID(t)
		newFakeAXD(t, map[uint64]string{321: testAXAuditd})
		ph := newTunnelPhone(t, udid)
		phone := &raxPhone{}
		ph.listen(t, raxTestPort, phone.serve)
		t.Cleanup(phone.closeAll)
		s := dialTestRAX(t, ph.entry(udid))
		waitDaemonRead(t, s)

		phone.conn(t, 0).drop()
		eventually(t, "the session to end", testWait, func() bool { return !s.alive() })
		time.Sleep(100 * time.Millisecond) // watch looks at the tunnel
		s.Close()
		if o, ok := orphanOf(udid); ok {
			t.Fatalf("evidence after the phone ended the session: %+v", o)
		}
	})
}

// The cleanup ends axauditd only on evidence, and only the axauditd that
// served the session, still running under its pid in a fresh process list;
// each piece of evidence once, and failures are logged and skipped.
func TestEndOrphan(t *testing.T) {
	const pid = 321
	listErr, killErr := errors.New("no app service"), errors.New("not permitted")
	ended := "ended the axauditd holding a session left on the phone"
	for _, tc := range []struct {
		name    string
		note    int // the pid noted as evidence; -1: none noted
		procs   map[uint64]string
		listErr error
		killErr error
		keep    bool // the process survives the kill
		lists   int
		kills   []uint64
		log     string // a line endOrphan logs; "": none
	}{
		{name: "same axauditd", note: pid, procs: map[uint64]string{90: "/usr/libexec/backboardd", pid: testAXAuditd},
			lists: 2, kills: []uint64{pid}, log: ended},
		{name: "the pid is another process now", note: pid, procs: map[uint64]string{pid: "/usr/libexec/backboardd", pid + 1: testAXAuditd},
			lists: 1, log: "the axauditd holding a session left on the phone is gone"},
		{name: "axauditd under another pid", note: pid, procs: map[uint64]string{pid + 1: testAXAuditd},
			lists: 1, log: "the axauditd holding a session left on the phone is gone"},
		{name: "no evidence", note: -1, procs: map[uint64]string{pid: testAXAuditd}},
		{name: "pid unknown", note: 0, procs: map[uint64]string{pid: testAXAuditd}},
		{name: "the process list fails", note: pid, procs: map[uint64]string{pid: testAXAuditd}, listErr: listErr,
			lists: 1, log: "could not look for the axauditd holding a session left on the phone"},
		{name: "the kill fails", note: pid, procs: map[uint64]string{pid: testAXAuditd}, killErr: killErr,
			lists: 1, kills: []uint64{pid}, log: "could not end the axauditd holding a session left on the phone"},
		{name: "axauditd survives the kill", note: pid, procs: map[uint64]string{pid: testAXAuditd}, keep: true,
			lists: 2, kills: []uint64{pid}, log: "still runs after Pinky ended it"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			udid, logs := raxTestUDID(t)
			axd := newFakeAXD(t, tc.procs)
			axd.listErr, axd.killErr, axd.keep = tc.listErr, tc.killErr, tc.keep
			if tc.note >= 0 {
				noteOrphan(udid, tc.note, "no goodbye within 1s", raxLog(udid))
			}
			e := goios.DeviceEntry{Properties: goios.DeviceProperties{SerialNumber: udid}}
			endOrphan(context.Background(), e, raxLog(udid))
			endOrphan(context.Background(), e, raxLog(udid)) // each piece of evidence once
			lists, kills := axd.counts()
			if lists != tc.lists || !slices.Equal(kills, tc.kills) {
				t.Errorf("%d lists, ended %v; want %d, %v", lists, kills, tc.lists, tc.kills)
			}
			out := logs.String()
			if (tc.log == "" && strings.Contains(out, "holding a session left on the phone")) ||
				(tc.log != "" && strings.Count(out, tc.log) != 1) {
				t.Errorf("want one line with %q in\n%s", tc.log, out)
			}
			if tc.log != "" && (!strings.Contains(out, udid) || !strings.Contains(out, fmt.Sprintf("axauditd=%d", pid))) {
				t.Errorf("the line does not name the phone and the pid:\n%s", out)
			}
			if o, ok := orphanOf(udid); ok {
				t.Errorf("evidence left: %+v", o)
			}
		})
	}
}

// Pinky quitting waits, up to deviceCloseWait, for phones the gateway
// closes in the background (one paused or removed just before): their
// goodbye and the tunnel's last packets go out before the process ends.
func TestProviderCloseWaitsForClosingPhones(t *testing.T) {
	udid, _ := raxTestUDID(t)
	newFakeAXD(t, map[uint64]string{321: testAXAuditd})
	ph := newTunnelPhone(t, udid)
	phone := &raxPhone{bye: 300 * time.Millisecond}
	ph.listen(t, raxTestPort, phone.serve)
	t.Cleanup(phone.closeAll)
	d := testDeviceOn(udid, ph)
	d.rax = dialTestRAX(t, d.l.entry)
	pc := phone.conn(t, 0)
	waitDaemonRead(t, d.rax)
	d.rax.byeWait = testWait

	p := &Provider{}
	var dev driver.Device = d
	c, ok := dev.(closesCounted)
	if !ok {
		t.Fatal("Device does not count its Close")
	}
	c.countCloses(&p.closes)
	go d.Close()
	pc.waitNo(t) // the phone is closing
	p.Close()
	select {
	case <-ph.tn.Done():
	default:
		t.Fatal("Provider.Close returned while a phone was still closing")
	}
	if saw := pc.saw(t); saw.hostFirst {
		t.Fatalf("the phone saw %+v", saw)
	}
}
