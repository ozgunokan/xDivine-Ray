package fw

import (
	"strings"
	"testing"

	"xwrt/internal/model"
)

// The guard refuses what leaves the LAN for the internet other than through
// the tunnel. These pin down what "other than" means in each mode, because a
// guard that is one exception too wide is no guard, and one that is one
// exception too narrow cuts off a device that was meant to go direct.

func guardFor(t *testing.T, m model.Mode) string {
	t.Helper()
	r, ok := GuardRuleset(planFor(m))
	if !ok {
		t.Fatalf("%s: no guard rendered", m)
	}
	return r
}

func TestTheGuardIsValidInEveryMode(t *testing.T) {
	for _, m := range model.Modes() {
		checkRuleset(t, guardFor(t, m))
	}
}

func TestTheGuardIsScopedToTheLAN(t *testing.T) {
	r := guardFor(t, model.ModeMixed)
	if !strings.Contains(r, `iifname != { "br-lan", "br-guest" } return`) {
		t.Errorf("the guard does not start by leaving non-LAN traffic alone:\n%s", r)
	}
	// Ahead of fw4's forward chain at priority 0.
	if !strings.Contains(r, "hook forward priority -30") {
		t.Errorf("the guard does not run before the distribution's forward chain:\n%s", r)
	}
	// Its own table, which the capture rules' teardown cannot take with it.
	if !strings.Contains(r, "table inet "+GuardTable+" {") || GuardTable == Namespace {
		t.Errorf("the guard is not in a table of its own:\n%s", r)
	}
}

// What the operator set to go direct still goes direct.
func TestTheGuardLetsTheBypassesThrough(t *testing.T) {
	r := guardFor(t, model.ModeMixed)
	for _, want := range []string{
		"ether saddr { aa:bb:cc:dd:ee:ff } return",
		"203.0.113.0/24",
		"192.168.0.0/16",
		"ct direction reply return",
	} {
		if !strings.Contains(r, want) {
			t.Errorf("the guard is missing %q:\n%s", want, r)
		}
	}
}

// Into the tunnel is allowed in the modes that have one, and only there.
func TestTheTunnelIsTheWayOut(t *testing.T) {
	for _, m := range []model.Mode{model.ModeMixed, model.ModeTUN} {
		if !strings.Contains(guardFor(t, m), `oifname "xwrt0" return`) {
			t.Errorf("%s: traffic into the tunnel is refused", m)
		}
	}
	for _, m := range []model.Mode{model.ModeTProxy, model.ModeRedirect} {
		if strings.Contains(guardFor(t, m), "oifname") {
			t.Errorf("%s: a mode with no tunnel device lets something out by device", m)
		}
	}
}

// TCP gets a reset, so an app opened during a reconnect reconnects at once and
// this time is captured; everything else — ping above all — is refused, in
// every mode that claims to carry more than TCP.
func TestWhatIsRefused(t *testing.T) {
	for _, m := range model.Modes() {
		r := guardFor(t, m)
		if !strings.Contains(r, "meta l4proto tcp counter reject with tcp reset") {
			t.Errorf("%s: TCP is not reset", m)
		}
		all := strings.Contains(r, "\t\tcounter reject with icmpx type admin-prohibited")
		if all != (m != model.ModeRedirect) {
			t.Errorf("%s: refuses everything else = %v", m, all)
		}
	}
	// Redirect mode carries only TCP by design, so only IPv6 — which no mode
	// carries — is refused beyond it.
	if !strings.Contains(guardFor(t, model.ModeRedirect),
		"meta nfproto ipv6 counter reject with icmpx type admin-prohibited") {
		t.Error("redirect mode lets IPv6 out around the tunnel")
	}
}

// The router's resolver may reach loopback, the tunnel and the local networks
// while the guard is up, and nothing else; the chain is there only when asked.
func TestTheResolverGuard(t *testing.T) {
	p := planFor(model.ModeMixed)
	r, _ := GuardRuleset(p)
	if strings.Contains(r, "chain output") {
		t.Fatal("the resolver was guarded without being asked")
	}
	p.GuardResolver, p.ResolverUID = true, 453
	r, _ = GuardRuleset(p)
	for _, want := range []string{
		"hook output priority -30",
		"meta skuid != 453 return",
		`oifname "lo" return`,
		`oifname "xwrt0" return`,
		"192.168.0.0/16",
	} {
		if !strings.Contains(r[strings.Index(r, "chain output"):], want) {
			t.Errorf("the resolver guard is missing %q:\n%s", want, r)
		}
	}
	checkRuleset(t, r)
}

// With no LAN device known there is nothing to scope it by, and none is made.
func TestNoGuardWithoutALAN(t *testing.T) {
	p := planFor(model.ModeMixed)
	p.LANDevices = nil
	if _, ok := GuardRuleset(p); ok {
		t.Fatal("a guard was rendered with no LAN device to scope it")
	}
}
