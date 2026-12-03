package bootdns

import (
	"context"
	"encoding/binary"
	"errors"
	"net"
	"strings"
	"sync"
	"testing"
	"time"
)

// The lookup that cannot wait for the tunnel.
//
// A router running this daemon points its own resolver at the core —
// `server=127.0.0.1#15353` with `noresolv` — which is correct while the tunnel
// is up and a deadlock before it. The name that must resolve for the tunnel to
// start is the tunnel's own server, and the only resolver allowed to answer is
// one the tunnel has not started yet. A device came up from a restored backup
// in exactly that state: every connect failed, the lookup timed out, and
// because nothing could reach the server to check, the failure was reported as
// a certificate that had changed. Two hours went into the certificate.
//
// These tests run against a real DNS server rather than a stub of this
// package's own making, because the thing being tested is whether Go's
// resolver is actually being pointed somewhere else — and a fake that answers
// our own function calls would pass whether it was or not.

// --- a DNS server, as small as one can be --------------------------------

type dnsServer struct {
	conn *net.UDPConn
	addr string

	mu       sync.Mutex
	v4, v6   net.IP
	silent   bool // answer nothing at all, which is what a dead resolver does
	servfail bool
	asked    int
}

func newDNS(t *testing.T) *dnsServer {
	t.Helper()
	conn, err := net.ListenUDP("udp", &net.UDPAddr{IP: net.IPv4(127, 0, 0, 1)})
	if err != nil {
		t.Fatal(err)
	}
	s := &dnsServer{conn: conn, addr: conn.LocalAddr().String()}
	t.Cleanup(func() { conn.Close() })
	go s.serve()
	return s
}

func (s *dnsServer) count() int {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.asked
}

func (s *dnsServer) serve() {
	buf := make([]byte, 512)
	for {
		n, from, err := s.conn.ReadFromUDP(buf)
		if err != nil {
			return
		}
		s.mu.Lock()
		s.asked++
		silent, servfail, v4, v6 := s.silent, s.servfail, s.v4, s.v6
		s.mu.Unlock()
		if silent {
			continue
		}
		resp := answer(buf[:n], v4, v6, servfail)
		if resp != nil {
			s.conn.WriteToUDP(resp, from)
		}
	}
}

// answer builds a reply to one question. Only what these tests ask for: one
// question, an A or AAAA answer, pointer compression for the name.
func answer(q []byte, v4, v6 net.IP, servfail bool) []byte {
	if len(q) < 12 {
		return nil
	}
	// Walk the question's labels to find where it ends.
	i := 12
	for i < len(q) && q[i] != 0 {
		i += int(q[i]) + 1
	}
	if i+5 > len(q) {
		return nil
	}
	qend := i + 5 // the zero byte, then qtype and qclass
	qtype := binary.BigEndian.Uint16(q[i+1 : i+3])

	out := make([]byte, 0, 128)
	out = append(out, q[0], q[1]) // the id, copied back
	flags := uint16(0x8180)       // response, recursion available
	if servfail {
		flags |= 2
	}
	out = binary.BigEndian.AppendUint16(out, flags)
	out = binary.BigEndian.AppendUint16(out, 1) // one question, echoed

	var rdata []byte
	switch {
	case servfail:
	case qtype == 1 && v4 != nil:
		rdata = v4.To4()
	case qtype == 28 && v6 != nil:
		rdata = v6.To16()
	}
	ancount := uint16(0)
	if rdata != nil {
		ancount = 1
	}
	out = binary.BigEndian.AppendUint16(out, ancount)
	out = binary.BigEndian.AppendUint16(out, 0) // no authority
	out = binary.BigEndian.AppendUint16(out, 0) // no additional
	out = append(out, q[12:qend]...)            // the question, verbatim

	if rdata != nil {
		out = append(out, 0xC0, 0x0C) // a pointer back to the question's name
		out = binary.BigEndian.AppendUint16(out, qtype)
		out = binary.BigEndian.AppendUint16(out, 1)  // class IN
		out = binary.BigEndian.AppendUint32(out, 60) // ttl
		out = binary.BigEndian.AppendUint16(out, uint16(len(rdata)))
		out = append(out, rdata...)
	}
	return out
}

func (s *dnsServer) answers(v4, v6 string) *dnsServer {
	s.mu.Lock()
	defer s.mu.Unlock()
	if v4 != "" {
		s.v4 = net.ParseIP(v4)
	}
	if v6 != "" {
		s.v6 = net.ParseIP(v6)
	}
	return s
}

func (s *dnsServer) goesQuiet() *dnsServer {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.silent = true
	return s
}

// --- what it has to do ---------------------------------------------------

func TestItAsksTheServerItWasGiven(t *testing.T) {
	srv := newDNS(t).answers("203.0.113.10", "")
	r := Resolver{Servers: []string{srv.addr}, SkipSystem: true}

	ips, err := r.LookupIP(context.Background(), "server.example.")
	if err != nil {
		t.Fatal(err)
	}
	if len(ips) != 1 || ips[0].String() != "203.0.113.10" {
		t.Fatalf("got %v", ips)
	}
	if srv.count() == 0 {
		t.Fatal("the resolver that was configured was never asked")
	}
}

// The case the whole package exists for: the first resolver is the local one
// pointed into a tunnel that is not running, so it never answers. The second
// has to be tried, and tried properly rather than with whatever is left of a
// budget the first one already spent.
func TestADeadResolverDoesNotSpendTheNextOnesBudget(t *testing.T) {
	dead := newDNS(t).goesQuiet()
	live := newDNS(t).answers("203.0.113.10", "")

	r := Resolver{
		Servers:    []string{dead.addr, live.addr},
		SkipSystem: true,
		Budget:     300 * time.Millisecond,
	}

	start := time.Now()
	ips, err := r.LookupIP(context.Background(), "server.example.")
	took := time.Since(start)
	if err != nil {
		t.Fatalf("the live resolver was never reached: %v", err)
	}
	if len(ips) == 0 || ips[0].String() != "203.0.113.10" {
		t.Fatalf("got %v", ips)
	}
	if live.count() == 0 {
		t.Fatal("the second resolver was never asked")
	}
	// It had to wait out the first one, but not twice over: a shared deadline
	// would have ended the whole lookup when the first budget ran out.
	if took > 3*time.Second {
		t.Fatalf("the fallback took %v, which is longer than two budgets", took)
	}
}

func TestEveryResolverFailingIsReportedAsSuch(t *testing.T) {
	dead := newDNS(t).goesQuiet()
	r := Resolver{Servers: []string{dead.addr}, SkipSystem: true,
		Budget: 150 * time.Millisecond}

	if _, err := r.LookupIP(context.Background(), "server.example."); err == nil {
		t.Fatal("a lookup nobody answered reported success")
	}
}

// IPv4 first. Not a view about the internet — a view about this hardware,
// where a half-built IPv6 path is the ordinary way for every connection to
// stall before falling back. The live case that produced this: a server name
// that resolved to an AAAA record only, on a mobile line with no IPv6, where
// every attempt sat until it timed out.
func TestIPv4ComesFirstWhenThereIsBoth(t *testing.T) {
	srv := newDNS(t).answers("203.0.113.10", "2001:db8::1")
	r := Resolver{Servers: []string{srv.addr}, SkipSystem: true}

	ips, err := r.LookupIP(context.Background(), "server.example.")
	if err != nil {
		t.Fatal(err)
	}
	if len(ips) != 2 {
		t.Fatalf("expected both addresses, got %v", ips)
	}
	if ips[0].To4() == nil {
		t.Fatalf("IPv6 came first: %v", ips)
	}
	if First(ips) != "203.0.113.10" {
		t.Fatalf("First picked %q", First(ips))
	}
}

// But a name with only IPv6 still works. Preferring IPv4 must not become
// requiring it.
func TestAnIPv6OnlyNameIsStillUsed(t *testing.T) {
	srv := newDNS(t).answers("", "2001:db8::1")
	r := Resolver{Servers: []string{srv.addr}, SkipSystem: true}

	ips, err := r.LookupIP(context.Background(), "server.example.")
	if err != nil {
		t.Fatal(err)
	}
	if First(ips) != "2001:db8::1" {
		t.Fatalf("got %v", ips)
	}
}

// An address needs no resolver, and asking one about it is a round trip that
// a broken resolver never returns from.
func TestAnAddressIsNotLookedUp(t *testing.T) {
	srv := newDNS(t).goesQuiet()
	r := Resolver{Servers: []string{srv.addr}, SkipSystem: true,
		Budget: 100 * time.Millisecond}

	for _, in := range []string{"203.0.113.10", "2001:db8::1"} {
		ips, err := r.LookupIP(context.Background(), in)
		if err != nil {
			t.Fatalf("%s: %v", in, err)
		}
		if len(ips) != 1 || ips[0].String() != in {
			t.Fatalf("%s came back as %v", in, ips)
		}
	}
	if srv.count() != 0 {
		t.Fatal("a resolver was asked to look up an address")
	}
}

// --- the entries themselves ----------------------------------------------

func TestResolverEntriesAreValidated(t *testing.T) {
	for in, want := range map[string]string{
		"1.1.1.1":          "1.1.1.1:53",
		"2001:db8::1":      "[2001:db8::1]:53",
		"1.1.1.1:5353":     "1.1.1.1:5353",
		"[2001:db8::1]:53": "[2001:db8::1]:53",
		"":                 "",
		"not-an-address":   "",
		"example.com:53":   "",
		"1.1.1.1:":         "",
	} {
		if got := dnsAddr(in); got != want {
			t.Errorf("dnsAddr(%q) = %q, want %q", in, got, want)
		}
	}
}

// One bad entry in a list from a modem must not stop the rest being tried.
func TestABadEntryIsSkippedRatherThanFatal(t *testing.T) {
	live := newDNS(t).answers("203.0.113.10", "")
	r := Resolver{Servers: []string{"", "nonsense", live.addr}, SkipSystem: true}

	ips, err := r.LookupIP(context.Background(), "server.example.")
	if err != nil {
		t.Fatalf("a usable resolver after two unusable entries was never reached: %v", err)
	}
	if First(ips) != "203.0.113.10" {
		t.Fatalf("got %v", ips)
	}
}

// --- dialling -------------------------------------------------------------

func TestDialUsesThisResolverAndSaysSoWhenItCannot(t *testing.T) {
	// A listener to dial, and a DNS server that points at it by name.
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer ln.Close()
	go func() {
		for {
			c, err := ln.Accept()
			if err != nil {
				return
			}
			c.Close()
		}
	}()
	_, port, _ := net.SplitHostPort(ln.Addr().String())

	srv := newDNS(t).answers("127.0.0.1", "")
	r := Resolver{Servers: []string{srv.addr}, SkipSystem: true}

	conn, err := r.DialContext(context.Background(), "tcp",
		net.JoinHostPort("server.example.", port))
	if err != nil {
		t.Fatalf("dial through the bootstrap resolver failed: %v", err)
	}
	conn.Close()
}

// A name that will not resolve has to be distinguishable from a server that
// will not answer, because they send somebody to two different places. This
// is the distinction whose absence turned a DNS timeout into a report about a
// certificate.
func TestAFailedLookupIsATypedError(t *testing.T) {
	dead := newDNS(t).goesQuiet()
	r := Resolver{Servers: []string{dead.addr}, SkipSystem: true,
		Budget: 100 * time.Millisecond}

	_, err := r.DialContext(context.Background(), "tcp", "server.example.:443")
	if err == nil {
		t.Fatal("dialling an unresolvable name reported success")
	}
	var re *ResolveError
	if !errors.As(err, &re) {
		t.Fatalf("the failure is not marked as a resolution failure: %v", err)
	}
	if re.Host != "server.example." {
		t.Errorf("the error names host %q", re.Host)
	}
	if !strings.Contains(err.Error(), "could not resolve") {
		t.Errorf("the message does not say what failed: %v", err)
	}
}

// Dialling an address that resolves but refuses must not be reported as a
// resolution failure — that would send somebody to DNS for a server problem.
func TestARefusedConnectionIsNotCalledADNSFailure(t *testing.T) {
	srv := newDNS(t).answers("127.0.0.1", "")
	r := Resolver{Servers: []string{srv.addr}, SkipSystem: true}

	// Port 1 on loopback: resolves fine, nothing listening.
	_, err := r.DialContext(context.Background(), "tcp", "server.example.:1")
	if err == nil {
		t.Fatal("dialling a closed port reported success")
	}
	var re *ResolveError
	if errors.As(err, &re) {
		t.Fatalf("a refused connection was reported as a DNS failure: %v", err)
	}
}

// The system resolver is asked first, because when it works it is the right
// answer and it is the operator's own policy. The fallback is for when it
// cannot answer, not a replacement for it.
func TestTheSystemResolverIsAskedFirst(t *testing.T) {
	srv := newDNS(t).answers("203.0.113.10", "")
	r := Resolver{Servers: []string{srv.addr}}

	// localhost is answered by the system resolver on every machine this runs
	// on, so if the configured server is asked at all, the order is wrong.
	if _, err := r.LookupIP(context.Background(), "localhost"); err != nil {
		t.Skipf("this machine cannot resolve localhost: %v", err)
	}
	if srv.count() != 0 {
		t.Fatal("the fallback resolver was asked about a name the system " +
			"resolver had already answered")
	}
}

// --- the chain itself ----------------------------------------------------
//
// The three checks below look at the structure rather than at a lookup, and
// that is deliberate: each of them covers a rule the standard library happens
// to enforce too, so a lookup-shaped test passes whether this package applies
// the rule or not. The rule still has to be this package's, because the one
// case where the library does not cover it is the case that matters.

func TestTheSystemResolverIsFirstInTheChain(t *testing.T) {
	r := Resolver{Servers: []string{"1.1.1.1", "8.8.8.8"}}
	chain := r.chain()
	if len(chain) != 3 {
		t.Fatalf("the chain has %d resolvers, want the system one plus two", len(chain))
	}
	if chain[0] != net.DefaultResolver {
		t.Fatal("the system resolver is not asked first, so the operator's own " +
			"DNS policy is being bypassed rather than fallen back from")
	}

	if n := len(Resolver{Servers: []string{"1.1.1.1"}, SkipSystem: true}.chain()); n != 1 {
		t.Fatalf("SkipSystem left %d resolvers in the chain", n)
	}
}

func TestUnusableEntriesNeverReachTheChain(t *testing.T) {
	// A nil *net.Resolver is not inert in Go — it behaves as the default
	// resolver — so an entry that fails to parse must be left out of the
	// chain entirely rather than appended as nil. A lookup test cannot see
	// the difference; this can.
	r := Resolver{Servers: []string{"", "nonsense", "example.com:53", "1.1.1.1"},
		SkipSystem: true}

	chain := r.chain()
	if len(chain) != 1 {
		t.Fatalf("the chain has %d resolvers, want only the one usable entry", len(chain))
	}
	for i, res := range chain {
		if res == nil {
			t.Fatalf("entry %d is a nil resolver, which Go reads as the system one", i)
		}
	}
}

func TestOrderPutsIPv4FirstWhateverCameIn(t *testing.T) {
	in := []net.IP{
		net.ParseIP("2001:db8::1"),
		net.ParseIP("203.0.113.10"),
		net.ParseIP("2001:db8::2"),
		net.ParseIP("203.0.113.11"),
	}
	got := order(in)

	if got[0].String() != "203.0.113.10" || got[1].String() != "203.0.113.11" {
		t.Fatalf("IPv4 did not come first: %v", got)
	}
	// Stable within each family, so a server list with a deliberate order
	// keeps it.
	if got[2].String() != "2001:db8::1" || got[3].String() != "2001:db8::2" {
		t.Fatalf("the order within a family was not kept: %v", got)
	}
	// And the caller's slice is not reordered underneath it.
	if in[0].String() != "2001:db8::1" {
		t.Fatal("order() sorted the slice it was given instead of a copy")
	}
}

// A literal address has to work with no resolvers configured at all, which is
// the state of a device whose link has handed it none. Here the standard
// library cannot stand in: with an empty chain there is nobody to ask.
func TestAnAddressResolvesWithNoResolversAtAll(t *testing.T) {
	r := Resolver{SkipSystem: true}

	ips, err := r.LookupIP(context.Background(), "203.0.113.10")
	if err != nil {
		t.Fatalf("a literal address failed with no resolvers configured: %v", err)
	}
	if len(ips) != 1 || ips[0].String() != "203.0.113.10" {
		t.Fatalf("got %v", ips)
	}
}
