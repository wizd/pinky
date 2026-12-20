package netmux

import (
	"context"
	"crypto/hkdf"
	"crypto/hmac"
	"crypto/sha256"
	"crypto/sha512"
	"encoding/base64"
	"log/slog"
	"net"
	"net/netip"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/DIYgod/pinky/internal/driver/android/mdns"
	goios "github.com/danielpaulus/go-ios/ios"
)

// ServiceType is the service an iPhone or iPad advertises on the network
// for a computer it paired with while Wi-Fi connections are on for it.
const ServiceType = "_apple-mobdev2._tcp"

// LockdownPort is lockdown's port on the phone.
const LockdownPort = 62078

// Source is a search for DNS-SD services: an *mdns.Browser.
type Source interface {
	Services() []mdns.Service
	Err() error
	Close() error
}

// PairInfo is what the Finder needs of a phone's pair record.
type PairInfo struct {
	HostID  string // the computer's id for the phone, which keys the TXT record's tags
	WiFiMAC string // the phone's Wi-Fi address: "08:87:c7:2a:8a:db"
}

// Finder looks for the phones this computer paired with on the network and
// gives the Mux those that answer.
//
// A phone with Wi-Fi connections on advertises ServiceType for each
// computer it paired with. From iOS 26.4 the instance's name holds a
// private Wi-Fi address, and the TXT record says which computer the
// record is for: an identifier and tags, each the first 8 bytes of
// HMAC-SHA256(HKDF-SHA512(HostID), identifier), base64 (as Apple's
// AMDIsTXTRecordForUDID reads them; netmuxd matches the same way). Older
// phones name the instance after their Wi-Fi address, which the pair
// record holds.
//
// The records are no proof either way: they live long (the PTR record 75
// minutes), so one stays after the phone left or went to sleep, and one
// can lack its TXT strings or address for a while though the phone is
// there. So once a record matched, the Finder remembers its name and the
// phone's address, and lockdown decides: it lists a phone while lockdown
// on it takes a connection, and drops it once lockdown has not answered for
// dropAfter from the first time it did not. A phone dropped at once took
// Pinky's session on it down with it. Lockdown is asked at every look while a phone is new or has just
// stopped answering, and less often, up to every probeSteady, while it
// keeps answering or keeps not answering; the search's questions back off
// too (mdns.Options.MaxEvery), since every phone on the network answers
// them.
//
// Nor do the records prove that an address is the phone's: anyone on the
// network can send one with the phone's name and TXT strings, which go out
// in the clear, and another address. Lockdown's TLS is pinned to the pair
// record, but WebDriverAgent's HTTP below iOS 27 is not, so whoever answers
// at a phone's address would see what Pinky types. So a listed phone stays
// at its address on Wi-Fi while lockdown there answers, whatever the records
// say, and goes to another address they name only once it has not answered
// there for dropAfter, or at once when that one is on the cable's link
// (phoneLink); a phone not listed goes back to the address it was last
// listed at while its records still name that one. Records that name an
// address no phone can have, such as this computer's own, are skipped
// (usableAddrs).
type Finder struct {
	Mux   *Mux
	UDIDs func() []string // the phones this computer paired with
	Log   *slog.Logger

	// Accept, when set, is the only addresses a phone is listed at, of
	// those its records name: on macOS a phone's address on its own
	// Personal Hotspot, where Apple's usbmuxd does not reach it.
	Accept func(netip.Addr) bool

	// Direct, when set, returns addresses where lockdown is asked which
	// phone it is, whatever the records say: on macOS the address of the
	// phone whose own Personal Hotspot this computer is on, whose records
	// may not come at all (#331). A phone no record matched is found
	// there only when lockdown there gives its UDID, or, when it gives
	// none (#377), takes a session with the phone's pair record: the phone
	// that hosts the hotspot may be someone else's.
	Direct func() []netip.Addr

	// Interval is how often the Finder looks; 3 s when zero.
	Interval time.Duration

	// For tests.
	BrowseFn func() (Source, error)
	PairFn   func(udid string) (PairInfo, error)
	ProbeFn  func(ctx context.Context, addr netip.Addr) bool
	// IdentifyFn: identifyLockdown.
	IdentifyFn func(ctx context.Context, addr netip.Addr) (udid string, answered bool)
	// VerifyFn: Mux.verifyLockdown.
	VerifyFn func(ctx context.Context, addr netip.Addr, udid string) bool
	NowFn    func() time.Time
	LocalFn  func() []netip.Addr // this computer's addresses
}

const (
	// dropAfter is how long lockdown on a listed phone may not answer
	// before the phone is dropped: longer than the computer's Wi-Fi drops
	// for while it renews its address (8 s and 36 s on arch on a hotel
	// Wi-Fi), so that one does not end Pinky's session on the phone.
	dropAfter = 45 * time.Second
	// pairRetry is how soon a pair record that could not be read is read
	// again.
	pairRetry = time.Minute
	// browseRetry is how soon a search that could not start is started
	// again.
	browseRetry = time.Minute
	// probeTimeout bounds one lockdown connection.
	probeTimeout = 2 * time.Second
	// probeSteady is the longest lockdown on a phone goes unasked: the wait
	// doubles from the Finder's Interval while the phone keeps answering,
	// or keeps not answering. Well below dropAfter, so that a listed phone
	// that left is asked again, at every look, before it is dropped.
	probeSteady = 30 * time.Second
	// askEvery is the longest the search goes between rounds of questions
	// (mdns.Options.MaxEvery); a phone that joins the network announces
	// itself anyway.
	askEvery = time.Minute
	// identifyEvery is how soon lockdown at a Direct address is asked
	// again which phone it is.
	identifyEvery = 10 * time.Second
	// verifyTimeout bounds one lockdown session that checks which phone
	// is at a Direct address: the connection, the session's TLS and the
	// UDID read in it.
	verifyTimeout = 4 * time.Second
)

// Run looks for phones until ctx ends, and then lists none.
func (f *Finder) Run(ctx context.Context) {
	log := f.logOrDiscard()
	interval := f.interval()
	s := newFindState(f, log)
	defer func() {
		f.Mux.SetPhones(nil)
		if s.src != nil {
			s.src.Close()
		}
	}()
	t := time.NewTicker(interval)
	defer t.Stop()
	for {
		s.tick(ctx)
		select {
		case <-ctx.Done():
			return
		case <-t.C:
		}
	}
}

func (f *Finder) interval() time.Duration {
	if f.Interval <= 0 {
		return 3 * time.Second
	}
	return f.Interval
}

func newFindState(f *Finder, log *slog.Logger) *findState {
	return &findState{f: f, log: log, pairs: map[string]pairEntry{}, failSince: map[string]time.Time{}, names: map[string]string{},
		listed: map[string]netip.Addr{}, last: map[string]netip.Addr{}, seen: map[string]bool{}, probes: map[string]probeState{},
		direct: map[netip.Addr]directState{}}
}

func (f *Finder) logOrDiscard() *slog.Logger {
	if f.Log == nil {
		return slog.New(slog.DiscardHandler)
	}
	return f.Log
}

type findState struct {
	f        *Finder
	log      *slog.Logger
	src      Source
	srcErrAt time.Time
	pairs    map[string]pairEntry
	// failSince is when lockdown on a listed phone first did not answer,
	// by UDID, until it answers again.
	failSince map[string]time.Time
	names     map[string]string // instance name to UDID, once matched
	listed    map[string]netip.Addr
	last      map[string]netip.Addr // the address a phone was last listed at, also once dropped
	seen      map[string]bool       // found before
	probes    map[string]probeState // by UDID: when lockdown is next asked
	direct    map[netip.Addr]directState
}

// directState is what lockdown at a Direct address said it is, and when
// it is asked again.
type directState struct {
	udid     string // "" when it did not tell
	answered bool
	verified bool // udid is the phone whose pair record lockdown took a session with, as it gave none
	next     time.Time
	logged   string // the UDID it last said, "?" for none though it answered
}

// probeState is when lockdown on a phone is asked next, and what it said
// last.
type probeState struct {
	addr  netip.Addr
	ok    bool
	every time.Duration // the wait after the last time
	next  time.Time
}

type pairEntry struct {
	info   PairInfo
	failed time.Time // zero once read
}

func (s *findState) now() time.Time {
	if s.f.NowFn != nil {
		return s.f.NowFn()
	}
	return time.Now()
}

func (s *findState) tick(ctx context.Context) {
	now := s.now()
	if s.src == nil && (s.srcErrAt.IsZero() || now.Sub(s.srcErrAt) >= browseRetry) {
		browse := s.f.BrowseFn
		if browse == nil {
			browse = func() (Source, error) {
				return mdns.Browse([]string{ServiceType}, mdns.Options{MulticastAnswers: true, MaxEvery: askEvery})
			}
		}
		src, err := browse()
		if err != nil {
			s.srcErrAt = now
			s.log.Warn("iphone: cannot look for iPhones and iPads on the network", "err", err)
		} else {
			s.src = src
		}
	}
	if s.src == nil && s.f.Direct == nil {
		return
	}

	// The pair records of the phones this computer paired with.
	read := s.f.PairFn
	if read == nil {
		read = s.f.Mux.readPair
	}
	var udids []string
	if s.f.UDIDs != nil {
		udids = s.f.UDIDs()
	}
	known := map[string]PairInfo{}
	for _, id := range udids {
		e, ok := s.pairs[id]
		if !ok || (!e.failed.IsZero() && now.Sub(e.failed) >= pairRetry) {
			info, err := read(id)
			if err != nil || (info.HostID == "" && info.WiFiMAC == "") {
				e = pairEntry{failed: now}
				s.log.Debug("netmux: cannot read the pair record", "device", id, "err", err)
			} else {
				e = pairEntry{info: info}
			}
			s.pairs[id] = e
		}
		if e.failed.IsZero() {
			known[id] = e.info
		}
	}

	// The phones on the network, and whether they answer: those whose
	// record matched, now or before, and those listed.
	addrs := map[string][]netip.Addr{}
	var own []netip.Addr // this computer's addresses, read once a record matched
	ownRead := false
	var svcs []mdns.Service
	if s.src != nil {
		svcs = s.src.Services()
	}
	for _, svc := range svcs {
		id := Match(svc, known)
		if id != "" {
			s.names[svc.Instance] = id
		} else if id = s.names[svc.Instance]; id != "" {
			s.log.Debug("netmux: a record without its TXT strings; matched by its name before", "device", id)
		}
		if id == "" {
			continue
		}
		if !ownRead {
			own, ownRead = s.localAddrs(), true
		}
		list, refused := usableAddrs(svc, own)
		if len(refused) > 0 {
			s.log.Debug("netmux: a record names addresses no phone can have; skipped", "device", id, "addrs", refused)
		}
		if s.f.Accept != nil {
			list = slices.DeleteFunc(list, func(a netip.Addr) bool { return !s.f.Accept(a) })
		}
		addrs[id] = append(addrs[id], list...)
	}
	s.findDirect(ctx, now, known, addrs)
	// Where lockdown is asked about each phone. One listed on Wi-Fi is asked
	// there, whatever its records say; another address they name is alt,
	// where it goes once lockdown no longer answers there: at once when
	// that is on the cable's link, after dropAfter otherwise (a sleeping
	// phone does not answer for a while about every minute, and a record
	// replayed with someone else's address must not take it then).
	found := map[string]netip.Addr{}
	alt := map[string]netip.Addr{}
	for id, list := range addrs {
		cur, listed := s.listed[id]
		last := cur
		if !listed {
			last = s.last[id]
		}
		addr, ok := pickAddr(list, last)
		if !ok {
			continue
		}
		if listed && addr != cur && !phoneLink.Contains(cur) {
			s.log.Debug("netmux: a listed phone's records name another address; staying while lockdown answers where it is", "device", id, "addr", cur, "other", addr)
			found[id], alt[id] = cur, addr
			continue
		}
		found[id] = addr
	}
	for id, addr := range s.listed {
		if _, ok := found[id]; !ok {
			s.log.Debug("netmux: a listed phone's record or address is missing; asking lockdown at its last address", "device", id)
			found[id] = addr
		}
	}
	probe := s.f.ProbeFn
	if probe == nil {
		probe = probeLockdown
	}
	// Lockdown is asked about the phones whose turn it is, or whose address
	// changed; for the others its last answer stands. A phone that would go
	// to the cable's link is asked at every look, so that it goes at once.
	answered := map[string]bool{}
	probed := map[string]bool{}
	var mu sync.Mutex
	var wg sync.WaitGroup
	for id, addr := range found {
		if other, kept := alt[id]; !kept || !phoneLink.Contains(other) {
			if ps, ok := s.probes[id]; ok && ps.addr == addr && now.Before(ps.next) {
				answered[id] = ps.ok
				continue
			}
		}
		probed[id] = true
		wg.Add(1)
		go func() {
			defer wg.Done()
			ok := probe(ctx, addr)
			mu.Lock()
			answered[id] = ok
			mu.Unlock()
		}()
	}
	wg.Wait()
	if ctx.Err() != nil {
		return
	}
	for id, other := range alt {
		if answered[id] {
			continue
		}
		if !phoneLink.Contains(other) {
			since, failing := s.failSince[id]
			if !failing || now.Sub(since) < dropAfter {
				continue
			}
		}
		if probe(ctx, other) {
			level := slog.LevelInfo // worth a line: so a forged record would show
			if phoneLink.Contains(other) {
				level = slog.LevelDebug
			}
			s.log.Log(ctx, level, "iphone: lockdown no longer answers at the phone's address; moving to the other one its records name", "device", id, "from", found[id], "to", other)
			found[id], answered[id], probed[id] = other, true, true
		}
	}
	for id := range probed {
		s.probes[id] = s.nextProbe(now, id, found[id], answered[id])
	}
	for id := range s.probes {
		if _, ok := found[id]; !ok {
			delete(s.probes, id)
		}
	}

	next := map[string]netip.Addr{}
	for id, addr := range found {
		if answered[id] {
			delete(s.failSince, id)
			next[id] = addr
			continue
		}
		// Counted from the first time it did not answer, not from its last
		// answer, which may be probeSteady older.
		if _, ok := s.listed[id]; ok {
			since, failing := s.failSince[id]
			if !failing {
				since = now
				s.failSince[id] = now
			}
			if now.Sub(since) < dropAfter {
				s.log.Debug("netmux: lockdown did not answer; still listed", "device", id, "since", now.Sub(since).Round(time.Second))
				next[id] = s.listed[id]
			}
		}
	}
	// A phone that sleeps comes and goes every minute or so: only the
	// first time is worth a line.
	for id, addr := range next {
		if old, ok := s.listed[id]; !ok || old != addr {
			if !s.seen[id] {
				s.seen[id] = true
				s.log.Info("iphone: found on Wi-Fi", "device", id, "addr", addr)
			} else {
				s.log.Debug("iphone: back on Wi-Fi", "device", id, "addr", addr)
			}
		}
	}
	for id := range s.listed {
		if _, ok := next[id]; !ok {
			s.log.Debug("iphone: no longer on Wi-Fi", "device", id)
			delete(s.failSince, id)
			// Asked again at the next look, should it answer again.
			delete(s.probes, id)
		}
	}
	s.listed = next
	for id, addr := range next {
		s.last[id] = addr
	}
	var list []Phone
	for id, addr := range next {
		list = append(list, Phone{UDID: id, Addr: addr})
	}
	sort.Slice(list, func(i, j int) bool { return list[i].UDID < list[j].UDID })
	s.f.Mux.SetPhones(list)
}

// findDirect adds to addrs the phones at the Direct addresses that no
// record names an address of (Accept's) and that are not listed: lockdown there says which phone
// it is, and is asked again every identifyEvery. When it answers but gives
// no UDID, as iOS does without a session (#377), it is asked for a session
// with each such phone's pair record in turn: the session's TLS is pinned
// to the phone's certificate, so one it takes is that phone's.
func (s *findState) findDirect(ctx context.Context, now time.Time, known map[string]PairInfo, addrs map[string][]netip.Addr) {
	if s.f.Direct == nil {
		return
	}
	var unseen []string
	for id := range known {
		_, listed := s.listed[id]
		if len(addrs[id]) == 0 && !listed {
			unseen = append(unseen, id)
		}
	}
	sort.Strings(unseen)
	taken := map[netip.Addr]bool{} // an address a phone's records name, or a listed phone is at
	for _, list := range addrs {
		for _, a := range list {
			taken[a] = true
		}
	}
	for _, a := range s.listed {
		taken[a] = true
	}
	identify := s.f.IdentifyFn
	if identify == nil {
		identify = identifyLockdown
	}
	verify := s.f.VerifyFn
	if verify == nil {
		verify = s.f.Mux.verifyLockdown
	}
	for _, a := range s.f.Direct() {
		if taken[a] || (s.f.Accept != nil && !s.f.Accept(a)) {
			continue
		}
		e, ok := s.direct[a]
		if !ok || !now.Before(e.next) {
			if len(unseen) == 0 {
				continue
			}
			e.udid, e.answered = identify(ctx, a)
			e.verified = false
			if e.udid == "" && e.answered {
				for _, id := range unseen {
					if verify(ctx, a, id) {
						e.udid, e.verified = id, true
						break
					}
				}
			}
			e.next = now.Add(identifyEvery)
			s.direct[a] = e
		}
		say := e.udid
		if say == "" && e.answered {
			say = "?"
		}
		if e.logged != say {
			e.logged = say
			s.direct[a] = e
			switch {
			case say == "?":
				s.log.Info("iphone: lockdown answers where a phone may be, but does not say which phone it is, nor takes a session with a missing phone's pair record", "addr", a)
			case e.verified && slices.Contains(unseen, say):
				s.log.Info("iphone: no record names the phone on the network; lockdown at the address does not say which phone it is, but takes a session with this one's pair record", "device", say, "addr", a)
			case slices.Contains(unseen, say):
				s.log.Info("iphone: no record names the phone on the network; lockdown at the address says it is there", "device", say, "addr", a)
			case say != "":
				s.log.Debug("netmux: lockdown at the address is another phone's", "addr", a)
			}
		}
		if e.udid != "" && slices.Contains(unseen, e.udid) {
			addrs[e.udid] = append(addrs[e.udid], a)
		}
	}
}

// identifyLockdown asks lockdown at addr which phone it is: the UDID it
// gives without a session, or "" when it gives none. answered is false
// when nothing there takes a connection.
func identifyLockdown(ctx context.Context, addr netip.Addr) (udid string, answered bool) {
	d := net.Dialer{Timeout: probeTimeout}
	c, err := d.DialContext(ctx, "tcp", netip.AddrPortFrom(addr, LockdownPort).String())
	if err != nil {
		return "", false
	}
	defer c.Close()
	c.SetDeadline(time.Now().Add(probeTimeout))
	v, err := goios.NewLockDownConnection(goios.NewDeviceConnectionWithConn(c)).GetValue("UniqueDeviceID")
	if err != nil {
		return "", true
	}
	id, _ := v.(string)
	return strings.TrimSpace(id), true
}

// verifyLockdown reports whether lockdown at addr is the phone udid
// (verifySession), with the phone's pair record.
func (m *Mux) verifyLockdown(ctx context.Context, addr netip.Addr, udid string) bool {
	if m == nil {
		return false
	}
	rec, err := m.pairRecord(udid)
	if err != nil || len(rec.DeviceCertificate) == 0 || len(rec.HostCertificate) == 0 {
		return false
	}
	ctx, cancel := context.WithTimeout(ctx, verifyTimeout)
	defer cancel()
	var d net.Dialer
	c, err := d.DialContext(ctx, "tcp", netip.AddrPortFrom(addr, LockdownPort).String())
	if err != nil {
		return false
	}
	deadline, _ := ctx.Deadline()
	c.SetDeadline(deadline)
	return verifySession(c, rec, udid)
}

// verifySession reports whether lockdown on c, which it closes, is the
// phone udid: it takes a session with the phone's pair record rec, whose
// TLS go-ios pins to the record's device certificate, and gives udid as
// its UDID in it. A record without that certificate proves nothing, nor
// does a session without TLS, so neither counts.
func verifySession(c net.Conn, rec goios.PairRecord, udid string) bool {
	lc := goios.NewLockDownConnection(goios.NewDeviceConnectionWithConn(c))
	defer lc.Close()
	if len(rec.DeviceCertificate) == 0 {
		return false
	}
	resp, err := lc.StartSession(rec)
	if err != nil || !resp.EnableSessionSSL {
		return false
	}
	v, err := lc.GetValue("UniqueDeviceID")
	if err != nil {
		return false
	}
	id, _ := v.(string)
	return strings.TrimSpace(id) == udid
}

// nextProbe says when lockdown on a phone is asked again after it answered
// ok, or not: at the next look while the phone is new or a listed one has
// just stopped answering, and twice as long each time, up to probeSteady,
// while it keeps answering or keeps not answering.
func (s *findState) nextProbe(now time.Time, id string, addr netip.Addr, ok bool) probeState {
	interval := s.f.interval()
	last, had := s.probes[id]
	every := interval
	_, listed := s.listed[id]
	switch {
	case !had || last.addr != addr || last.ok != ok:
		// New, moved, or it changed its answer.
	case !ok && listed:
		// Just stopped answering: asked at every look until it is dropped.
	default:
		every = min(2*last.every, probeSteady)
	}
	return probeState{addr: addr, ok: ok, every: every, next: now.Add(every)}
}

// usableAddrs returns the service's IPv4 addresses that can be a phone's,
// and those it names that cannot: unspecified, loopback, multicast or
// broadcast ones (mdns.Usable), and this computer's own (own), where
// whatever listens on LockdownPort would get what Pinky sends the phone.
// Addresses outside this computer's networks stay: an mDNS reflector
// brings records from other ones. Link-local IPv6 addresses need an
// interface to dial, which usbmuxd's clients do not give.
func usableAddrs(svc mdns.Service, own []netip.Addr) (ok, refused []netip.Addr) {
	for _, a := range svc.Addrs {
		switch {
		case !a.Is4():
		case !mdns.Usable(a) || slices.Contains(own, a):
			refused = append(refused, a)
		default:
			ok = append(ok, a)
		}
	}
	return ok, refused
}

// localAddrs returns this computer's addresses.
func (s *findState) localAddrs() []netip.Addr {
	if s.f.LocalFn != nil {
		return s.f.LocalFn()
	}
	ifAddrs, err := net.InterfaceAddrs()
	if err != nil {
		s.log.Debug("netmux: cannot read this computer's addresses", "err", err)
		return nil
	}
	var out []netip.Addr
	for _, a := range ifAddrs {
		if n, ok := a.(*net.IPNet); ok {
			if ip, ok := netip.AddrFromSlice(n.IP); ok {
				out = append(out, ip.Unmap())
			}
		}
	}
	return out
}

// phoneLink is the network an iPhone makes with a computer on its cable
// (and for its Personal Hotspot), where the phone is 172.20.10.1. On a
// cable the phone answers the search there too, and lockdown answers there,
// but it is not Wi-Fi and it goes with the cable: with both, the phone's
// address flipped between the two every few seconds, a new attach each
// time (Windows, "Apple Mobile Device Ethernet", 2026-11-09).
var phoneLink = netip.MustParsePrefix("172.20.10.0/28")

// pickAddr picks the address a phone is listed at among those its records
// name: one outside phoneLink when there is one, and the one it was listed
// at (last) while that is still among the best, so it does not move.
func pickAddr(addrs []netip.Addr, last netip.Addr) (netip.Addr, bool) {
	var best []netip.Addr
	for _, a := range addrs {
		if !phoneLink.Contains(a) {
			best = append(best, a)
		}
	}
	if len(best) == 0 {
		best = addrs
	}
	if len(best) == 0 {
		return netip.Addr{}, false
	}
	if slices.Contains(best, last) {
		return last, true
	}
	slices.SortFunc(best, netip.Addr.Compare)
	return best[0], true
}

// Match returns the UDID of the phone that advertises svc for this
// computer, among the phones in pairs, or "".
func Match(svc mdns.Service, pairs map[string]PairInfo) string {
	ids := make([]string, 0, len(pairs))
	for id := range pairs {
		ids = append(ids, id)
	}
	sort.Strings(ids)

	var identifier string
	var tags [][8]byte
	for _, kv := range svc.TXT {
		k, v, ok := strings.Cut(kv, "=")
		if !ok {
			continue
		}
		switch {
		case k == "identifier":
			identifier = v
		case k == "authTag" || strings.HasPrefix(k, "authTag#"):
			if t, ok := decodeTag(v); ok {
				tags = append(tags, t)
			}
		}
	}
	if identifier != "" && len(tags) > 0 {
		for _, id := range ids {
			if h := pairs[id].HostID; h != "" && slices.Contains(tags, AuthTag(h, identifier)) {
				return id
			}
		}
	}
	if mac, _, ok := strings.Cut(svc.Instance, "@"); ok {
		for _, id := range ids {
			if m := pairs[id].WiFiMAC; m != "" && strings.EqualFold(m, mac) {
				return id
			}
		}
	}
	return ""
}

// AuthTag is the tag a phone paired with the computer whose id is hostID
// gives in its TXT record for identifier.
func AuthTag(hostID, identifier string) [8]byte {
	key, _ := hkdf.Key(sha512.New, []byte(hostID), nil, "", 32) // 32 bytes is always a valid length
	mac := hmac.New(sha256.New, key)
	mac.Write([]byte(identifier))
	var out [8]byte
	copy(out[:], mac.Sum(nil))
	return out
}

func decodeTag(v string) ([8]byte, bool) {
	var out [8]byte
	b, err := base64.StdEncoding.DecodeString(strings.TrimSpace(v))
	if err != nil || len(b) != len(out) {
		return out, false
	}
	copy(out[:], b)
	return out, true
}

// probeLockdown reports whether lockdown on the phone takes a connection.
func probeLockdown(ctx context.Context, addr netip.Addr) bool {
	d := net.Dialer{Timeout: probeTimeout}
	c, err := d.DialContext(ctx, "tcp", netip.AddrPortFrom(addr, LockdownPort).String())
	if err != nil {
		return false
	}
	c.Close()
	return true
}

// readPair reads a phone's pair record from the upstream usbmuxd, which
// keeps them also for phones that are not attached, or from PairDir while
// it is not running (none on macOS).
func (m *Mux) readPair(udid string) (PairInfo, error) {
	r, err := m.pairRecord(udid)
	if err != nil {
		return PairInfo{}, err
	}
	return PairInfo{HostID: r.HostID, WiFiMAC: r.WiFiMACAddress}, nil
}

// pairRecord reads a phone's whole pair record, as readPair does.
func (m *Mux) pairRecord(udid string) (goios.PairRecord, error) {
	r, err := m.upstreamPair(udid)
	if err != nil {
		data, ferr := m.pairFile(udid)
		if ferr != nil {
			return goios.PairRecord{}, err
		}
		r = goios.PairRecordfromBytes(data)
	}
	return r, nil
}

func (m *Mux) upstreamPair(udid string) (goios.PairRecord, error) {
	dc, err := goios.NewDeviceConnection(m.upstream)
	if err != nil {
		return goios.PairRecord{}, err
	}
	defer dc.Close()
	return goios.NewUsbMuxConnection(dc).ReadPair(udid)
}

// PairedUDIDs returns the UDIDs of the pair records in dir, where
// libimobiledevice's usbmuxd keeps them (/var/lib/lockdown), or none when
// dir is "" or cannot be read.
func PairedUDIDs(dir string) []string {
	if dir == "" {
		return nil
	}
	entries, err := os.ReadDir(dir)
	if err != nil {
		return nil
	}
	var out []string
	for _, e := range entries {
		name, ok := strings.CutSuffix(e.Name(), ".plist")
		if !ok || e.IsDir() || name == "SystemConfiguration" {
			continue
		}
		out = append(out, name)
	}
	sort.Strings(out)
	return out
}

// LockdownDir is where the system's usbmuxd keeps pair records:
// libimobiledevice's on Linux, Apple's (Apple Devices, iTunes) on Windows.
// "" on macOS: Apple's usbmuxd keeps them in /var/db/lockdown, which only
// its own account can read, and Pinky reads them through it alone
// (ReadPairRecord).
var LockdownDir = lockdownDir()

func lockdownDir() string {
	switch runtime.GOOS {
	case "windows":
		base := os.Getenv("ProgramData")
		if base == "" {
			base = `C:\ProgramData`
		}
		return filepath.Join(base, "Apple", "Lockdown")
	case "darwin":
		return ""
	}
	return filepath.FromSlash("/var/lib/lockdown")
}
