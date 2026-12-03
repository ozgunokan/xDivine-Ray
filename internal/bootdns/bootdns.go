// Package bootdns resolves the one name that cannot wait for the tunnel.
//
// A router running this daemon usually points its own resolver at the core:
// dnsmasq is given `server=127.0.0.1#15353` and `noresolv`, so every lookup on
// the box goes through the tunnel. That is the right arrangement while the
// tunnel is up, and a deadlock the moment it is not — because the name that
// has to be resolved before the tunnel can start is the tunnel's own server.
// The core is not listening yet, dnsmasq has been told to ask nobody else, and
// the lookup sits there until it times out.
//
// It is not a hypothetical. A device came up from a restored backup with that
// dnsmasq setting already in place and nothing on port 15353. Every connect
// attempt failed at the same place; the resolver could not answer; the
// resolver could not answer because the tunnel was down; the tunnel was down
// because the name would not resolve. The failure it produced named a
// certificate, because by then nothing could reach the server to find out
// otherwise. Two hours went into the certificate.
//
// So the bootstrap lookup is done here instead, and it is deliberately narrow.
// It is for the server's address and for reading that server's certificate —
// not for the device's general DNS, which stays exactly where the operator put
// it. Nothing here changes a setting; it asks a different question of a
// different resolver and keeps the answer to itself.
//
// The order matters and is the conservative one. The system resolver is asked
// first, because when it works it is the right answer and it is the operator's
// own policy. Only when it has nothing to say are the upstream link's own
// resolvers tried — the ones the modem or the DHCP lease handed this device,
// read at run time and never written into this source. Each gets its own
// budget, so the first one timing out does not spend what the second needed.
package bootdns

import (
	"context"
	"errors"
	"fmt"
	"net"
	"sort"
	"time"
)

// PerTry bounds one question to one resolver.
//
// Short on purpose. These live on the connect path, where several may be tried
// in a row, and a resolver that has not answered in two seconds over a link
// that is up is not going to.
const PerTry = 2 * time.Second

// Resolver answers from the system resolver first and from the upstream link's
// own resolvers after.
type Resolver struct {
	// Servers are the upstream link's resolvers, in order. Anything that is
	// not an address is dropped rather than refused: this list comes from
	// whatever the modem said, and one malformed entry must not stop the rest
	// from being tried.
	Servers []string

	// Budget bounds one question to one resolver. Zero means PerTry.
	Budget time.Duration

	// SkipSystem leaves the system resolver out. The one caller that wants
	// this is a test; in production the operator's own resolver is asked
	// first, always.
	SkipSystem bool
}

var errNoAnswer = errors.New("no resolver had an answer")

// ResolveError says the name could not be turned into an address.
//
// It is a type rather than a string because of what the caller does with it.
// "The name would not resolve" and "the server did not answer" send somebody
// to two different places, and a failure that cannot tell them apart ends up
// guessing — which is how a DNS timeout came to be reported as a certificate
// that had changed.
type ResolveError struct {
	Host string
	Err  error
}

func (e *ResolveError) Error() string {
	return fmt.Sprintf("could not resolve %s: %v", e.Host, e.Err)
}

func (e *ResolveError) Unwrap() error { return e.Err }

// LookupIP returns the addresses for a host, IPv4 first.
//
// The ordering is not a preference about the internet, it is a preference
// about this hardware: a name that has both and a device whose IPv6 path is
// half-built is the ordinary way for every connection to stall before falling
// back. A name with only IPv6 is still returned and still used — the ordering
// costs nothing there.
func (r Resolver) LookupIP(ctx context.Context, host string) ([]net.IP, error) {
	if host == "" {
		return nil, errors.New("no host to resolve")
	}
	// Already an address. Asking anybody about it would be a round trip to be
	// told what was already known, and on a broken resolver a round trip that
	// never comes back.
	if ip := net.ParseIP(host); ip != nil {
		return []net.IP{ip}, nil
	}

	var firstErr error
	for _, res := range r.chain() {
		ips, err := r.ask(ctx, res, host)
		if err == nil && len(ips) > 0 {
			return order(ips), nil
		}
		if firstErr == nil && err != nil {
			firstErr = err
		}
		// A cancelled parent is not a resolver's fault and trying the next one
		// would only produce the same answer more slowly.
		if ctx.Err() != nil {
			break
		}
	}
	if firstErr == nil {
		firstErr = errNoAnswer
	}
	return nil, firstErr
}

// chain is the resolvers to ask, in order.
func (r Resolver) chain() []*net.Resolver {
	var out []*net.Resolver
	if !r.SkipSystem {
		out = append(out, net.DefaultResolver)
	}
	for _, s := range r.Servers {
		if res := resolverAt(s); res != nil {
			out = append(out, res)
		}
	}
	return out
}

func (r Resolver) ask(ctx context.Context, res *net.Resolver, host string) ([]net.IP, error) {
	budget := r.Budget
	if budget <= 0 {
		budget = PerTry
	}
	// Its own deadline, derived from the caller's. This is the part that makes
	// a fallback a fallback: with one shared deadline the first resolver to
	// hang spends everything and the rest are never really tried.
	ctx, cancel := context.WithTimeout(ctx, budget)
	defer cancel()

	addrs, err := res.LookupIPAddr(ctx, host)
	if err != nil {
		return nil, err
	}
	ips := make([]net.IP, 0, len(addrs))
	for _, a := range addrs {
		if a.IP != nil {
			ips = append(ips, a.IP)
		}
	}
	if len(ips) == 0 {
		return nil, errNoAnswer
	}
	return ips, nil
}

// resolverAt builds a resolver that talks to one server and nothing else, or
// nil when the entry is not an address this can use.
func resolverAt(server string) *net.Resolver {
	addr := dnsAddr(server)
	if addr == "" {
		return nil
	}
	return &net.Resolver{
		// Go's own resolver rather than libc's, because libc reads
		// /etc/resolv.conf — which on this device is the thing being routed
		// around.
		PreferGo: true,
		Dial: func(ctx context.Context, network, _ string) (net.Conn, error) {
			var d net.Dialer
			// The network is whatever the resolver asked for, so a query that
			// has to fall back from UDP to TCP still can.
			return d.DialContext(ctx, network, addr)
		},
	}
}

// dnsAddr normalises a resolver entry into host:port, or "" when it is not an
// address. An entry may already carry a port; most do not.
func dnsAddr(server string) string {
	if server == "" {
		return ""
	}
	if ip := net.ParseIP(server); ip != nil {
		// JoinHostPort, not concatenation: an IPv6 address needs its brackets
		// and writing them by hand is how that gets wrong.
		return net.JoinHostPort(ip.String(), "53")
	}
	host, port, err := net.SplitHostPort(server)
	if err != nil {
		return ""
	}
	if net.ParseIP(host) == nil || port == "" {
		return ""
	}
	return net.JoinHostPort(host, port)
}

// order puts IPv4 first and is otherwise stable.
func order(ips []net.IP) []net.IP {
	out := append([]net.IP(nil), ips...)
	sort.SliceStable(out, func(i, j int) bool {
		return (out[i].To4() != nil) && (out[j].To4() == nil)
	})
	return out
}

// First returns the address to use, or "" when there is none.
func First(ips []net.IP) string {
	if len(ips) == 0 {
		return ""
	}
	return ips[0].String()
}

// DialContext dials a host:port, resolving the name here rather than through
// whatever the system resolver currently points at.
//
// Addresses are tried in the order LookupIP returns them — IPv4 first — and
// each gets its own slice of the budget, so a device with a dead IPv6 route
// does not spend the whole attempt on an address that was never going to
// answer. That case is not rare: it is what a name with only an AAAA record
// looks like from a mobile line with no IPv6.
func (r Resolver) DialContext(ctx context.Context, network, addr string) (net.Conn, error) {
	host, port, err := net.SplitHostPort(addr)
	if err != nil {
		return nil, err
	}
	ips, err := r.LookupIP(ctx, host)
	if err != nil {
		return nil, &ResolveError{Host: host, Err: err}
	}

	var firstErr error
	for i, ip := range ips {
		if ctx.Err() != nil {
			break
		}
		d := net.Dialer{Timeout: shareOf(ctx, len(ips)-i)}
		conn, err := d.DialContext(ctx, network, net.JoinHostPort(ip.String(), port))
		if err == nil {
			return conn, nil
		}
		if firstErr == nil {
			firstErr = err
		}
	}
	if firstErr == nil {
		firstErr = fmt.Errorf("no address for %s", host)
	}
	return nil, firstErr
}

// shareOf divides what is left of the budget between the addresses still to
// try, so the last one is still given a chance to answer.
func shareOf(ctx context.Context, remaining int) time.Duration {
	if remaining < 1 {
		remaining = 1
	}
	deadline, ok := ctx.Deadline()
	if !ok {
		return PerTry
	}
	left := time.Until(deadline)
	if left <= 0 {
		return time.Millisecond
	}
	return left / time.Duration(remaining)
}
