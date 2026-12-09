package ios

import (
	"bufio"
	"bytes"
	"cmp"
	"context"
	"encoding/binary"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/netip"
	"sync"
	"sync/atomic"
	"time"

	goios "github.com/danielpaulus/go-ios/ios"
	"gvisor.dev/gvisor/pkg/buffer"
	"gvisor.dev/gvisor/pkg/tcpip"
	"gvisor.dev/gvisor/pkg/tcpip/adapters/gonet"
	"gvisor.dev/gvisor/pkg/tcpip/header"
	"gvisor.dev/gvisor/pkg/tcpip/link/channel"
	"gvisor.dev/gvisor/pkg/tcpip/network/ipv6"
	"gvisor.dev/gvisor/pkg/tcpip/stack"
	"gvisor.dev/gvisor/pkg/tcpip/transport/tcp"
	"gvisor.dev/gvisor/pkg/tcpip/transport/udp"
	"gvisor.dev/gvisor/pkg/waiter"
)

// coreDeviceProxy is the lockdown service that carries the CoreDevice tunnel:
// a byte stream of bare IPv6 packets between the host and the device.
const coreDeviceProxy = "com.apple.internal.devicecompute.CoreDeviceProxy"

// requestedMTU is what the host asks for. The device grants its own value,
// which is used. Larger packets mean fewer IP headers and fewer copies for the
// video stream; the lockdown link is a TCP stream, so there is no path MTU.
const requestedMTU = 16000

// uploadMTU is what a tunnel that sends the device much data asks for: the
// developer disk image's 16 MB. With 16000, the iPhone 13 mini (iOS 27.0.1)
// took the first full-size packets of the upload and then sent nothing more
// on the tunnel, not even the ACKs for them, until its TCP gave up 18 s
// later (2026-11-08); the small packets of everything else Pinky sends had
// never shown it. go-ios's own tunnels ask for 1280.
const uploadMTU = 1280

// Tunnel is a userspace CoreDevice tunnel to one device. It runs a gVisor
// network stack in this process, so it needs no root and no utun interface,
// and unlike go-ios's own userspace tunnel it carries UDP as well as TCP: the
// display service streams RTP over UDP.
//
// go-ios dials services through a local forwarder that speaks go-ios's
// userspace-tunnel preamble (16-byte IPv6 address, 4-byte little-endian port).
// The forwarder listens on 127.0.0.1 only and forwards only to the device's
// tunnel address.
type Tunnel struct {
	udid    string
	stack   *stack.Stack
	link    *channel.Endpoint
	nic     tcpip.NICID
	host    netip.Addr // our address inside the tunnel
	device  netip.Addr // the device's address inside the tunnel
	rsdPort int
	mtu     int

	conn     io.ReadWriteCloser // the CoreDeviceProxy stream
	listener net.Listener       // the forwarder go-ios dials

	inPackets  atomic.Uint64
	inBytes    atomic.Uint64
	inUDP      atomic.Uint64 // packets that carry UDP (carriesUDP)
	outPackets atomic.Uint64

	// writing is set while outbound writes a packet it took from the link.
	writing atomic.Bool
	// holds are goodbyes under way that Close waits for (hold).
	holds inFlight
	// holdWait and flushWait bound Close's waits (tests); zero:
	// tunnelHoldWait and tunnelFlushWait.
	holdWait, flushWait time.Duration
	// fwds are the forwarder's connections under way (forward).
	fwdMu sync.Mutex
	fwds  map[*fwd]struct{}
	// ending is closed once Close begins to end connections (flush), after
	// the goodbyes it waited for.
	ending chan struct{}

	closeOnce sync.Once
	done      chan struct{}
	// broken is closed when the tunnel failed (fail): Close then waits for
	// nothing. nil in tests' tunnels.
	broken chan struct{}
	errMu  sync.Mutex
	err    error
}

// fwd is one connection the forwarder carries for go-ios. up is closed
// once what go-ios sent on it went into the stack, its FIN included.
type fwd struct {
	local net.Conn
	up    chan struct{}
}

// tunnels are the open tunnels by their forwarder's port, so a service
// connection made through one (Entry) finds it again (tunnelOf).
var tunnels = struct {
	sync.Mutex
	m map[int]*Tunnel
}{m: map[int]*Tunnel{}}

// tunnelOf returns the open tunnel whose forwarder e dials, or nil.
func tunnelOf(e goios.DeviceEntry) *Tunnel {
	if !e.UserspaceTUN {
		return nil
	}
	tunnels.Lock()
	t := tunnels.m[e.UserspaceTUNPort]
	tunnels.Unlock()
	if t == nil || t.device.String() != e.Address {
		return nil
	}
	return t
}

// tunnelParams is the CDTunnel handshake answer.
type tunnelParams struct {
	ServerAddress    string `json:"serverAddress"`
	ServerRSDPort    uint64 `json:"serverRSDPort"`
	ClientParameters struct {
		Address string `json:"address"`
		Netmask string `json:"netmask"`
		MTU     uint64 `json:"mtu"`
	} `json:"clientParameters"`
}

// OpenTunnel starts a userspace tunnel to the device over usbmuxd. It works
// next to macOS's own CoreDevice tunnel (Xcode, devicectl): the device gives
// each tunnel its own addresses.
func OpenTunnel(ctx context.Context, entry goios.DeviceEntry) (*Tunnel, error) {
	return openTunnel(ctx, entry, requestedMTU)
}

// openTunnel is OpenTunnel asking the device for an MTU of mtu.
func openTunnel(ctx context.Context, entry goios.DeviceEntry, mtu int) (*Tunnel, error) {
	conn, err := goios.ConnectToService(entry, coreDeviceProxy)
	if err != nil {
		return nil, fmt.Errorf("start %s: %w", coreDeviceProxy, err)
	}
	// The handshake has no deadline of its own; closing the stream ends it.
	stop := context.AfterFunc(ctx, func() { conn.Close() })
	params, err := tunnelHandshake(conn, mtu)
	if !stop() && err == nil {
		err = ctx.Err() // ctx ended as the handshake finished: conn is closed
	}
	if err != nil {
		conn.Close()
		return nil, fmt.Errorf("tunnel handshake: %w", err)
	}
	t, err := newTunnel(entry.Properties.SerialNumber, conn, params)
	if err != nil {
		conn.Close()
		return nil, err
	}
	return t, nil
}

// tunnelHandshake runs the CDTunnel exchange: "CDTunnel", a big-endian 16-bit
// length and a JSON body, in each direction.
func tunnelHandshake(rw io.ReadWriter, mtu int) (tunnelParams, error) {
	body, err := json.Marshal(map[string]any{"type": "clientHandshakeRequest", "mtu": mtu})
	if err != nil {
		return tunnelParams{}, err
	}
	var req bytes.Buffer
	req.WriteString("CDTunnel")
	binary.Write(&req, binary.BigEndian, uint16(len(body)))
	req.Write(body)
	if _, err := rw.Write(req.Bytes()); err != nil {
		return tunnelParams{}, err
	}
	hdr := make([]byte, 10)
	if _, err := io.ReadFull(rw, hdr); err != nil {
		return tunnelParams{}, fmt.Errorf("read header: %w", err)
	}
	if string(hdr[:8]) != "CDTunnel" {
		return tunnelParams{}, fmt.Errorf("unexpected header %q", hdr[:8])
	}
	resp := make([]byte, binary.BigEndian.Uint16(hdr[8:]))
	if _, err := io.ReadFull(rw, resp); err != nil {
		return tunnelParams{}, fmt.Errorf("read body: %w", err)
	}
	var p tunnelParams
	if err := json.Unmarshal(resp, &p); err != nil {
		return tunnelParams{}, fmt.Errorf("decode %q: %w", resp, err)
	}
	if p.ServerAddress == "" || p.ClientParameters.Address == "" || p.ServerRSDPort == 0 {
		return tunnelParams{}, fmt.Errorf("incomplete parameters %q", resp)
	}
	return p, nil
}

func newTunnel(udid string, conn io.ReadWriteCloser, p tunnelParams) (*Tunnel, error) {
	host, err := netip.ParseAddr(p.ClientParameters.Address)
	if err != nil {
		return nil, fmt.Errorf("tunnel client address: %w", err)
	}
	dev, err := netip.ParseAddr(p.ServerAddress)
	if err != nil {
		return nil, fmt.Errorf("tunnel server address: %w", err)
	}
	mtu := int(p.ClientParameters.MTU)
	if mtu <= 0 {
		mtu = 1280
	}
	s, link, nic, err := newStack(host, mtu)
	if err != nil {
		return nil, err
	}
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		s.Close()
		return nil, fmt.Errorf("listen for go-ios: %w", err)
	}
	t := &Tunnel{
		udid: udid, stack: s, link: link, nic: nic, host: host, device: dev,
		rsdPort: int(p.ServerRSDPort), mtu: mtu, conn: conn, listener: ln,
		fwds: map[*fwd]struct{}{}, ending: make(chan struct{}),
		done: make(chan struct{}), broken: make(chan struct{}),
	}
	tunnels.Lock()
	tunnels.m[ln.Addr().(*net.TCPAddr).Port] = t
	tunnels.Unlock()
	go t.inbound()
	go t.outbound()
	go t.serve()
	return t, nil
}

// newStack builds a tunnel's network stack: IPv6 only, with TCP and UDP,
// and one NIC on a channel link of mtu that holds host's address in its /64
// and routes everything else to the device. Tests build theirs with it too.
func newStack(host netip.Addr, mtu int) (*stack.Stack, *channel.Endpoint, tcpip.NICID, error) {
	s := stack.New(stack.Options{
		NetworkProtocols:   []stack.NetworkProtocolFactory{ipv6.NewProtocol},
		TransportProtocols: []stack.TransportProtocolFactory{tcp.NewProtocol, udp.NewProtocol},
	})
	// Room for video bursts and screenshot transfers.
	sack := tcpip.TCPSACKEnabled(true)
	s.SetTransportProtocolOption(tcp.ProtocolNumber, &sack)
	rcv := tcpip.TCPReceiveBufferSizeRangeOption{Min: 4 << 10, Default: 1 << 20, Max: 8 << 20}
	s.SetTransportProtocolOption(tcp.ProtocolNumber, &rcv)
	snd := tcpip.TCPSendBufferSizeRangeOption{Min: 4 << 10, Default: 1 << 20, Max: 8 << 20}
	s.SetTransportProtocolOption(tcp.ProtocolNumber, &snd)
	s.SetOption(tcpip.ReceiveBufferSizeOption{Min: 4 << 10, Default: 1 << 20, Max: 16 << 20})
	moderate := tcpip.TCPModerateReceiveBufferOption(true)
	s.SetTransportProtocolOption(tcp.ProtocolNumber, &moderate)

	link := channel.New(1024, uint32(mtu), "")
	nic := tcpip.NICID(1)
	if err := s.CreateNIC(nic, link); err != nil {
		s.Close()
		return nil, nil, 0, fmt.Errorf("create NIC: %s", err)
	}
	addr := tcpip.ProtocolAddress{
		Protocol:          ipv6.ProtocolNumber,
		AddressWithPrefix: tcpip.AddressWithPrefix{Address: tcpip.AddrFrom16(host.As16()), PrefixLen: 64},
	}
	if err := s.AddProtocolAddress(nic, addr, stack.AddressProperties{}); err != nil {
		s.Close()
		return nil, nil, 0, fmt.Errorf("add address: %s", err)
	}
	s.SetRouteTable([]tcpip.Route{{Destination: header.IPv6EmptySubnet, NIC: nic}})
	return s, link, nic, nil
}

// inbound moves packets from the device into the stack. The lockdown stream
// has no packet boundaries, so each packet is cut by its IPv6 length field.
func (t *Tunnel) inbound() {
	br := bufio.NewReaderSize(t.conn, 256<<10)
	hdr := make([]byte, header.IPv6MinimumSize)
	for {
		if _, err := io.ReadFull(br, hdr); err != nil {
			t.fail(fmt.Errorf("tunnel read: %w", err))
			return
		}
		if hdr[0]>>4 != 6 {
			t.fail(fmt.Errorf("tunnel read: not an IPv6 packet (version %d)", hdr[0]>>4))
			return
		}
		n := int(binary.BigEndian.Uint16(hdr[4:6]))
		pkt := make([]byte, header.IPv6MinimumSize+n)
		copy(pkt, hdr)
		if _, err := io.ReadFull(br, pkt[header.IPv6MinimumSize:]); err != nil {
			t.fail(fmt.Errorf("tunnel read: %w", err))
			return
		}
		t.deliver(pkt)
	}
}

// deliver counts one packet from the device and hands it to the stack,
// which has dealt with it when deliver returns.
func (t *Tunnel) deliver(pkt []byte) {
	t.inPackets.Add(1)
	t.inBytes.Add(uint64(len(pkt)))
	if carriesUDP(pkt) {
		t.inUDP.Add(1)
	}
	pb := stack.NewPacketBuffer(stack.PacketBufferOptions{Payload: buffer.MakeWithData(pkt)})
	t.link.InjectInbound(ipv6.ProtocolNumber, pb)
	pb.DecRef()
}

// carriesUDP reports whether an IPv6 packet carries UDP: its next headers
// lead to UDP, directly or after hop-by-hop, routing, destination options or
// fragment headers, with bytes left for it. Every fragment of a datagram
// carries UDP, not only the first.
func carriesUDP(pkt []byte) bool {
	if len(pkt) < header.IPv6MinimumSize {
		return false
	}
	next, off := pkt[6], header.IPv6MinimumSize
	for off < len(pkt) {
		switch next {
		case uint8(header.UDPProtocolNumber):
			return true
		case uint8(header.IPv6HopByHopOptionsExtHdrIdentifier), uint8(header.IPv6RoutingExtHdrIdentifier),
			uint8(header.IPv6DestinationOptionsExtHdrIdentifier):
			if off+2 > len(pkt) {
				return false
			}
			next, off = pkt[off], off+(int(pkt[off+1])+1)*8
		case uint8(header.IPv6FragmentExtHdrIdentifier):
			if off+8 > len(pkt) {
				return false
			}
			next, off = pkt[off], off+8
		default:
			return false
		}
	}
	return false
}

// outbound moves packets from the stack to the device, one Write each. It
// runs until done is closed, so Close's flush has it write what the stack
// queued last.
func (t *Tunnel) outbound() {
	ctx, cancel := context.WithCancel(context.Background())
	go func() {
		<-t.done
		cancel()
	}()
	for {
		pkt := t.link.ReadContext(ctx)
		if pkt == nil {
			return
		}
		t.writing.Store(true)
		buf := pkt.ToBuffer()
		data := buf.Flatten()
		buf.Release()
		pkt.DecRef()
		_, err := t.conn.Write(data)
		t.writing.Store(false)
		if err != nil {
			t.fail(fmt.Errorf("tunnel write: %w", err))
			return
		}
		t.outPackets.Add(1)
	}
}

// serve accepts go-ios's connections on the local forwarder.
func (t *Tunnel) serve() {
	for {
		c, err := t.listener.Accept()
		if err != nil {
			return
		}
		go t.forward(c)
	}
}

func (t *Tunnel) forward(c net.Conn) {
	defer c.Close()
	c.SetReadDeadline(time.Now().Add(5 * time.Second))
	var pre [20]byte
	if _, err := io.ReadFull(c, pre[:]); err != nil {
		return
	}
	c.SetReadDeadline(time.Time{})
	if netip.AddrFrom16([16]byte(pre[:16])) != t.device {
		return // only the device is reachable through the forwarder
	}
	port := int(binary.LittleEndian.Uint32(pre[16:]))
	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	remote, err := t.DialTCP(ctx, port)
	cancel()
	if err != nil {
		return
	}
	defer remote.Close()
	f := &fwd{local: c, up: make(chan struct{})}
	t.fwdMu.Lock()
	t.fwds[f] = struct{}{}
	t.fwdMu.Unlock()
	defer func() {
		t.fwdMu.Lock()
		delete(t.fwds, f)
		t.fwdMu.Unlock()
	}()
	errc := make(chan error, 2)
	go func() {
		_, err := io.Copy(remote, c)
		remote.CloseWrite()
		close(f.up)
		errc <- err
	}()
	go func() { _, err := io.Copy(c, remote); errc <- err }()
	select {
	case <-errc:
	case <-t.done:
	}
}

func (t *Tunnel) fail(err error) {
	t.errMu.Lock()
	first := t.err == nil
	if first {
		t.err = err
	}
	t.errMu.Unlock()
	if first && t.broken != nil {
		close(t.broken)
	}
	t.Close()
}

// Err reports why the tunnel stopped, or nil while it runs.
func (t *Tunnel) Err() error {
	t.errMu.Lock()
	defer t.errMu.Unlock()
	return t.err
}

// Done is closed when the tunnel stops.
func (t *Tunnel) Done() <-chan struct{} { return t.done }

// HostAddr is this host's address inside the tunnel.
func (t *Tunnel) HostAddr() netip.Addr { return t.host }

// DeviceAddr is the device's address inside the tunnel.
func (t *Tunnel) DeviceAddr() netip.Addr { return t.device }

// RSDPort is the device's RemoteServiceDiscovery port.
func (t *Tunnel) RSDPort() int { return t.rsdPort }

// MTU is the MTU the device granted.
func (t *Tunnel) MTU() int { return t.mtu }

// DialTCP connects to a port on the device through the tunnel.
func (t *Tunnel) DialTCP(ctx context.Context, port int) (*gonet.TCPConn, error) {
	select {
	case <-t.done:
		return nil, errTunnelClosed(t.Err())
	default:
	}
	addr := tcpip.FullAddress{NIC: t.nic, Addr: tcpip.AddrFrom16(t.device.As16()), Port: uint16(port)}
	return gonet.DialContextTCP(ctx, t.stack, addr, ipv6.ProtocolNumber)
}

// ListenTCP binds a TCP listener on the host's tunnel address (port 0 picks
// an ephemeral port), for apps or services on the device to connect back to
// Pinky through the CoreDevice tunnel.
func (t *Tunnel) ListenTCP(port uint16) (*gonet.TCPListener, error) {
	select {
	case <-t.done:
		return nil, errTunnelClosed(t.Err())
	default:
	}
	addr := tcpip.FullAddress{NIC: t.nic, Addr: tcpip.AddrFrom16(t.host.As16()), Port: port}
	return gonet.ListenTCP(t.stack, addr, ipv6.ProtocolNumber)
}

// ListenUDP binds a UDP socket on the host's tunnel address, for the device
// to send media to. bufSize is the receive buffer in bytes.
func (t *Tunnel) ListenUDP(bufSize int) (*gonet.UDPConn, error) {
	var wq waiter.Queue
	ep, terr := t.stack.NewEndpoint(udp.ProtocolNumber, ipv6.ProtocolNumber, &wq)
	if terr != nil {
		return nil, fmt.Errorf("udp endpoint: %s", terr)
	}
	ep.SocketOptions().SetReceiveBufferSize(int64(bufSize), true)
	if terr := ep.Bind(tcpip.FullAddress{NIC: t.nic, Addr: tcpip.AddrFrom16(t.host.As16())}); terr != nil {
		ep.Close()
		return nil, fmt.Errorf("udp bind: %s", terr)
	}
	return gonet.NewUDPConn(&wq, ep), nil
}

// Entry returns a go-ios device entry whose service connections go through
// this tunnel. rsd is the service list from the RSD handshake.
func (t *Tunnel) Entry(base goios.DeviceEntry, rsd goios.RsdPortProvider) goios.DeviceEntry {
	e := base
	e.Address = t.device.String()
	e.Rsd = rsd
	e.UserspaceTUN = true
	e.UserspaceTUNHost = "127.0.0.1"
	e.UserspaceTUNPort = t.listener.Addr().(*net.TCPAddr).Port
	return e
}

// TunnelStats are the tunnel's counters since it opened.
//
// What the stack counts, as gVisor (the version in go.mod) counts it: a
// packet from the device is first checked as IPv6 (IPMalformed) and for its
// destination (IPWrongAddress); UDP in it then goes to the socket bound to
// its port (else UDPNoSocket), which checks its length and checksum
// (UDPMalformed, UDPBadChecksum) before it counts it (UDPReceived) and
// queues it (else UDPBufferDrops). The counters are the stack's, for all
// sockets; while a display stream starts, its socket is the only UDP one.
type TunnelStats struct {
	InPackets  uint64 // packets read from the device
	InBytes    uint64 // their bytes, IPv6 headers included
	InUDP      uint64 // of them, packets that carry UDP (carriesUDP): each fragment counts
	OutPackets uint64 // packets written to the device

	// UDPReceived counts datagrams that reached a bound socket with a good
	// length and checksum, whether its buffer then took them or not.
	UDPReceived uint64
	// UDPBufferDrops counts datagrams of UDPReceived that the socket dropped:
	// its receive buffer was full, or it was closing.
	UDPBufferDrops uint64
	// UDPNoSocket counts datagrams to a port no socket is bound to; the
	// stack answers the well-formed ones with an ICMP port unreachable. They
	// count before any check, so a bad one counts in UDPMalformed or
	// UDPBadChecksum too.
	UDPNoSocket uint64
	// UDPBadChecksum counts datagrams whose checksum is wrong, one left at
	// zero included: IPv6 makes it mandatory, and the stack checks them all.
	UDPBadChecksum uint64
	// UDPMalformed counts datagrams whose length field is below 8 or beyond
	// what the packet holds. A packet too short for a UDP header counts in
	// no UDP counter.
	UDPMalformed uint64
	// IPWrongAddress counts packets to an address other than the host's in
	// the tunnel: another unicast address, a multicast group not joined, a
	// loopback or IPv4-mapped address.
	IPWrongAddress uint64
	// IPMalformed counts packets whose IPv6 header or extension headers do
	// not parse. inbound cuts packets by their length field and refuses all
	// but IPv6 before the stack sees them, so here it is extension headers.
	IPMalformed uint64

	TCPRetransmits uint64 // TCP segments sent again
}

// Stats returns the tunnel's counters.
func (t *Tunnel) Stats() TunnelStats {
	st := t.stack.Stats()
	return TunnelStats{
		InPackets:      t.inPackets.Load(),
		InBytes:        t.inBytes.Load(),
		InUDP:          t.inUDP.Load(),
		OutPackets:     t.outPackets.Load(),
		UDPReceived:    st.UDP.PacketsReceived.Value(),
		UDPBufferDrops: st.UDP.ReceiveBufferErrors.Value(),
		UDPNoSocket:    st.UDP.UnknownPortErrors.Value(),
		UDPBadChecksum: st.UDP.ChecksumErrors.Value(),
		UDPMalformed:   st.UDP.MalformedPacketsReceived.Value(),
		IPWrongAddress: st.IP.InvalidDestinationAddressesReceived.Value(),
		IPMalformed:    st.IP.MalformedPacketsReceived.Value(),
		TCPRetransmits: st.TCP.Retransmits.Value(),
	}
}

// since returns what the counters grew by from then to s.
func (s TunnelStats) since(then TunnelStats) TunnelStats {
	return TunnelStats{
		InPackets:      s.InPackets - then.InPackets,
		InBytes:        s.InBytes - then.InBytes,
		InUDP:          s.InUDP - then.InUDP,
		OutPackets:     s.OutPackets - then.OutPackets,
		UDPReceived:    s.UDPReceived - then.UDPReceived,
		UDPBufferDrops: s.UDPBufferDrops - then.UDPBufferDrops,
		UDPNoSocket:    s.UDPNoSocket - then.UDPNoSocket,
		UDPBadChecksum: s.UDPBadChecksum - then.UDPBadChecksum,
		UDPMalformed:   s.UDPMalformed - then.UDPMalformed,
		IPWrongAddress: s.IPWrongAddress - then.IPWrongAddress,
		IPMalformed:    s.IPMalformed - then.IPMalformed,
		TCPRetransmits: s.TCPRetransmits - then.TCPRetransmits,
	}
}

const (
	// tunnelHoldWait bounds how long Close waits for goodbyes under way
	// (hold): each ends within raxByeWait of its start.
	tunnelHoldWait = raxByeWait + 250*time.Millisecond
	// tunnelFlushWait bounds how long Close lets the last packets out: what
	// go-ios wrote by then, the FINs, and the stack's queue. Over USB a
	// packet goes out in well under a millisecond.
	tunnelFlushWait = 200 * time.Millisecond
	// forwardDrain is how long a connection still open at Close has to pass
	// on what go-ios already wrote to it before its FIN.
	forwardDrain = 20 * time.Millisecond
	// flushPoll and flushQuiet: the stack's queue counts as written once
	// outbound found it empty, and wrote nothing, flushQuiet polls in a row.
	flushPoll  = 2 * time.Millisecond
	flushQuiet = 5
)

// hold keeps Close from tearing the tunnel down until release is called,
// or tunnelHoldWait passed: a goodbye under way holds it, so its last words
// reach the device. It refuses (ok false) once Close began.
func (t *Tunnel) hold() (release func(), ok bool) { return t.holds.add() }

// ended reports whether the tunnel ended, or began to end its connections:
// a connection that closed then did not close by the device's choice.
func (t *Tunnel) ended() bool {
	if t.Err() != nil {
		return true
	}
	select {
	case <-t.ending:
		return true
	case <-t.done:
		return true
	default:
		return false
	}
}

// Close tears the tunnel down. It is safe to call more than once. A tunnel
// that still works first waits for goodbyes under way (hold), ends the
// forwarder's connections after what go-ios wrote to them, and lets the
// stack's queue out, so last words and FINs reach the device; a broken
// one closes at once.
func (t *Tunnel) Close() error {
	t.closeOnce.Do(func() {
		if t.listener == nil { // a test's tunnel, with nothing behind it
			close(t.done)
			return
		}
		tunnels.Lock()
		if p := t.listener.Addr().(*net.TCPAddr).Port; tunnels.m[p] == t {
			delete(tunnels.m, p)
		}
		tunnels.Unlock()
		t.listener.Close() // no new connections
		if t.Err() == nil {
			t.holds.wait(cmp.Or(t.holdWait, tunnelHoldWait), t.broken)
			close(t.ending)
			t.flush(cmp.Or(t.flushWait, tunnelFlushWait))
		}
		close(t.done)
		t.conn.Close()
		t.link.Close()
		t.stack.Close()
	})
	return nil
}

// flush ends the forwarder's connections after what go-ios wrote to them,
// and lets outbound write what the stack queued, for up to d or until the
// tunnel breaks.
func (t *Tunnel) flush(d time.Duration) {
	timer := time.NewTimer(d)
	defer timer.Stop()
	t.fwdMu.Lock()
	fs := make([]*fwd, 0, len(t.fwds))
	for f := range t.fwds {
		fs = append(fs, f)
	}
	t.fwdMu.Unlock()
	for _, f := range fs {
		f.local.SetReadDeadline(time.Now().Add(forwardDrain))
	}
	for _, f := range fs {
		select {
		case <-f.up:
		case <-timer.C:
			return
		case <-t.broken:
			return
		}
	}
	tick := time.NewTicker(flushPoll)
	defer tick.Stop()
	for quiet, sent := 0, t.outPackets.Load(); quiet < flushQuiet; {
		select {
		case <-tick.C:
		case <-timer.C:
			return
		case <-t.broken:
			return
		}
		now := t.outPackets.Load()
		if t.link.NumQueued() == 0 && !t.writing.Load() && now == sent {
			quiet++
		} else {
			quiet = 0
		}
		sent = now
	}
}

// inFlight counts calls under way that something waits for before it goes
// on: goodbyes before their tunnel closes (Tunnel.hold), a phone's Close
// before Pinky quits (Provider.Close).
type inFlight struct {
	mu     sync.Mutex
	n      int
	idle   chan struct{} // closed when n drops to 0 while wait waits
	closed bool          // wait began: no new calls
}

// add counts one call until done; done may be called more than once. Once
// wait began it refuses: ok is false, and done does nothing.
func (f *inFlight) add() (done func(), ok bool) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.closed {
		return func() {}, false
	}
	f.n++
	var once sync.Once
	return func() {
		once.Do(func() {
			f.mu.Lock()
			defer f.mu.Unlock()
			f.n--
			if f.n == 0 && f.idle != nil {
				close(f.idle)
				f.idle = nil
			}
		})
	}, true
}

// wait refuses new calls and waits for those under way, for up to d or
// until stop is closed. It reports whether they all ended.
func (f *inFlight) wait(d time.Duration, stop <-chan struct{}) bool {
	f.mu.Lock()
	f.closed = true
	if f.n == 0 {
		f.mu.Unlock()
		return true
	}
	if f.idle == nil {
		f.idle = make(chan struct{})
	}
	idle := f.idle
	f.mu.Unlock()
	t := time.NewTimer(d)
	defer t.Stop()
	select {
	case <-idle:
		return true
	case <-t.C:
	case <-stop:
	}
	return false
}

func errTunnelClosed(cause error) error {
	if cause != nil {
		return fmt.Errorf("tunnel closed: %w", cause)
	}
	return errors.New("tunnel closed")
}
