// Package model contains the data types shared across the daemon.
//
// The model deliberately stays transport-agnostic: a Profile describes an
// outbound server in terms that map cleanly onto Xray's outbound + streamSettings
// structures, without embedding any Xray JSON shapes here.
package model

import (
	"errors"
	"fmt"
	"net"
	"net/url"
	"strconv"
	"strings"
)

// Proto is the outbound protocol of a profile.
type Proto string

const (
	ProtoVLESS       Proto = "vless"
	ProtoVMess       Proto = "vmess"
	ProtoTrojan      Proto = "trojan"
	ProtoShadowsocks Proto = "shadowsocks"
)

// Mode is how traffic is captured from the LAN.
//
// The choice comes down to one kernel limitation: NAT REDIRECT cannot carry
// UDP, because an application recovers the pre-NAT destination with
// SO_ORIGINAL_DST and that only exists for TCP. TPROXY has no such problem —
// it delivers the packet locally without rewriting it — but it needs the
// tproxy kernel module and a policy route. Hence the split.
type Mode string

const (
	// ModeRedirect captures TCP with NAT REDIRECT and leaves UDP alone.
	// The most compatible option: no extra kernel modules, no policy routing.
	// The cost is that QUIC and every other UDP protocol bypasses the proxy.
	ModeRedirect Mode = "redirect"

	// ModeMixed captures TCP with NAT REDIRECT and carries UDP through the TUN
	// device. It is the default because it needs no tproxy kernel module at
	// all: TCP stays on the simplest, most battle-tested kernel path, and UDP
	// still reaches the proxy, so QUIC neither leaks nor stalls. The price is
	// that UDP crosses a userspace IP stack and hev-socks5-tunnel has to be
	// installed.
	ModeMixed Mode = "mixed"

	// ModeTProxy captures both TCP and UDP with TPROXY. It keeps TCP out of
	// conntrack's NAT table, which is worth something on a busy router, at the
	// price of depending on TPROXY for everything rather than just for UDP.
	ModeTProxy Mode = "tproxy"

	// ModeTUN routes traffic into a TUN device served by hev-socks5-tunnel,
	// which forwards to the core's SOCKS inbound. Heaviest of the four, but it
	// handles every protocol uniformly and needs no firewall capture at all.
	ModeTUN Mode = "tun"
)

// Modes lists every capture mode, in the order the UI should present them.
func Modes() []Mode {
	return []Mode{ModeRedirect, ModeMixed, ModeTProxy, ModeTUN}
}

// Valid reports whether m is a known mode.
func (m Mode) Valid() bool {
	for _, k := range Modes() {
		if m == k {
			return true
		}
	}
	return false
}

// NeedsTProxy reports whether the mode depends on kernel TPROXY support.
func (m Mode) NeedsTProxy() bool {
	return m == ModeTProxy
}

// NeedsTunProcess reports whether hev-socks5-tunnel has to run. Mixed mode
// needs it for UDP only; TUN mode needs it for everything.
func (m Mode) NeedsTunProcess() bool {
	return m == ModeMixed || m == ModeTUN
}

// CarriesUDP reports whether this mode gets UDP to the proxy at all.
//
// Only redirect does not: NAT REDIRECT recovers the original destination with
// SO_ORIGINAL_DST, which exists for TCP and not for UDP, so redirect mode
// leaves UDP to go straight out. Everything a browser does over QUIC therefore
// bypasses the tunnel in that mode — which is a leak, and on a network where
// the direct path is shaped or filtered it is also why a video stalls instead
// of playing: the client keeps waiting on a QUIC connection nothing is going
// to answer properly, rather than falling back to the TCP it would have been
// proxied over.
func (m Mode) CarriesUDP() bool { return m != ModeRedirect }

// NeedsFirewallCapture reports whether the mode installs capture rules. TUN
// mode does not: policy routing carries the traffic instead.
func (m Mode) NeedsFirewallCapture() bool {
	return m != ModeTUN
}

// CapturesTCPViaRedirect reports whether TCP arrives through NAT REDIRECT,
// which decides both the firewall rule and whether the inbound serving it may
// carry the tproxy socket option.
func (m Mode) CapturesTCPViaRedirect() bool {
	return m == ModeRedirect || m == ModeMixed
}

// CapturesTCPViaTProxy reports whether TCP arrives through TPROXY.
func (m Mode) CapturesTCPViaTProxy() bool {
	return m == ModeTProxy
}

// CapturesUDP reports whether UDP is proxied at all. Only redirect mode leaves
// it going straight out.
func (m Mode) CapturesUDP() bool {
	return m == ModeMixed || m == ModeTProxy || m == ModeTUN
}

// CapturesUDPViaTProxy reports whether UDP reaches the core through a
// transparent inbound rather than through the tunnel.
func (m Mode) CapturesUDPViaTProxy() bool {
	return m == ModeTProxy
}

// MarksUDPForTun reports whether UDP has to be marked so policy routing sends
// it into the TUN device. Only mixed mode does this; full TUN mode routes
// everything there without needing a mark.
func (m Mode) MarksUDPForTun() bool {
	return m == ModeMixed
}

// Describe returns a one-line summary for logs and the UI.
func (m Mode) Describe() string {
	switch m {
	case ModeRedirect:
		return "TCP via NAT redirect, UDP not proxied"
	case ModeMixed:
		return "TCP via NAT redirect, UDP through the TUN device"
	case ModeTProxy:
		return "TCP and UDP via TPROXY"
	case ModeTUN:
		return "everything through a TUN device"
	default:
		return string(m)
	}
}

// DNSMode selects how client DNS queries are steered through the core.
type DNSMode string

const (
	// DNSDnsmasq points the system resolver at the core's DNS inbound. This is
	// the OpenWrt-native choice: local hostnames and DHCP leases keep working
	// because dnsmasq stays in the path.
	DNSDnsmasq DNSMode = "dnsmasq"
	// DNSRedirect hijacks port 53 in the firewall instead. Use it when dnsmasq
	// is not the resolver on the device.
	DNSRedirect DNSMode = "redirect"
	// DNSOff leaves DNS alone.
	DNSOff DNSMode = "off"
)

// Profile is a single outbound server.
type Profile struct {
	ID    string `json:"id"`
	Name  string `json:"name"`
	Proto Proto  `json:"proto"`

	Address string `json:"address"`
	Port    int    `json:"port"`

	// Credentials. UUID is used by VLESS/VMess, Password by Trojan and
	// Shadowsocks, Method only by Shadowsocks.
	UUID     string `json:"uuid,omitempty"`
	Password string `json:"password,omitempty"`
	Method   string `json:"method,omitempty"`
	AlterID  int    `json:"alter_id,omitempty"`

	// VLESS specifics.
	Encryption string `json:"encryption,omitempty"`
	Flow       string `json:"flow,omitempty"`

	// Transport.
	Network     string `json:"network"`  // tcp, ws, grpc, h2, xhttp, kcp, quic
	Security    string `json:"security"` // none, tls, reality
	SNI         string `json:"sni,omitempty"`
	ALPN        string `json:"alpn,omitempty"`
	Fingerprint string `json:"fingerprint,omitempty"`

	// REALITY.
	PublicKey string `json:"public_key,omitempty"`
	ShortID   string `json:"short_id,omitempty"`
	SpiderX   string `json:"spider_x,omitempty"`

	// AllowInsecure skips certificate verification. Newer cores have removed
	// it; PinnedCert is the replacement and takes precedence when both are set.
	AllowInsecure bool `json:"allow_insecure,omitempty"`
	// PinAuto accepts a changed certificate without asking.
	//
	// It is off by default and Validate refuses it on any profile that could
	// verify a certificate the ordinary way, because on such a profile it would
	// throw away protection that was actually available. Where it is allowed —
	// a bare address with no name behind it — there is nothing to verify
	// against in the first place, and the operator is choosing to keep the
	// tunnel up instead of being told the certificate moved.
	//
	// What it really means is worth writing down plainly, because the name does
	// not say it: a profile with this on does not authenticate its server. The
	// pin still changes, and it is still recorded, but anything that can answer
	// on that address and port will be accepted.
	PinAuto bool `json:"pin_auto,omitempty"`
	// PinUnverifiable records that the certificate this profile pins did not
	// validate for the name the connection sends — either nobody vouches for
	// it, or it was issued for something else.
	//
	// It is written when a certificate is fetched and never guessed, because it
	// cannot be worked out from the profile alone. A borrowed SNI — a real
	// hostname belonging to somebody else entirely, which is how a great many
	// of these servers are reached — looks exactly like a name that could be
	// verified, right up until the certificate arrives and is for something
	// else. A self-signed server looks the same from here for a different
	// reason. Both mean the same thing in the end: ordinary verification cannot
	// succeed, and the pin is the only thing standing.
	//
	// Stored as the negative so that its zero value is the careful answer: a
	// profile pinned by an older version, or never fetched at all, reads as
	// false and is treated as verifiable. That denies an option; the other way
	// round would offer one.
	PinUnverifiable bool `json:"pin_unverifiable,omitempty"`
	// PinnedCert is the SHA-256 of the server's leaf certificate, as hex —
	// optionally in the colon-separated form openssl prints. It authenticates
	// that one certificate instead of trusting a CA, which is what makes a
	// self-signed server (or one behind a borrowed SNI) usable without
	// accepting any certificate at all. Populate it with `xwrt fetch-cert`.
	PinnedCert string `json:"pinned_cert,omitempty"`

	// Per-transport knobs.
	Path        string `json:"path,omitempty"`
	Host        string `json:"host,omitempty"`
	ServiceName string `json:"service_name,omitempty"`
	HeaderType  string `json:"header_type,omitempty"`
	Seed        string `json:"seed,omitempty"`
	QUICSec     string `json:"quic_security,omitempty"`
	QUICKey     string `json:"quic_key,omitempty"`

	Mux bool `json:"mux,omitempty"`

	// Subscription is the ID of the subscription this profile came from,
	// empty for manually added profiles.
	Subscription string `json:"subscription,omitempty"`

	Remark string `json:"remark,omitempty"`
}

// Label returns a human readable name, falling back to address:port.
func (p *Profile) Label() string {
	if p.Name != "" {
		return p.Name
	}
	return net.JoinHostPort(p.Address, strconv.Itoa(p.Port))
}

// Endpoint is the server host:port pair.
func (p *Profile) Endpoint() string {
	return net.JoinHostPort(p.Address, strconv.Itoa(p.Port))
}

// Validate reports whether the profile is complete enough to build a config.
func (p *Profile) Validate() error {
	if p.Address == "" {
		return errors.New("address is empty")
	}
	if p.Port <= 0 || p.Port > 65535 {
		return fmt.Errorf("invalid port %d", p.Port)
	}
	switch p.Proto {
	case ProtoVLESS:
		if p.UUID == "" {
			return errors.New("vless profile needs a uuid")
		}
	case ProtoVMess:
		if p.UUID == "" {
			return errors.New("vmess profile needs a uuid")
		}
	case ProtoTrojan:
		if p.Password == "" {
			return errors.New("trojan profile needs a password")
		}
	case ProtoShadowsocks:
		if p.Password == "" {
			return errors.New("shadowsocks profile needs a password")
		}
		if p.Method == "" {
			return errors.New("shadowsocks profile needs a method")
		}
	default:
		return fmt.Errorf("unsupported protocol %q", p.Proto)
	}
	switch p.Network {
	case "", "tcp", "ws", "grpc", "h2", "http", "xhttp", "kcp", "mkcp", "quic", "httpupgrade", "splithttp":
	default:
		return fmt.Errorf("unsupported network %q", p.Network)
	}
	switch p.Security {
	case "", "none", "tls", "reality":
	default:
		return fmt.Errorf("unsupported security %q", p.Security)
	}
	if p.Security == "reality" && p.PublicKey == "" {
		return errors.New("reality needs a public key")
	}
	if p.PinAuto {
		if p.Security != "tls" {
			return errors.New("accepting a changed certificate automatically " +
				"only applies to tls")
		}
		if !p.CanAutoPin() {
			return fmt.Errorf("this profile sends the name %s and nothing has "+
				"shown that the server's certificate fails to match it, so a "+
				"changed certificate can be checked properly rather than "+
				"accepted blindly. Clear the pin and let it be verified the "+
				"ordinary way — or, if that name is borrowed, pin the "+
				"certificate first and this becomes available",
				p.VerifiableName())
		}
	}
	return nil
}

// VerifiableName is the name this connection's certificate would be checked
// against, or empty when there is none.
//
// This is what decides whether a certificate can be verified at all. An address
// that is a bare IP, with no SNI or an SNI that is also an IP, leaves nothing to
// check a certificate against: no name, so no authority can have issued one for
// it, so a pin is the only thing standing anywhere. Everything else has a name,
// and a name is enough to do this properly.
//
// The SNI comes first because that is what the core sends and therefore what
// the far end answers for; the address is only the fallback the core itself
// uses when no SNI is set.
func (p *Profile) VerifiableName() string {
	name := p.SNI
	if name == "" {
		name = p.Address
	}
	if name == "" || net.ParseIP(name) != nil {
		return ""
	}
	return name
}

// CanAutoPin reports whether this profile is one where accepting a changed
// certificate unseen is even an option to offer.
//
// Two ways to have nothing to verify against. The plain one is no name at all:
// a bare address, where no authority could have issued a certificate in the
// first place. The other took a working profile to notice — a borrowed SNI is
// a real hostname, so it reads as verifiable, but the certificate that comes
// back is for the server's own name and validation can never succeed. From the
// outside the two are the same situation, and the only way to tell them apart
// is to have looked at the certificate: PinUnverifiable is that look.
func (p *Profile) CanAutoPin() bool {
	if p.Security != "tls" {
		return false
	}
	if p.VerifiableName() == "" {
		return true
	}
	return p.PinnedCert != "" && p.PinUnverifiable
}

// ALPNList splits the comma separated ALPN field.
func (p *Profile) ALPNList() []string {
	list := splitList(p.ALPN)
	drop := map[string]bool{}

	// h3 only exists over QUIC. Share links routinely carry it alongside h2 on
	// a plain TCP profile — offering it there advertises a protocol this
	// connection cannot speak, and a server that picks it leaves both ends
	// waiting for the other to start.
	if p.Network != "" && p.Network != "quic" {
		drop["h3"] = true
	}

	// And h2 has no place on a transport that works by upgrading an HTTP/1.1
	// request. WebSocket and httpupgrade both do exactly that: they send
	// `Upgrade:` over HTTP/1.1 and expect a 101 back. If ALPN offers h2 and the
	// server takes it, the connection is an HTTP/2 one as far as the server is
	// concerned, the HTTP/1.1 request that arrives on it is not something it
	// can read, and it closes without answering.
	//
	// What that looks like from here is a dial that fails with EOF and nothing
	// else — no refusal, no error, no clue. It is intermittent too, because
	// which protocol gets picked depends on the server's configuration and
	// sometimes on which server answered. Share links from the common panels
	// carry `alpn=h2,http/1.1` on WebSocket profiles as a matter of course, so
	// this is not a rare mistake; it is the default one.
	if p.Network == "ws" || p.Network == "httpupgrade" {
		drop["h2"] = true
	}

	if len(drop) == 0 {
		return list
	}
	out := list[:0]
	for _, a := range list {
		if !drop[a] {
			out = append(out, a)
		}
	}
	return out
}

// PinnedCertHex returns the pinned digest in the plain lowercase hex form the
// core expects, or "" when none is set or it is not a SHA-256 digest.
//
// Both spellings people actually have are accepted: the bare hex a fingerprint
// tool prints, and the AA:BB:CC form openssl prints. Anything else is ignored
// rather than passed through, because a malformed pin would make the core
// reject every certificate and the failure would look like a network problem.
func (p *Profile) PinnedCertHex() string {
	h := strings.ToLower(strings.TrimSpace(p.PinnedCert))
	h = strings.ReplaceAll(h, ":", "")
	h = strings.ReplaceAll(h, " ", "")
	if len(h) != 64 {
		return ""
	}
	for _, c := range h {
		if !(c >= '0' && c <= '9' || c >= 'a' && c <= 'f') {
			return ""
		}
	}
	return h
}

// PinnedCertValid reports whether a non-empty PinnedCert is usable, so a typo
// can be refused at the point it is entered rather than at connect time.
func (p *Profile) PinnedCertValid() bool {
	return strings.TrimSpace(p.PinnedCert) == "" || p.PinnedCertHex() != ""
}

// Strategy is how a group picks among its members.
type Strategy string

const (
	// StrategyLeastPing probes every member and uses the one answering
	// fastest. This is the only setting that gives real failover: a member
	// that stops answering is dropped from selection without a reconnect.
	StrategyLeastPing Strategy = "leastPing"
	// StrategyLeastLoad samples latency repeatedly and prefers the member
	// with the steadiest results. Also health-aware, at the cost of more
	// probing.
	StrategyLeastLoad Strategy = "leastLoad"
	// StrategyRandom spreads connections at random. No health awareness: a
	// dead member keeps getting its share of connections.
	StrategyRandom Strategy = "random"
	// StrategyRoundRobin cycles through members in order, with the same
	// caveat as random.
	StrategyRoundRobin Strategy = "roundRobin"
	// StrategyBalance spreads connections across every member that is
	// answering, and only those.
	//
	// It is the same machinery as StrategyLeastLoad — the core's leastLoad
	// strategy picks a set of candidates and then rolls a die among them — with
	// the set opened up to everything healthy instead of narrowed to one. That
	// is the difference between "the steadiest server" and "share the load",
	// and it is one number in the generated config.
	//
	// What it buys over random and round-robin is the health check: those two
	// keep handing connections to a server that has stopped answering, because
	// nothing is watching. This one drops it.
	StrategyBalance Strategy = "balance"
)

// Strategies lists every strategy, health-aware ones first.
func Strategies() []Strategy {
	return []Strategy{StrategyLeastPing, StrategyLeastLoad, StrategyBalance,
		StrategyRandom, StrategyRoundRobin}
}

// Valid reports whether st is a known strategy.
func (st Strategy) Valid() bool {
	for _, k := range Strategies() {
		if st == k {
			return true
		}
	}
	return false
}

// HealthAware reports whether the strategy reacts to a member going down.
// Only these give failover; the others merely spread load.
func (st Strategy) HealthAware() bool {
	return st == StrategyLeastPing || st == StrategyLeastLoad ||
		st == StrategyBalance
}

// Spreads reports whether the strategy uses more than one member at a time.
//
// It decides what the Status page may claim. Under the strategies that pick
// one, naming one is the answer; under these, naming one would be a tidier
// answer than the truth — several members really are carrying traffic, and the
// page has no business choosing a favourite among them.
func (st Strategy) Spreads() bool {
	return st == StrategyBalance || st == StrategyRandom ||
		st == StrategyRoundRobin
}

// Describe returns a one-line summary for the UI and logs.
func (st Strategy) Describe() string {
	switch st {
	case StrategyLeastPing:
		return "use the fastest responding server, drop ones that stop answering"
	case StrategyLeastLoad:
		return "use the server with the steadiest latency"
	case StrategyRandom:
		return "spread connections at random, no failover"
	case StrategyRoundRobin:
		return "cycle through members in order, no failover"
	case StrategyBalance:
		return "share the load across every server that is answering"
	default:
		return string(st)
	}
}

// Group is a set of profiles used together, with a strategy deciding which
// member carries a given connection.
type Group struct {
	ID       string   `json:"id"`
	Name     string   `json:"name"`
	Strategy Strategy `json:"strategy"`
	// Members holds profile IDs, in the order the user arranged them.
	Members []string `json:"members"`

	// ProbeURL and ProbeInterval drive the health checks the health-aware
	// strategies depend on.
	ProbeURL      string `json:"probe_url,omitempty"`
	ProbeInterval string `json:"probe_interval,omitempty"`
}

// Label returns a human readable name.
func (g *Group) Label() string {
	if g.Name != "" {
		return g.Name
	}
	return g.ID
}

// Normalize fills in defaults.
func (g *Group) Normalize() {
	if !g.Strategy.Valid() {
		g.Strategy = StrategyLeastPing
	}
	if g.ProbeURL == "" {
		g.ProbeURL = DefaultProbeURL
	}
	if g.ProbeInterval == "" {
		g.ProbeInterval = DefaultProbeInterval
	}
}

// Validate reports whether the group can be connected to.
func (g *Group) Validate() error {
	if len(g.Members) == 0 {
		return errors.New("group has no members")
	}
	if !g.Strategy.Valid() {
		return fmt.Errorf("unknown strategy %q", g.Strategy)
	}
	return g.ValidateProbeURL()
}

// ValidateProbeURL checks the health-check address.
//
// A wrong one does not stop anything: the core starts, the tunnel comes up,
// and every probe fails. All members then look equally dead, the ranking is
// made of nothing, and the balancer falls back to whichever member happens to
// come first — a group that silently stops being a group. Nothing on any
// screen says so, so it is refused at the point where someone typed it.
func (g *Group) ValidateProbeURL() error {
	if g.ProbeURL == "" {
		return nil // Normalize fills the default.
	}
	u, err := url.Parse(g.ProbeURL)
	if err != nil {
		return fmt.Errorf("health check address %q is not a URL: %w", g.ProbeURL, err)
	}
	if u.Scheme != "http" && u.Scheme != "https" {
		return fmt.Errorf("health check address %q has to start with http:// "+
			"or https://", g.ProbeURL)
	}
	if u.Host == "" {
		return fmt.Errorf("health check address %q names no host", g.ProbeURL)
	}
	return nil
}

// Defaults for group health checking. A 204 endpoint is used because it
// returns no body, which keeps the probe cheap on a metered link.
const (
	// Cloudflare's captive-portal endpoint. It is built for exactly this —
	// 204, empty body, no redirect, no cookies — and it is anycast, so
	// whichever proxy server the check goes through is answered by an edge
	// near that server. What gets measured is then the path from the router to
	// the server, which is the thing the members are being ranked on, rather
	// than how far each server happens to sit from one fixed machine.
	DefaultProbeURL = "https://cp.cloudflare.com/generate_204"
	// How often each member is probed. This is also how long a dead server
	// keeps being used: the balancer picks from the last measurement, so
	// nothing changes until the next probe marks the member unhealthy. Three
	// minutes — the value this started with — means up to three minutes with
	// no internet on a home line, which is not failover as anyone means it.
	//
	// The probe is one request whose response body is empty, per member, so a
	// minute costs nothing worth counting even on the 128 MB floor.
	DefaultProbeInterval = "60s"
)

// TargetKind says whether the active selection is a single server or a group.
type TargetKind string

const (
	TargetProfile TargetKind = "profile"
	TargetGroup   TargetKind = "group"
)

// Subscription is a remote list of profiles.
type Subscription struct {
	ID      string `json:"id"`
	Name    string `json:"name"`
	URL     string `json:"url"`
	Updated string `json:"updated,omitempty"`
	Count   int    `json:"count"`
}

// Settings is the global daemon configuration, mirroring /etc/config/xwrt.
type Settings struct {
	Enabled bool   `json:"enabled"`
	Mode    Mode   `json:"mode"`
	Active  string `json:"active"`
	// ActiveKind says whether Active names a profile or a group.
	ActiveKind TargetKind `json:"active_kind"`

	SocksPort int `json:"socks_port"`
	HTTPPort  int `json:"http_port"`
	// TProxPort serves the transparent inbound: TCP only in redirect and mixed
	// modes, TCP and UDP in tproxy mode.
	TProxPort int `json:"tproxy_port"`
	DNSPort   int `json:"dns_port"`
	APIPort   int `json:"api_port"`
	StatsPort int `json:"stats_port"`

	DNS      string  `json:"dns"`
	DNSMode  DNSMode `json:"dns_mode"`
	LogLevel string  `json:"log_level"`

	AllowLAN    bool `json:"allow_lan"`
	AutoConnect bool `json:"auto_connect"`
	IPv6        bool `json:"ipv6"`
	// ProxyRouter also captures traffic originating on the router itself,
	// not just forwarded LAN traffic.
	ProxyRouter bool `json:"proxy_router"`

	// WANRestart lets the daemon restart the upstream interface (ifup) when
	// the line has gone dead without going down — sending, receiving nothing.
	//
	// Off by default. It is the right cure on a mobile line, where it is what a
	// person does by hand, and the wrong one on a line whose silence has some
	// other cause, where it would bounce the link to no purpose. Detection is
	// always on and says what it saw; acting on it is the operator's choice.
	WANRestart bool `json:"wan_restart"`

	// KillSwitch keeps LAN traffic from leaving outside the tunnel while the
	// VPN is meant to be on: during a reconnect, after a failed connect, across
	// a restart of the daemon, and for connections that were opened before the
	// tunnel came up. See fw/guard.go.
	//
	// On by default. Turning the VPN off with Disconnect always lifts it; this
	// only decides whether the daemon holds the line while the VPN is on but
	// the tunnel is not there.
	KillSwitch bool `json:"kill_switch"`

	// BlockQUIC refuses UDP 443 from LAN clients in the one mode that cannot
	// proxy it.
	//
	// In redirect mode QUIC goes straight out, which is both a leak and, on a
	// network where the direct path is filtered or shaped, the reason a video
	// stalls: the client waits on a QUIC connection that will never work
	// properly instead of using the TCP one that would have been proxied. A
	// browser drops to TCP as soon as its UDP is refused, so refusing it is
	// how the fallback happens in a second rather than after a timeout — and
	// it is a refusal, not a silent drop, for exactly that reason.
	//
	// It does nothing in the other three modes, which carry UDP themselves.
	BlockQUIC bool `json:"block_quic"`

	// SyncTime sets this device's clock from the network when it is far enough
	// out to matter, before connecting and again once the tunnel is up.
	//
	// It is on by default, and it is on because of a deadlock most routers
	// cannot get out of on their own. A board with no battery-backed clock
	// boots in 1970 and waits for NTP; here the way out is the tunnel, the
	// tunnel needs a clock that TLS will accept, and REALITY compares the
	// client's clock against the server's inside a window the server chooses.
	// So the device cannot reach the network to learn the time, because it does
	// not know the time.
	//
	// Writing the system clock is an intrusive thing for a VPN manager to do,
	// which is why it is a setting and not a given. See timesync.go for how the
	// time is found and why a single source is never trusted with it.
	SyncTime bool `json:"sync_time"`

	// ConnIdle is how many seconds a connection may carry no data before the
	// core closes it.
	//
	// This is not a tuning knob, it is a correctness one, and the number that
	// was hard-coded here was wrong. Half an hour sounds generous until you ask
	// what is actually idle on a home network: a phone holds one connection to
	// its push service open for as long as it is switched on, and sends
	// nothing down it for hours. Close that connection and the phone does not
	// find out — it learns at its next heartbeat, which on a sleeping phone can
	// be a long time, and then backs off further after the failure. What the
	// owner sees is notifications arriving late, or a message that is announced
	// and then not there when they open the app.
	//
	// So the default is measured in hours, not minutes. An idle connection
	// costs a socket and a small buffer; a household's worth of them is
	// affordable even on the 128 MB floor this targets, and far cheaper than
	// the alternative. 0 leaves the core's own default, which is 300 seconds.
	ConnIdle int `json:"conn_idle"`

	// KeepAlive is how often, in seconds, the tunnel's own connections to the
	// server are made to carry something even when nothing is being sent.
	//
	// ConnIdle stops this device closing a quiet connection. It does nothing
	// about everything between this device and the server — the operator's
	// NAT, a DPI box, a CDN — each of which has an idle timeout of its own and
	// removes a connection it has not seen traffic on, silently, in both
	// directions. The phone behind it holds its push connection open and is
	// not told; its next heartbeat is up to half an hour away.
	//
	// So every connection to the server is kept visibly alive: WebSocket
	// connections send a ping the server answers, and every TCP socket gets
	// keepalive probes at this interval. 0 means the default; a negative value
	// turns it off and leaves the core's own behaviour.
	KeepAlive int `json:"keepalive"`

	// Sniff decides whether the core reads the destination name out of the
	// first packet of a connection.
	//
	// It is what makes a rule about a domain possible at all, because a
	// firewall only ever sees addresses. The cost is in the core's own words:
	// with sniffing on, "the client must send data first before the proxy
	// server actually establishes a connection", which breaks every protocol
	// where the server speaks first — SMTP, SSH, and the game servers that
	// send their handshake before the client says anything. Those connections
	// are never made at all: the core waits for the client, the client waits
	// for the server.
	//
	//	auto  on when a rule needs it, off otherwise (the default)
	//	on    always, even with no domain rules
	//	off   never; domain rules stop matching
	Sniff SniffMode `json:"sniff"`

	XrayBin string `json:"xray_bin"`
	HevBin  string `json:"hev_bin"`
	RunDir  string `json:"run_dir"`

	// TUN mode parameters.
	TunName string `json:"tun_name"`
	TunAddr string `json:"tun_addr"`
	TunMask string `json:"tun_mask"`
	TunMTU  int    `json:"tun_mtu"`

	FwMark     string `json:"fwmark"`
	RouteTable int    `json:"route_table"`

	// LANDevice / WANDevice override auto-detection when non-empty. Leaving
	// them empty is the supported default: the daemon detects them at runtime,
	// which is what makes this portable across OpenWrt devices.
	LANDevice string `json:"lan_device"`
	WANDevice string `json:"wan_device"`

	// UpdateCheck lets the daemon ask, once a day, whether a newer release
	// exists. Nothing is ever installed without someone asking for it; this
	// only decides whether the question is asked at all, for people who would
	// rather their router talked to nobody.
	UpdateCheck bool `json:"update_check"`
	// UpdateRepo is where it looks: an owner/name repository whose releases
	// carry the bundles and a sha256sums file. Configurable because a fork
	// should be able to update from its own releases rather than from ours.
	UpdateRepo string `json:"update_repo"`

	// BypassIP holds extra CIDRs that must never go through the proxy.
	BypassIP []string `json:"bypass_ip"`
	// BypassMAC holds LAN client MACs excluded from transparent proxying.
	BypassMAC []string `json:"bypass_mac"`
}

// DefaultUpdateRepo is the project's own releases. A build that ships from
// somewhere else sets update_repo and never touches this.
const DefaultUpdateRepo = "ozgunokan/xDivine-Ray"

// DefaultDNS is the upstream resolver a new installation uses; LegacyDNS is the
// one every installation before 1.0.32 was shipped with. See Defaults.
const (
	DefaultDNS = "https://1.1.1.1/dns-query"
	LegacyDNS  = "1.1.1.1"
)

// Defaults returns the built-in settings used when /etc/config/xwrt is absent
// or incomplete.
func Defaults() Settings {
	return Settings{
		Enabled:   false,
		Mode:      ModeMixed,
		SocksPort: 10808,
		HTTPPort:  10809,
		TProxPort: 12345,
		DNSPort:   15353,
		APIPort:   8787,
		StatsPort: 10085,
		// DNS over HTTPS rather than the bare address it used to be. A bare
		// address is DNS over TCP, and the core opens a fresh connection —
		// through the tunnel, so a fresh handshake to the server — for every
		// query; DoH keeps one HTTP/2 connection and asks everything over it.
		// Measured on an LTE line through the tunnel, a burst of fifteen cold
		// lookups the way a phone makes them: 140–170 ms median over DoH,
		// 280–350 ms over TCP. That is the wait before every new site opens.
		DNS:      DefaultDNS,
		DNSMode:  DNSDnsmasq,
		LogLevel: "warning",
		AllowLAN: true,
		// On, so a device that comes up with no configuration file still
		// reconnects by itself; the shipped configuration says the same. It is
		// only consulted when there is no file at all — Normalize does not
		// touch booleans, because a false it filled in would be
		// indistinguishable from a false the operator chose, and a switch that
		// turns itself back on is worse than no switch.
		AutoConnect: true,
		// On by default, and only redirect mode ever acts on it. Leaving it
		// off would mean the default behaviour of that mode is to let every
		// QUIC connection past the tunnel, which is not something anyone
		// choosing a proxy mode is asking for.
		BlockQUIC: true,
		// On: a VPN that lets traffic out around it during every reconnect is
		// not one anybody chose. See fw/guard.go.
		KillSwitch: true,
		// On, because the device this runs on usually has no clock of its own
		// and the thing that would fix that is on the far side of the tunnel
		// it cannot open with a wrong clock.
		SyncTime:    true,
		UpdateCheck: true,
		UpdateRepo:  DefaultUpdateRepo,
		IPv6:        false,
		// Four hours. Long enough that a phone's push connection survives a
		// night, short enough that something genuinely abandoned is still
		// cleaned up the same day.
		ConnIdle:   14400,
		KeepAlive:  30,
		Sniff:      SniffAuto,
		XrayBin:    "xray",
		HevBin:     "hev-socks5-tunnel",
		RunDir:     "/var/run/xwrt",
		TunName:    "xwrt0",
		TunAddr:    "198.18.0.1",
		TunMask:    "255.255.0.0",
		TunMTU:     8500,
		FwMark:     "0x1e0",
		RouteTable: 180,
	}
}

// ReservedDNSPort is the one value dns_port can never take.
//
// It looks like the right answer — "DNS port", so 53 — and it is the one
// number guaranteed not to work. The core's resolver is a second resolver
// behind dnsmasq, which already holds 53 on every OpenWrt device, so the core
// cannot start ("port 53 is already in use"). And if it could, dnsmasq would be
// told to forward to 127.0.0.1#53, which is itself. People set it while trying
// to fix DNS, after which the tunnel would not come up at all; it is put back
// to the default instead, with a warning naming what was done.
const ReservedDNSPort = 53

// Normalize fills in zero values with defaults so a partially written UCI file
// still produces a usable configuration.
func (s *Settings) Normalize() {
	d := Defaults()
	if !s.Mode.Valid() {
		s.Mode = d.Mode
	}
	if s.ActiveKind != TargetGroup {
		s.ActiveKind = TargetProfile
	}
	if s.SocksPort == 0 {
		s.SocksPort = d.SocksPort
	}
	if s.HTTPPort == 0 {
		s.HTTPPort = d.HTTPPort
	}
	if s.TProxPort == 0 {
		s.TProxPort = d.TProxPort
	}
	if s.DNSPort == 0 || s.DNSPort == ReservedDNSPort {
		s.DNSPort = d.DNSPort
	}
	if s.APIPort == 0 {
		s.APIPort = d.APIPort
	}
	if s.StatsPort == 0 {
		s.StatsPort = d.StatsPort
	}
	if s.DNS == "" {
		s.DNS = d.DNS
	}
	switch s.DNSMode {
	case DNSDnsmasq, DNSRedirect, DNSOff:
	default:
		s.DNSMode = d.DNSMode
	}
	if s.LogLevel == "" {
		s.LogLevel = d.LogLevel
	}
	if s.ConnIdle == 0 {
		s.ConnIdle = d.ConnIdle
	}
	s.KeepAlive = normalizeKeepAlive(s.KeepAlive, d.KeepAlive)
	if !s.Sniff.Valid() {
		s.Sniff = d.Sniff
	}
	if s.XrayBin == "" {
		s.XrayBin = d.XrayBin
	}
	if s.HevBin == "" {
		s.HevBin = d.HevBin
	}
	if s.RunDir == "" {
		s.RunDir = d.RunDir
	}
	if s.TunName == "" {
		s.TunName = d.TunName
	}
	if s.TunAddr == "" {
		s.TunAddr = d.TunAddr
	}
	if s.TunMask == "" {
		s.TunMask = d.TunMask
	}
	if s.TunMTU == 0 {
		s.TunMTU = d.TunMTU
	}
	if s.FwMark == "" {
		s.FwMark = d.FwMark
	}
	if s.RouteTable == 0 {
		s.RouteTable = d.RouteTable
	}
}

// MarkValue parses FwMark, which may be written as decimal or with an 0x
// prefix, into the integer the core's sockopt expects.
func (s *Settings) MarkValue() int {
	v, err := strconv.ParseInt(strings.TrimSpace(s.FwMark), 0, 32)
	if err != nil || v <= 0 {
		d, _ := strconv.ParseInt(Defaults().FwMark, 0, 32)
		return int(d)
	}
	return int(v)
}

// MarkHex renders the firewall mark in the 0x form nft and ip rule expect.
func (s *Settings) MarkHex() string {
	return fmt.Sprintf("0x%x", s.MarkValue())
}

// Three marks are derived from the one configured base so an operator has a
// single knob, and so the three can never be confused with each other:
//
//	base+0  set by the core on its own sockets, so its upstream traffic is
//	        never captured again
//	base+1  set on TPROXY'd packets, to steer them into the local table
//	base+2  set on UDP in mixed mode, to steer it into the TUN table
func (s *Settings) MarkTProxy() int { return s.MarkValue() + 1 }
func (s *Settings) MarkTunUDP() int { return s.MarkValue() + 2 }
func (s *Settings) MarkTProxyHex() string {
	return fmt.Sprintf("0x%x", s.MarkTProxy())
}
func (s *Settings) MarkTunUDPHex() string {
	return fmt.Sprintf("0x%x", s.MarkTunUDP())
}

// Stats is a traffic counter snapshot.
type Stats struct {
	Uplink       int64 `json:"uplink"`
	Downlink     int64 `json:"downlink"`
	UplinkRate   int64 `json:"uplink_rate"`
	DownlinkRate int64 `json:"downlink_rate"`
}

// MemberUsage is one server inside a group, and what it has carried.
type MemberUsage struct {
	ProfileID string `json:"profile_id,omitempty"`
	Name      string `json:"name"`
	Uplink    int64  `json:"uplink"`
	Downlink  int64  `json:"downlink"`
	// Live is true when this member is the one the balancer is handing new
	// connections to.
	//
	// With a health-aware strategy this is the core's own answer, asked for
	// directly. It used to be read off the counters — "its numbers moved
	// recently" — and that is wrong for exactly the reason it looks right:
	// the health check goes through every member's own tunnel, so every
	// member's counters move in turn and two or three servers are named at
	// once while one is carrying everything.
	//
	// With random or round-robin there is no single answer to give: those
	// strategies spread connections across members deliberately, and more
	// than one really is in use. There is also no health check under them, so
	// nothing pollutes the counters and the movement reading is honest.
	Live bool `json:"live"`
	// Rank is this member's position in the balancer's order, 1 for the one
	// it would choose. Zero means the balancer left it out — it failed its
	// last health check — or that there is no ranking to report.
	Rank int `json:"rank,omitempty"`
	// LatencyMS is how long a plain TCP handshake to this server took from the
	// router, with nothing else in the way. Zero means not measured.
	//
	// This is not the number the core ranks on: the core's probe is a whole
	// request through the tunnel. It is the part of that number which differs
	// between members, and unlike the core's it can be shown for every
	// strategy rather than only the two that run an observatory.
	LatencyMS int `json:"latency_ms,omitempty"`
	// Unreachable is true when the handshake above did not complete. It is a
	// separate field rather than a zero latency because "did not answer" and
	// "not measured yet" have to look different on screen.
	Unreachable bool `json:"unreachable,omitempty"`
}

// Status is the runtime state reported to clients.
type Status struct {
	Connected bool `json:"connected"`
	Mode      Mode `json:"mode"`
	// TargetKind says whether the daemon is on a single server or a group;
	// ProfileID/ProfileName name whichever it is.
	TargetKind    TargetKind `json:"target_kind,omitempty"`
	ProfileID     string     `json:"profile_id,omitempty"`
	ProfileName   string     `json:"profile_name,omitempty"`
	GroupStrategy string     `json:"group_strategy,omitempty"`
	GroupMembers  int        `json:"group_members,omitempty"`
	// GroupLive names the members actually carrying traffic right now, and
	// GroupUsage is every member with what it has carried since the connect.
	//
	// A group used to report its own name and stop there, which on a router
	// with five servers answers none of the question anyone actually has:
	// which one am I going through? The balancer does not announce its choice,
	// and under random or round-robin there is genuinely more than one answer
	// at a time — so this is a list, and it is read off the counters rather
	// than from what the strategy claims it would do.
	GroupLive     []string      `json:"group_live,omitempty"`
	GroupUsage    []MemberUsage `json:"group_usage,omitempty"`
	Since         string        `json:"since,omitempty"`
	UptimeSeconds int64         `json:"uptime_seconds"`
	CoreRunning   bool          `json:"core_running"`
	TunRunning    bool          `json:"tun_running,omitempty"`
	LANDevice     string        `json:"lan_device,omitempty"`
	WANDevice     string        `json:"wan_device,omitempty"`
	WANGateway    string        `json:"wan_gateway,omitempty"`
	Firewall      string        `json:"firewall,omitempty"`
	// LastError carries the most recent failure with the step it happened in,
	// so a client can say what went wrong without fetching the log. It is
	// cleared by a successful connect.
	LastError *LastError `json:"last_error,omitempty"`
	Stats     Stats      `json:"stats"`
	// Version is the build the *running* daemon came from, which is not always
	// the build on disk: upgrading replaces the binary but the old process
	// keeps serving until it is restarted. Reporting it here is what makes
	// that visible instead of mysterious.
	Version string `json:"version,omitempty"`
	// CoreVersion is the proxy core the daemon probed at connect time.
	CoreVersion string `json:"core_version,omitempty"`
	// AutoConnect is a setting rather than runtime state, and it is here
	// because it answers a question about right now: whether this device comes
	// back on its own after a power cut, or waits for someone to log in. On a
	// line with no way out except the tunnel, that is the difference between a
	// blip and an evening.
	AutoConnect bool `json:"auto_connect"`

	// UpdateAvailable and UpdateVersion are what the daemon last learned from
	// the release page. They are in the status because every page polls it
	// already, and an update nobody is told about is an update nobody installs.
	UpdateAvailable bool   `json:"update_available,omitempty"`
	UpdateVersion   string `json:"update_version,omitempty"`

	// CoreFaults are the errors the proxy core has repeated since it started,
	// most frequent first. A connection that is up and still not right says so
	// here and nowhere else: the log holds the last two thousand lines, which
	// on a busy router is minutes, and the fault worth seeing is usually older
	// than that and has happened hundreds of times since.
	CoreFaults []CoreFault `json:"core_faults,omitempty"`

	// SystemFirewallDown says the device's own firewall is not in the kernel —
	// not this daemon's capture rules, OpenWrt's. That means no masquerade,
	// which means nothing behind this router can reach the internet except
	// through the tunnel.
	//
	// It is reported here because of when it is discovered. A router whose
	// clients go through the tunnel never consults the masquerade, so the fault
	// is invisible for as long as the tunnel is up and arrives, in full, the
	// moment somebody disconnects — at which point the router itself still
	// pings, still resolves names, and the configuration still says it
	// masquerades. Every obvious check passes and the clients have nothing.
	SystemFirewallDown bool `json:"system_firewall_down,omitempty"`
	// SystemFirewallReason is what the firewall said when asked why, which is
	// usually the file it cannot parse. Empty when it had nothing to say, which
	// normally means it was simply never started.
	SystemFirewallReason string `json:"system_firewall_reason,omitempty"`

	// LineStalledSince says the upstream line is sending and getting nothing
	// back, and since when. Empty while the line answers.
	//
	// A mobile line can die without going down: the interface stays up, keeps
	// its address, and every packet leaves and none returns. Nothing announces
	// it, so the status said "connected" for eight hours on a device whose
	// line had been dead since the morning, and the only visible sign was the
	// core's DNS failing a few hundred times — which reads as a DNS problem and
	// is not one. See linewatch.go.
	LineStalledSince string `json:"line_stalled_since,omitempty"`
	// LineRestarts counts the times the daemon restarted the upstream
	// interface for this, when wan_restart allows it to.
	LineRestarts int `json:"line_restarts,omitempty"`
	// LeakGuard is true while LAN traffic is held to the tunnel (kill_switch).
	// With connected false it means the LAN has no internet on purpose: the
	// VPN is on and the tunnel is not there.
	LeakGuard bool `json:"leak_guard,omitempty"`
}

// CoreFault is one error a child process keeps producing, and how much.
type CoreFault struct {
	// Source is which process said it: the core, or the tunnel.
	Source string `json:"source,omitempty"`
	// Message is the error with the particulars of any single occurrence —
	// connection id, address, port — taken out, since that is what makes two
	// occurrences of the same fault comparable at all.
	Message string `json:"message"`
	Count   int    `json:"count"`
	First   string `json:"first,omitempty"`
	Last    string `json:"last,omitempty"`
}

func splitList(s string) []string {
	if strings.TrimSpace(s) == "" {
		return nil
	}
	parts := strings.Split(s, ",")
	out := make([]string, 0, len(parts))
	for _, p := range parts {
		if p = strings.TrimSpace(p); p != "" {
			out = append(out, p)
		}
	}
	return out
}

// SameServer reports whether two profiles describe the same server.
//
// Identity deliberately excludes the name. Providers rename their nodes
// constantly — load percentages, flags, expiry dates in the label — and a
// refresh that treated a rename as a different server would throw away
// everything the operator attached to it.
//
// It also excludes anything cosmetic: what makes two entries the same server
// is where they connect and who they log in as.
func SameServer(a, b *Profile) bool {
	return a.Proto == b.Proto &&
		a.Address == b.Address &&
		a.Port == b.Port &&
		a.UUID == b.UUID &&
		a.Password == b.Password &&
		a.Path == b.Path &&
		a.SNI == b.SNI
}

// MergeSubscription reconciles what a subscription just returned with what is
// already stored for it.
//
// Replacing the lot is the obvious implementation and the wrong one: every
// profile would get a new id, and an id is what a group's membership and the
// active selection are made of. A subscription refreshed on a schedule would
// quietly empty every group it feeds. Anything the operator attached to a
// server by hand — a pinned certificate above all — would go with it.
//
// So a server that is still in the list keeps its id and its pinned
// certificate, and takes everything else from the new listing. A server that
// is gone from the listing is dropped, which is the point of a subscription.
// Profiles from elsewhere are untouched.
func MergeSubscription(stored, fetched []Profile, subID string, newID func() string) []Profile {
	out := make([]Profile, 0, len(stored)+len(fetched))
	var mine []Profile
	for _, p := range stored {
		if p.Subscription == subID {
			mine = append(mine, p)
			continue
		}
		out = append(out, p)
	}

	used := make([]bool, len(mine))
	for i := range fetched {
		p := fetched[i]
		p.Subscription = subID
		for j := range mine {
			if used[j] || !SameServer(&mine[j], &p) {
				continue
			}
			used[j] = true
			p.ID = mine[j].ID
			// The certificate was pinned against this server by hand, and the
			// listing never carries one. Keeping it is the difference between
			// a refresh and a reset.
			if p.PinnedCert == "" {
				p.PinnedCert = mine[j].PinnedCert
			}
			break
		}
		if p.ID == "" {
			p.ID = newID()
		}
		out = append(out, p)
	}
	return out
}

// PruneMembers drops member ids that no longer name a profile, which is what a
// subscription that stopped listing a server leaves behind.
func PruneMembers(groups []Group, profiles []Profile) []Group {
	alive := make(map[string]bool, len(profiles))
	for i := range profiles {
		alive[profiles[i].ID] = true
	}
	for i := range groups {
		kept := groups[i].Members[:0]
		for _, id := range groups[i].Members {
			if alive[id] {
				kept = append(kept, id)
			}
		}
		groups[i].Members = kept
	}
	return groups
}

// The bounds on KeepAlive. Below ten seconds a ping is traffic for its own
// sake — no middlebox anywhere forgets a connection that fast — and on a
// metered line every connection pays for it. Above ten minutes it stops
// protecting against the operators that time out soonest.
const (
	KeepAliveMin = 10
	KeepAliveMax = 600
)

// normalizeKeepAlive keeps a negative value (off) as it is, turns 0 into the
// default, and holds anything else inside the bounds.
func normalizeKeepAlive(v, def int) int {
	switch {
	case v < 0:
		return -1
	case v == 0:
		return def
	case v < KeepAliveMin:
		return KeepAliveMin
	case v > KeepAliveMax:
		return KeepAliveMax
	}
	return v
}

// SniffMode says when the core should read the destination name out of a
// connection's first packet.
type SniffMode string

const (
	// SniffAuto turns sniffing on only when something needs it: a rule that
	// matches on a domain. Nothing else in this project uses the sniffed name —
	// the destination is left alone (routeOnly) — so with no such rule,
	// sniffing is pure cost, and the cost is that server-first protocols do not
	// connect at all.
	SniffAuto SniffMode = "auto"
	// SniffOn is always on, for a configuration whose rules this cannot see:
	// one driven from outside, or a rule added later in a session.
	SniffOn SniffMode = "on"
	// SniffOff is never on. Domain rules stop matching; address rules and
	// everything else are unaffected.
	SniffOff SniffMode = "off"
)

func (m SniffMode) Valid() bool {
	switch m {
	case SniffAuto, SniffOn, SniffOff:
		return true
	}
	return false
}
