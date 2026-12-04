package fw

import (
	"fmt"
	"os/exec"
	"strings"

	"xwrt/internal/model"
)

// The leak guard.
//
// The capture rules decide where traffic goes while they are installed. They
// say nothing about traffic they never see, and on a real device that was most
// of the leak:
//
//   - A connection opened while the tunnel was being rebuilt — a reconnect, a
//     server switch, the six seconds of an upgrade — went out directly, and
//     stayed out directly for its whole life. Capture is a NAT redirect, and
//     NAT is decided once, on a connection's first packet; every later packet
//     follows that decision. A desktop app's long-lived connection opened
//     during a reconnect was measured still going straight out of the LTE line
//     forty minutes later, with the tunnel up the whole time.
//   - Anything that is neither TCP nor UDP — ping above all — is captured by no
//     mode except TUN, and went out directly with the device's real address.
//
// The guard closes both by asking the one question that has a fixed answer:
// should a packet from a LAN client be forwarded out of this router to the
// internet, other than into the tunnel? While the VPN is meant to be on, no —
// except to destinations and devices the operator set to bypass, and except
// the replies to connections someone opened from outside (a port forward).
// Those packets are refused, not dropped: a TCP reset makes an app reconnect at
// once, and this time the connection is captured; anything else gets
// "administratively prohibited", which a ping reports immediately instead of
// timing out.
//
// It lives in a table of its own because its lifetime is not the capture
// rules'. They come and go with each rebuild; the guard stays through a
// reconnect, a failed connect and a restart of the daemon, and goes away only
// when the operator turns the VPN off — which is a choice, not a leak.

// GuardTable is the guard's own table, in the inet family so that IPv6 is
// covered by the same rules.
const GuardTable = Namespace + "_guard"

// GuardRuleset renders the guard for a plan. ok is false when the guard cannot
// be scoped — no LAN device is known — because a guard that cannot tell the
// LAN from the upstream would either guard nothing or refuse everything.
func GuardRuleset(p Plan) (ruleset string, ok bool) {
	if len(p.LANDevices) == 0 {
		return "", false
	}
	var s strings.Builder
	s.WriteString("table inet " + GuardTable + "\n")
	s.WriteString("delete table inet " + GuardTable + "\n")
	s.WriteString("table inet " + GuardTable + " {\n")
	s.WriteString("\tchain forward {\n")
	// Ahead of fw4's own forward chain (priority 0), so an accept there cannot
	// let a leak through, and ahead of the QUIC refusal, which is narrower.
	s.WriteString("\t\ttype filter hook forward priority -30; policy accept;\n")
	s.WriteString("\t\tiifname != { " + quoteList(p.LANDevices) + " } return\n")
	// Replies to connections opened from the other side: a port forward to a
	// LAN host, answered by that host.
	s.WriteString("\t\tct direction reply return\n")
	if p.TunDevice != "" && p.Mode.NeedsTunProcess() {
		// Into the tunnel is where captured traffic is meant to go.
		s.WriteString("\t\toifname \"" + p.TunDevice + "\" return\n")
	}
	if len(p.BypassMACs) > 0 {
		s.WriteString("\t\tether saddr { " + strings.Join(p.BypassMACs, ", ") + " } return\n")
	}
	if bypass := p.AllBypass(); len(bypass) > 0 {
		s.WriteString("\t\tip daddr { " + strings.Join(bypass, ", ") + " } return\n")
	}
	// Link-local, unique-local and multicast IPv6 never leave the site.
	s.WriteString("\t\tip6 daddr { fc00::/7, fe80::/10, ff00::/8 } return\n")
	s.WriteString("\t\tmeta l4proto tcp counter reject with tcp reset\n")
	if p.Mode == model.ModeRedirect {
		// Redirect mode carries TCP and nothing else, by design and by name: its
		// UDP going out directly is what the mode is, not a leak in it. Only
		// IPv6, which no capture mode carries, is refused beyond TCP.
		s.WriteString("\t\tmeta nfproto ipv6 counter reject with icmpx type admin-prohibited\n")
	} else {
		s.WriteString("\t\tcounter reject with icmpx type admin-prohibited\n")
	}
	s.WriteString("\t}\n")
	if p.GuardResolver {
		writeResolverGuard(&s, p)
	}
	s.WriteString("}\n")
	return s.String(), true
}

// writeResolverGuard holds the router's own resolver in.
//
// LAN clients ask dnsmasq, and dnsmasq asks the core — until a reconnect tears
// the DNS steering down for the seconds it takes to put it back, or until the
// first connect after a boot. In those seconds dnsmasq asks the upstream link's
// resolvers directly, and every name a LAN device looks up goes to the ISP in
// the clear. Measured during a reconnect: a burst of queries to the carrier's
// resolvers, none of them from the daemon.
//
// So while the guard is up, dnsmasq — matched by the user it runs as, which is
// what tells its queries from the daemon's own (the daemon resolves the
// server's name itself, as root, and must keep doing so to connect at all) —
// may reach loopback, the tunnel and the local networks, and is refused
// everywhere else. Lookups fail for those seconds instead of leaking, and the
// client asks again.
func writeResolverGuard(s *strings.Builder, p Plan) {
	uid := fmt.Sprintf("%d", p.ResolverUID)
	s.WriteString("\tchain output {\n")
	s.WriteString("\t\ttype filter hook output priority -30; policy accept;\n")
	s.WriteString("\t\tmeta skuid != " + uid + " return\n")
	s.WriteString("\t\toifname \"lo\" return\n")
	if p.TunDevice != "" && p.Mode.NeedsTunProcess() {
		s.WriteString("\t\toifname \"" + p.TunDevice + "\" return\n")
	}
	if bypass := p.AllBypass(); len(bypass) > 0 {
		s.WriteString("\t\tip daddr { " + strings.Join(bypass, ", ") + " } return\n")
	}
	s.WriteString("\t\tip6 daddr { ::1, fc00::/7, fe80::/10, ff00::/8 } return\n")
	s.WriteString("\t\tmeta l4proto tcp counter reject with tcp reset\n")
	s.WriteString("\t\tcounter reject with icmpx type admin-prohibited\n")
	s.WriteString("\t}\n")
}

// ApplyGuard installs or replaces the guard. nftables only: the iptables
// backend serves OpenWrt 21.02 and older, where it is not offered.
func ApplyGuard(p Plan) error {
	ruleset, ok := GuardRuleset(p)
	if !ok {
		return fmt.Errorf("no LAN device is known, so the leak guard cannot tell the LAN from the upstream")
	}
	cmd := exec.Command("nft", "-f", "-")
	cmd.Stdin = strings.NewReader(ruleset)
	if out, err := cmd.CombinedOutput(); err != nil {
		return fmt.Errorf("nft: %s\n--- ruleset ---\n%s", strings.TrimSpace(string(out)), ruleset)
	}
	return nil
}

// RevertGuard removes the guard. Safe when it is not installed.
func RevertGuard() {
	cmd := exec.Command("nft", "-f", "-")
	cmd.Stdin = strings.NewReader("table inet " + GuardTable + "\ndelete table inet " + GuardTable + "\n")
	_ = cmd.Run()
}

// GuardInstalled reports whether the guard's table exists.
func GuardInstalled() bool {
	out, err := runCmdOutput("nft", "list", "tables")
	if err != nil {
		return false
	}
	return strings.Contains(out, "inet "+GuardTable)
}
