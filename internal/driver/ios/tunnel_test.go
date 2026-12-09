package ios

import (
	"bytes"
	"errors"
	"net"
	"net/netip"
	"testing"
	"time"

	"gvisor.dev/gvisor/pkg/tcpip"
	"gvisor.dev/gvisor/pkg/tcpip/checksum"
	"gvisor.dev/gvisor/pkg/tcpip/header"
)

var (
	testTunnelHost   = netip.MustParseAddr("fd7b:2e8c:1d3a::2")
	testTunnelDevice = netip.MustParseAddr("fd7b:2e8c:1d3a::1")
)

// newTestTunnel is a tunnel with the real stack and nothing behind it:
// packets from the device go in through deliver, and what the stack sends
// back stays queued on its link.
func newTestTunnel(t *testing.T) *Tunnel {
	t.Helper()
	s, link, nic, err := newStack(testTunnelHost, 1280)
	if err != nil {
		t.Fatal(err)
	}
	tn := &Tunnel{stack: s, link: link, nic: nic, host: testTunnelHost, device: testTunnelDevice, mtu: 1280, done: make(chan struct{})}
	t.Cleanup(func() {
		tn.Close() // a tunnel without a listener leaves its stack open
		link.Close()
		s.Close()
	})
	return tn
}

// udpPacket is an IPv6 packet from src to dst carrying one UDP datagram,
// its checksum right.
func udpPacket(src, dst netip.Addr, srcPort, dstPort uint16, payload []byte) []byte {
	n := header.UDPMinimumSize + len(payload)
	b := make([]byte, header.IPv6MinimumSize+n)
	from, to := tcpip.AddrFrom16(src.As16()), tcpip.AddrFrom16(dst.As16())
	header.IPv6(b).Encode(&header.IPv6Fields{
		PayloadLength: uint16(n), TransportProtocol: header.UDPProtocolNumber, HopLimit: 64, SrcAddr: from, DstAddr: to,
	})
	u := header.UDP(b[header.IPv6MinimumSize:])
	u.Encode(&header.UDPFields{SrcPort: srcPort, DstPort: dstPort, Length: uint16(n)})
	copy(u.Payload(), payload)
	xsum := header.PseudoHeaderChecksum(header.UDPProtocolNumber, from, to, uint16(n))
	u.SetChecksum(^u.CalculateChecksum(checksum.Checksum(payload, xsum)))
	return b
}

// The tunnel's counters say where each packet from the device went: each
// kind of packet moves its own counter, and only the good datagram to the
// bound port reaches the socket. Dropping any counter from Stats (or from
// since) fails a case.
func TestTunnelStatsCounts(t *testing.T) {
	tn := newTestTunnel(t)
	conn, err := tn.ListenUDP(1 << 20)
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close()
	port := uint16(conn.LocalAddr().(*net.UDPAddr).Port)
	const devPort = 51000
	payload := []byte("an RTP packet, or close enough")
	udp := func(dst netip.Addr, dstPort uint16) []byte {
		return udpPacket(testTunnelDevice, dst, devPort, dstPort, payload)
	}
	udpHdr := func(pkt []byte) header.UDP { return header.UDP(pkt[header.IPv6MinimumSize:]) }

	toSocket := udp(testTunnelHost, port)
	badChecksum := udp(testTunnelHost, port)
	badChecksum[len(badChecksum)-1] ^= 0xff // changed after its checksum was made
	badLength := udp(testTunnelHost, port)
	udpHdr(badLength).SetLength(uint16(header.UDPMinimumSize + len(payload) + 1))
	zeroChecksum := udp(testTunnelHost, 9)
	udpHdr(zeroChecksum).SetChecksum(0)
	// A destination options header that says it is 24 bytes long in a
	// packet that has 8 bytes after its IPv6 header.
	badExtension := make([]byte, header.IPv6MinimumSize+8)
	header.IPv6(badExtension).Encode(&header.IPv6Fields{
		PayloadLength: 8, TransportProtocol: tcpip.TransportProtocolNumber(header.IPv6DestinationOptionsExtHdrIdentifier),
		HopLimit: 64, SrcAddr: tcpip.AddrFrom16(testTunnelDevice.As16()), DstAddr: tcpip.AddrFrom16(testTunnelHost.As16()),
	})
	badExtension[header.IPv6MinimumSize] = uint8(header.UDPProtocolNumber)
	badExtension[header.IPv6MinimumSize+1] = 2

	for _, tc := range []struct {
		name string
		pkt  []byte
		want TunnelStats // besides InPackets and InBytes
	}{
		{"to the bound port", toSocket, TunnelStats{InUDP: 1, UDPReceived: 1}},
		{"to a port without a socket", udp(testTunnelHost, 9), TunnelStats{InUDP: 1, UDPNoSocket: 1}},
		{"bad checksum", badChecksum, TunnelStats{InUDP: 1, UDPBadChecksum: 1}},
		{"zero checksum to a port without a socket", zeroChecksum, TunnelStats{InUDP: 1, UDPNoSocket: 1, UDPBadChecksum: 1}},
		{"length beyond the packet", badLength, TunnelStats{InUDP: 1, UDPMalformed: 1}},
		{"to another address", udp(netip.MustParseAddr("fd7b:2e8c:1d3a::3"), port), TunnelStats{InUDP: 1, IPWrongAddress: 1}},
		{"truncated extension header", badExtension, TunnelStats{IPMalformed: 1}},
	} {
		before := tn.Stats()
		tn.deliver(tc.pkt)
		want := tc.want
		want.InPackets, want.InBytes = 1, uint64(len(tc.pkt))
		if got := tn.Stats().since(before); got != want {
			t.Errorf("%s:\n got %+v\nwant %+v", tc.name, got, want)
		}
	}

	buf := make([]byte, 2048)
	conn.SetReadDeadline(time.Now().Add(time.Second))
	n, from, err := conn.ReadFrom(buf)
	if err != nil {
		t.Fatalf("read the datagram to the bound port: %v", err)
	}
	if !bytes.Equal(buf[:n], payload) || from.String() != netip.AddrPortFrom(testTunnelDevice, devPort).String() {
		t.Errorf("read %q from %v", buf[:n], from)
	}
	// Nothing else reached the socket.
	conn.SetReadDeadline(time.Now().Add(50 * time.Millisecond))
	var ne net.Error
	if n, from, err := conn.ReadFrom(buf); !errors.As(err, &ne) || !ne.Timeout() {
		t.Errorf("another read: %q from %v, %v", buf[:n], from, err)
	}
}

func TestCarriesUDP(t *testing.T) {
	udp := udpPacket(testTunnelDevice, testTunnelHost, 51000, 52000, []byte("rtp"))
	withExt := func(id header.IPv6ExtensionHeaderIdentifier, ext []byte) []byte {
		pkt := append(append(bytes.Clone(udp[:header.IPv6MinimumSize]), ext...), udp[header.IPv6MinimumSize:]...)
		pkt[6] = uint8(id)
		return pkt
	}
	frag := []byte{uint8(header.UDPProtocolNumber), 0, 0, 1, 0, 0, 0, 7} // offset 0, more fragments
	opts := []byte{uint8(header.UDPProtocolNumber), 0, 1, 4, 0, 0, 0, 0} // 8 bytes, a PadN
	tcp := bytes.Clone(udp)
	tcp[6] = uint8(header.TCPProtocolNumber)
	for _, tc := range []struct {
		name string
		pkt  []byte
		want bool
	}{
		{"UDP", udp, true},
		{"TCP", tcp, false},
		{"a fragment", withExt(header.IPv6FragmentExtHdrIdentifier, frag), true},
		{"after destination options", withExt(header.IPv6DestinationOptionsExtHdrIdentifier, opts), true},
		{"after a truncated header", withExt(header.IPv6DestinationOptionsExtHdrIdentifier, opts)[:header.IPv6MinimumSize+1], false},
		{"no bytes for UDP", udp[:header.IPv6MinimumSize], false},
		{"shorter than an IPv6 header", udp[:20], false},
	} {
		if got := carriesUDP(tc.pkt); got != tc.want {
			t.Errorf("%s: %v", tc.name, got)
		}
	}
}
