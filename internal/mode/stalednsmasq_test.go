package mode

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"xwrt/internal/model"
)

// The dnsmasq entry nobody recorded.
//
// When this daemon points dnsmasq at the core it writes a state file first, so
// it can put the configuration back exactly as it found it. Revert reads that
// file, and with no file it used to conclude there was nothing of its doing
// and leave the configuration alone.
//
// A device arrived in the state that makes that wrong. It was restored from a
// backup whose dhcp configuration already carried `server=127.0.0.1#15353` and
// `noresolv` — the settings, without the state file that explains them. It
// came up with every lookup on the box going to a core that had not started.
// Nothing could resolve anything, including the name of the server the tunnel
// needed, so the tunnel could not start and clear it. The loop had no way out
// from inside, and the whole LAN had no DNS until somebody logged in over SSH.
//
// So an entry naming this daemon's own port is removed whether or not a state
// file explains it. It is either ours, or it is somebody pointing their
// network's DNS at a port we are about to bind — and neither is a reason to
// leave it there while nothing is listening.

type fakeUCIState struct {
	servers   []string
	noresolv  string
	hasNR     bool
	ran       [][]string
	committed bool
}

func (f *fakeUCIState) install(t *testing.T) {
	t.Helper()
	oldRun, oldOut := run, output
	t.Cleanup(func() { run, output = oldRun, oldOut })

	output = func(name string, args ...string) (string, error) {
		if name != "uci" {
			return "", os.ErrNotExist
		}
		switch args[len(args)-1] {
		case "dhcp.@dnsmasq[0].server":
			if len(f.servers) == 0 {
				return "", os.ErrNotExist
			}
			return strings.Join(f.servers, " ") + "\n", nil
		case "dhcp.@dnsmasq[0].noresolv":
			if !f.hasNR {
				return "", os.ErrNotExist
			}
			return f.noresolv + "\n", nil
		}
		return "", os.ErrNotExist
	}
	run = func(name string, args ...string) error {
		if name != "uci" {
			return nil
		}
		f.ran = append(f.ran, args)
		switch {
		case len(args) >= 2 && args[0] == "del_list":
			val := strings.TrimPrefix(args[1], "dhcp.@dnsmasq[0].server=")
			keep := f.servers[:0:0]
			for _, s := range f.servers {
				if s != val {
					keep = append(keep, s)
				}
			}
			f.servers = keep
		case args[len(args)-1] == "dhcp.@dnsmasq[0].noresolv" && contains(args, "delete"):
			f.hasNR = false
		case args[0] == "commit":
			f.committed = true
		}
		return nil
	}
}

func contains(ss []string, want string) bool {
	for _, s := range ss {
		if s == want {
			return true
		}
	}
	return false
}

// staleDNS builds a DNS manager whose state file does not exist, which is the
// whole point: it is the "somebody else left this" path.
func staleDNS(t *testing.T) *DNS {
	t.Helper()
	s := model.Defaults()
	s.DNSPort = 15353
	d := NewDNS(&s)
	// Point the state file somewhere empty so the real one, if this ever runs
	// on a device, is neither read nor removed.
	d.dir = t.TempDir()
	return d
}

func TestAStaleEntryForOurPortIsRemoved(t *testing.T) {
	f := &fakeUCIState{servers: []string{"127.0.0.1#15353"}, noresolv: "1", hasNR: true}
	f.install(t)

	changed, err := staleDNS(t).revertUCI()
	if err != nil {
		t.Fatal(err)
	}
	if !changed {
		t.Fatal("the stale entry was left in place and the caller was told " +
			"nothing had to be done")
	}
	if len(f.servers) != 0 {
		t.Fatalf("the entry is still there: %v", f.servers)
	}
	if f.hasNR {
		t.Fatal("noresolv was left on with no upstream at all, which is the outage")
	}
	if !f.committed {
		t.Fatal("the change was never committed, so it does not survive a restart")
	}
}

// Only our own port. An operator's own upstreams are not this daemon's to
// remove, and removing one would be a worse outage than the one being fixed.
func TestSomebodyElsesResolversAreLeftAlone(t *testing.T) {
	f := &fakeUCIState{servers: []string{"1.1.1.1", "9.9.9.9"}, noresolv: "1", hasNR: true}
	f.install(t)

	changed, err := staleDNS(t).revertUCI()
	if err != nil {
		t.Fatal(err)
	}
	if changed {
		t.Fatal("a configuration with none of our entries was reported as changed")
	}
	if len(f.servers) != 2 {
		t.Fatalf("somebody else's resolvers were touched: %v", f.servers)
	}
	if !f.hasNR {
		t.Fatal("noresolv was cleared on a configuration this daemon never edited")
	}
	if len(f.ran) != 0 {
		t.Fatalf("uci was written to for nothing: %v", f.ran)
	}
}

// With another upstream still configured, noresolv is left exactly as it was:
// there is something to ask, so nothing is broken, and without a state file
// there is no record of what it should be set back to.
func TestNoresolvIsKeptWhenAnotherUpstreamRemains(t *testing.T) {
	f := &fakeUCIState{servers: []string{"127.0.0.1#15353", "1.1.1.1"},
		noresolv: "1", hasNR: true}
	f.install(t)

	if _, err := staleDNS(t).revertUCI(); err != nil {
		t.Fatal(err)
	}
	if len(f.servers) != 1 || f.servers[0] != "1.1.1.1" {
		t.Fatalf("the wrong entry was removed: %v", f.servers)
	}
	if !f.hasNR {
		t.Fatal("noresolv was cleared although another upstream remained")
	}
}

// The port is read from the settings, not assumed. A device configured to run
// the core's resolver somewhere else must have *its* entry recognised.
func TestTheEntryIsMatchedOnTheConfiguredPort(t *testing.T) {
	f := &fakeUCIState{servers: []string{"127.0.0.1#5353"}}
	f.install(t)

	s := model.Defaults()
	s.DNSPort = 5353
	d := NewDNS(&s)
	d.dir = t.TempDir()

	changed, err := d.revertUCI()
	if err != nil {
		t.Fatal(err)
	}
	if !changed || len(f.servers) != 0 {
		t.Fatalf("an entry on the configured port was not recognised: %v", f.servers)
	}
}

// And when this daemon *did* make the edit, the state file still decides —
// the new path must not take over the recorded one, which is the only one
// that can put noresolv back to what it was.
func TestARecordedEditStillUsesItsStateFile(t *testing.T) {
	f := &fakeUCIState{servers: []string{"127.0.0.1#15353"}, noresolv: "1", hasNR: true}
	f.install(t)

	dir := t.TempDir()
	state := filepath.Join(dir, "state")
	if err := os.WriteFile(state, []byte("noresolv=0\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	old := uciStateFile
	uciStateFile = state
	t.Cleanup(func() { uciStateFile = old })

	if _, err := staleDNS(t).revertUCI(); err != nil {
		t.Fatal(err)
	}
	// Put back to what was recorded, rather than deleted.
	if !contains(flatten(f.ran), "dhcp.@dnsmasq[0].noresolv=0") {
		t.Fatalf("the recorded value was not restored: %v", f.ran)
	}
}

func flatten(in [][]string) []string {
	var out []string
	for _, a := range in {
		out = append(out, a...)
	}
	return out
}

// The loop a killed run leaves behind. Our own noresolv=1 stayed in flash, the
// next connect recorded it as the operator's value, and from then on every
// disconnect restored it with nothing left to ask — dnsmasq with no upstream
// whenever the tunnel was down. Seen on a real router: "noresolv=1" in the
// state file and "no upstream servers configured" in the log after every stop.
func TestARecordedNoresolvIsNotRestoredOverNothing(t *testing.T) {
	f := &fakeUCIState{servers: []string{"127.0.0.1#15353"}, noresolv: "1", hasNR: true}
	f.install(t)
	recordedState(t, "noresolv=1\n")

	if _, err := staleDNS(t).revertUCI(); err != nil {
		t.Fatal(err)
	}
	if len(f.servers) != 0 {
		t.Fatalf("our entry is still there: %v", f.servers)
	}
	if f.hasNR || contains(flatten(f.ran), "dhcp.@dnsmasq[0].noresolv=1") {
		t.Fatalf("noresolv=1 was put back with no upstream left: %v", f.ran)
	}
}

// The same record with an upstream of the operator's still there is a real
// preference — dnsmasq has something to ask — and it is restored as recorded.
func TestARecordedNoresolvIsRestoredWhenAnUpstreamRemains(t *testing.T) {
	f := &fakeUCIState{servers: []string{"127.0.0.1#15353", "9.9.9.9"},
		noresolv: "1", hasNR: true}
	f.install(t)
	recordedState(t, "noresolv=1\n")

	if _, err := staleDNS(t).revertUCI(); err != nil {
		t.Fatal(err)
	}
	if !contains(flatten(f.ran), "dhcp.@dnsmasq[0].noresolv=1") {
		t.Fatalf("the operator's noresolv was not restored: %v", f.ran)
	}
}

func recordedState(t *testing.T, content string) {
	t.Helper()
	state := filepath.Join(t.TempDir(), "state")
	if err := os.WriteFile(state, []byte(content), 0o600); err != nil {
		t.Fatal(err)
	}
	old := uciStateFile
	uciStateFile = state
	t.Cleanup(func() { uciStateFile = old })
}

// --- dnsmasq left with nothing to ask ------------------------------------------
//
// Up to 1.0.30 a stop that did not finish could leave our noresolv=1 in flash
// with no server line, and from then on every disconnect left the LAN unable
// to resolve anything. A DivineWRT router was found in exactly that state:
// dnsmasq logging "no upstream servers configured" and answering REFUSED.

// noUpstreamProbe makes the local resolver answer as dnsmasq with no upstream
// does, and counts how often it was asked.
func noUpstreamProbe(t *testing.T, reply error) *int {
	t.Helper()
	old := probeLocal
	t.Cleanup(func() { probeLocal = old })
	asked := 0
	probeLocal = func() error { asked++; return reply }
	return &asked
}

func TestANoresolvThatLeavesNothingToAskIsCleared(t *testing.T) {
	f := &fakeUCIState{noresolv: "1", hasNR: true}
	f.install(t)
	noUpstreamProbe(t, answered{rcodeRefused})

	d := staleDNS(t)
	if err := d.Revert(); err != nil {
		t.Fatal(err)
	}
	if f.hasNR {
		t.Fatal("noresolv was left set on a dnsmasq that refuses every question")
	}
	if !f.committed {
		t.Fatal("the repair was not committed, so a reboot brings the outage back")
	}
	if !d.RepairedNoUpstream {
		t.Fatal("a setting on the device was changed without the caller being told")
	}
}

// The proof has three parts and each one alone is not enough.
func TestNoresolvIsLeftAloneWithoutAllTheProof(t *testing.T) {
	cases := []struct {
		name  string
		state fakeUCIState
		reply error
	}{
		// The operator names upstreams another way and dnsmasq answers.
		{"dnsmasq answers", fakeUCIState{noresolv: "1", hasNR: true}, nil},
		// A failure that is not "I have nobody to ask".
		{"dnsmasq fails otherwise", fakeUCIState{noresolv: "1", hasNR: true}, errUnresolving},
		{"dnsmasq answers NOTIMP", fakeUCIState{noresolv: "1", hasNR: true}, answered{4}},
		// An upstream is configured; noresolv is then a real preference.
		{"a server is configured", fakeUCIState{servers: []string{"9.9.9.9"}, noresolv: "1", hasNR: true}, answered{rcodeRefused}},
		// noresolv is off already.
		{"noresolv off", fakeUCIState{noresolv: "0", hasNR: true}, answered{rcodeRefused}},
		{"noresolv unset", fakeUCIState{}, answered{rcodeRefused}},
	}
	for _, c := range cases {
		f := c.state
		f.install(t)
		noUpstreamProbe(t, c.reply)

		d := staleDNS(t)
		if err := d.Revert(); err != nil {
			t.Fatalf("%s: %v", c.name, err)
		}
		if d.RepairedNoUpstream || f.committed {
			t.Errorf("%s: the configuration was changed: %v", c.name, f.ran)
		}
	}
}

// dnsmasq is only asked once the configuration already looks broken: a healthy
// device pays two uci reads, not a query.
func TestAHealthyDeviceIsNotProbed(t *testing.T) {
	f := &fakeUCIState{servers: []string{"9.9.9.9"}}
	f.install(t)
	asked := noUpstreamProbe(t, nil)

	if err := staleDNS(t).Revert(); err != nil {
		t.Fatal(err)
	}
	if *asked != 0 {
		t.Fatalf("dnsmasq was queried %d time(s) on a device with nothing wrong", *asked)
	}
}
