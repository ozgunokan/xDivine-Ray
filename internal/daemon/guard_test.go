package daemon

import (
	"os"
	"strings"
	"testing"

	"xwrt/internal/fw"
	"xwrt/internal/model"
	"xwrt/internal/netenv"
	"xwrt/internal/ucicfg"
)

// No test in this package may touch the firewall of the machine running it.
// The guard's seams are replaced for every test here by a fake that only
// remembers whether it is up; the tests below that want to see it read that.
var fakeGuard struct {
	up      bool
	applied int
	last    fw.Plan
}

func TestMain(m *testing.M) {
	applyGuard = func(p fw.Plan) error {
		fakeGuard.up = true
		fakeGuard.applied++
		fakeGuard.last = p
		return nil
	}
	revertGuard = func() { fakeGuard.up = false }
	guardThere = func() bool { return fakeGuard.up }
	guardSupported = func(*netenv.Env) bool { return true }
	resolverUID = func() (int, bool) { return 453, true }
	// Nor may a test leave a retry loop dialling after it returns: the loop's
	// start is counted (Engine.retryStarts) and its body tested directly.
	spawnRetry = func(func()) {}
	// Nor write /etc, nor ask a modem; and line notes are written at once, so
	// a test can read them back.
	dir, err := os.MkdirTemp("", "xwrt-daemon-test")
	if err != nil {
		panic(err)
	}
	LineLogPath = dir + "/line.log"
	noteLineAsync = func(f func()) { f() }
	lineSignal = func(string) string { return "" }
	code := m.Run()
	os.RemoveAll(dir)
	os.Exit(code)
}

// The router's resolver is held in with the rest, in the DNS mode where it is
// the path LAN lookups take, and not in the others.
func TestTheResolverIsGuardedInDnsmasqModeOnly(t *testing.T) {
	for mode, want := range map[model.DNSMode]bool{
		model.DNSDnsmasq: true, model.DNSRedirect: false, model.DNSOff: false,
	} {
		e, _ := guardEngine(t, func(s *model.Settings) { s.Enabled = true; s.DNSMode = mode })
		_ = e.Connect("p1")
		if fakeGuard.last.GuardResolver != want || (want && fakeGuard.last.ResolverUID != 453) {
			t.Errorf("dns mode %s: resolver guarded=%v uid=%d", mode,
				fakeGuard.last.GuardResolver, fakeGuard.last.ResolverUID)
		}
	}
}

func TestTheResolversUserIsReadFromPasswd(t *testing.T) {
	const passwd = "root:x:0:0:root:/root:/bin/ash\n" +
		"ntp:x:123:123:ntp:/var/run/ntp:/bin/false\n" +
		"dnsmasq:x:453:453:dnsmasq:/var/run/dnsmasq:/bin/false\n"
	if uid, ok := uidOf(passwd, "dnsmasq"); !ok || uid != 453 {
		t.Errorf("got %d, %v", uid, ok)
	}
	// Running as root, it is not held in: that would take the daemon's own
	// lookups with it.
	if _, ok := uidOf("dnsmasq:x:0:0::/:/bin/false\n", "dnsmasq"); ok {
		t.Error("a dnsmasq running as root would be guarded, and the daemon with it")
	}
	if _, ok := uidOf("root:x:0:0::/:/bin/ash\n", "dnsmasq"); ok {
		t.Error("a user that does not exist was found")
	}
}

func resetFakeGuard() { fakeGuard.up, fakeGuard.applied, fakeGuard.last = false, 0, fw.Plan{} }

// guardEngine is an engine with one profile that cannot connect: its core
// binary does not exist, so every connect fails after the guard has gone up —
// which is the order a real failure happens in.
func guardEngine(t *testing.T, mutate func(*model.Settings)) (*Engine, *ucicfg.Store) {
	t.Helper()
	resetFakeGuard()
	t.Setenv("XWRT_CONFDIR", t.TempDir())
	s := model.Defaults()
	s.XrayBin = "/nonexistent/xray"
	s.Active = "p1"
	s.ActiveKind = model.TargetProfile
	// Named, because a connect detects the network afresh and this machine's
	// own interfaces are not a router's.
	s.LANDevice = "br-lan"
	if mutate != nil {
		mutate(&s)
	}
	store := ucicfg.NewStore(ucicfg.New())
	p := pinnedProfile("192.0.2.1", 443, "")
	if err := store.Save(&ucicfg.Data{Settings: s, Profiles: []model.Profile{*p}}); err != nil {
		t.Fatal(err)
	}
	log := NewLogRing(500)
	t.Cleanup(log.Close)
	e := New(store, ucicfg.New(), log)
	e.env = &netenv.Env{LANDevices: []string{"br-lan"}, Firewall: netenv.FirewallNFT}
	return e, store
}

func TestTheGuardIsOnByDefault(t *testing.T) {
	if !model.Defaults().KillSwitch {
		t.Fatal("kill_switch is off by default")
	}
}

// A first attempt from "off" that fails leaves the LAN as it was: trying out a
// server that does not work must not cut everybody off.
func TestAFailedFirstConnectLiftsTheGuard(t *testing.T) {
	e, _ := guardEngine(t, nil)
	if err := e.Connect("p1"); err == nil {
		t.Fatal("setup: the connect was meant to fail")
	}
	if fakeGuard.applied == 0 {
		t.Fatal("the guard was never raised during the attempt")
	}
	if fakeGuard.up || e.Status().LeakGuard {
		t.Fatal("a failed connect from off left the LAN cut off")
	}
}

// But with the VPN on — a reconnect, a rebuild after the line changed, the
// retry loop at boot — a failure keeps the guard up. That is the kill switch.
func TestAFailedReconnectKeepsTheGuard(t *testing.T) {
	e, _ := guardEngine(t, func(s *model.Settings) { s.Enabled = true })
	if err := e.Connect("p1"); err == nil {
		t.Fatal("setup: the connect was meant to fail")
	}
	if !fakeGuard.up {
		t.Fatal("the VPN is on and not connected, and the LAN is not guarded")
	}
	st := e.Status()
	if !st.LeakGuard || st.Connected {
		t.Fatalf("status says leak_guard=%v connected=%v", st.LeakGuard, st.Connected)
	}
	// The guard is scoped to the LAN and knows the tunnel it lets through.
	if strings.Join(fakeGuard.last.LANDevices, ",") != "br-lan" || fakeGuard.last.TunDevice == "" {
		t.Errorf("the guard was raised with %+v", fakeGuard.last)
	}

	// Disconnect is the way out, and it works when nothing is connected.
	if err := e.Disconnect(); err != nil {
		t.Fatal(err)
	}
	if fakeGuard.up || e.Status().LeakGuard {
		t.Fatal("Disconnect did not lift the guard")
	}
}

func TestWithTheKillSwitchOffThereIsNoGuard(t *testing.T) {
	e, _ := guardEngine(t, func(s *model.Settings) { s.Enabled = true; s.KillSwitch = false })
	_ = e.Connect("p1")
	if fakeGuard.applied != 0 || fakeGuard.up {
		t.Fatal("the guard went up with kill_switch off")
	}
}

// Turning kill_switch off while the guard is holding lifts it on the reload
// that saving the setting causes.
func TestTurningTheKillSwitchOffLiftsAHeldGuard(t *testing.T) {
	e, store := guardEngine(t, func(s *model.Settings) { s.Enabled = true })
	_ = e.Connect("p1")
	if !fakeGuard.up {
		t.Fatal("setup: the guard should be holding")
	}
	if _, err := store.Update(func(d *ucicfg.Data) error { d.Settings.KillSwitch = false; return nil }); err != nil {
		t.Fatal(err)
	}
	_ = e.Reload()
	if fakeGuard.up {
		t.Fatal("kill_switch was turned off and the LAN is still cut off")
	}
}

// A stop that will be followed by a reconnect keeps it, so a restart or an
// upgrade leaks nothing; a stop that will not, lifts it.
func TestStoppingKeepsTheGuardOnlyIfItWillReconnect(t *testing.T) {
	for _, auto := range []bool{true, false} {
		e, _ := guardEngine(t, func(s *model.Settings) { s.Enabled = true; s.AutoConnect = auto })
		_ = e.Connect("p1")
		e.Close()
		if fakeGuard.up != auto {
			t.Errorf("auto_connect=%v: after stopping, guard up=%v", auto, fakeGuard.up)
		}
	}
}

// At start, the guard goes up before anything else when a reconnect is
// coming, and a guard left from a run that will not reconnect is removed.
func TestStartingRaisesOrClearsTheGuard(t *testing.T) {
	e, _ := guardEngine(t, nil) // auto_connect on, a target selected
	e.ClearStaleState()
	if !fakeGuard.up {
		t.Fatal("a start that will reconnect did not raise the guard")
	}

	e, _ = guardEngine(t, func(s *model.Settings) { s.AutoConnect = false })
	fakeGuard.up = true // left by the previous run
	e.ClearStaleState()
	if fakeGuard.up {
		t.Fatal("a guard left behind was kept by a start that will not connect")
	}
}

// A firewall reload that took the guard with it puts it back, connected or not.
func TestAFlushedGuardIsReapplied(t *testing.T) {
	e, _ := guardEngine(t, func(s *model.Settings) { s.Enabled = true })
	_ = e.Connect("p1")
	// A reload that left it alone changes nothing: no rewrite on every
	// firewall event.
	n := fakeGuard.applied
	_ = e.ReapplyFirewall()
	if fakeGuard.applied != n {
		t.Fatal("a guard that was still there was rewritten")
	}
	fakeGuard.up = false // flushed
	_ = e.ReapplyFirewall()
	if !fakeGuard.up || fakeGuard.applied != n+1 {
		t.Fatal("the guard was not reapplied after a flush")
	}
}

// A device without nftables gets no guard, and nothing claims it has one.
func TestNoGuardWithoutNFTables(t *testing.T) {
	e, _ := guardEngine(t, func(s *model.Settings) { s.Enabled = true })
	old := guardSupported
	guardSupported = func(*netenv.Env) bool { return false }
	t.Cleanup(func() { guardSupported = old })
	_ = e.Connect("p1")
	if fakeGuard.applied != 0 || e.Status().LeakGuard {
		t.Fatal("a guard was claimed on a device that cannot have one")
	}
}
