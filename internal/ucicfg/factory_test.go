package ucicfg

import (
	"encoding/json"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
)

// A factory reset has to leave the device exactly as a fresh install does, or
// it is a third state nobody has tested: not the configuration someone built,
// and not the one the package ships.
//
// So this loads the file the package really installs, through the same loader
// the daemon uses, and compares it field by field with what a reset writes.
func TestAResetDeviceIsAFreshlyInstalledOne(t *testing.T) {
	shipped, err := os.ReadFile(filepath.Join("..", "..", "package", "xwrt", "files", "etc", "config", "xwrt"))
	if err != nil {
		t.Fatalf("cannot read the shipped configuration: %v", err)
	}
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "xwrt"), shipped, 0o644); err != nil {
		t.Fatal(err)
	}
	t.Setenv("XWRT_CONFDIR", dir)

	fresh, err := NewStore(New()).Load()
	if err != nil {
		t.Fatalf("the shipped file does not load: %v", err)
	}
	reset := Factory()

	a, b := reflect.ValueOf(fresh.Settings), reflect.ValueOf(reset.Settings)
	for i := 0; i < a.NumField(); i++ {
		name := a.Type().Field(i).Name
		if !reflect.DeepEqual(a.Field(i).Interface(), b.Field(i).Interface()) {
			t.Errorf("%s: a fresh install has %#v, a reset writes %#v",
				name, a.Field(i).Interface(), b.Field(i).Interface())
		}
	}
	if len(fresh.Profiles)+len(fresh.Groups)+len(fresh.Rules)+len(fresh.Subscriptions) != 0 {
		t.Errorf("the shipped file carries servers, groups, rules or subscriptions")
	}
}

// The lists are empty, not absent. A JSON null where the interface expects a
// list is how an empty page turns into a page that does not load.
func TestAResetHasEmptyListsNotMissingOnes(t *testing.T) {
	b, _ := json.Marshal(Factory())
	var m map[string]any
	json.Unmarshal(b, &m)
	for _, k := range []string{"profiles", "groups", "rules", "subscriptions"} {
		v, ok := m[k].([]any)
		if !ok || len(v) != 0 {
			t.Errorf("%s is %#v, want an empty list", k, m[k])
		}
	}
}

// And it survives being written and read back, which is what actually happens
// to it on a device.
func TestAResetRoundTrips(t *testing.T) {
	t.Setenv("XWRT_CONFDIR", t.TempDir())
	s := NewStore(New())
	if err := s.Save(Factory()); err != nil {
		t.Fatal(err)
	}
	got, err := s.Load()
	if err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(got.Settings, Factory().Settings) {
		t.Errorf("a reset does not read back as itself:\n got  %+v\n want %+v", got.Settings, Factory().Settings)
	}
	// Every option the store writes is one it knows how to read. Four were
	// not on the list, so every start of every device logged block_quic,
	// sync_time, update_check and update_repo as typos that were ignored —
	// settings that were in fact being read, and four false warnings in front
	// of whatever was really wrong.
	if len(got.Warnings) != 0 {
		t.Errorf("the store's own file reads back with warnings: %v", got.Warnings)
	}
}

// wan_restart is off unless someone turns it on, and once on it stays on: an
// operator who allowed the daemon to restart a dead line and then finds the
// setting gone after the next save has been told one thing and given another.
func TestWanRestartIsKept(t *testing.T) {
	t.Setenv("XWRT_CONFDIR", t.TempDir())
	if Factory().Settings.WANRestart {
		t.Fatal("wan_restart is on by default")
	}
	s := NewStore(New())
	for _, want := range []bool{true, false} {
		d := Factory()
		d.Settings.WANRestart = want
		if err := s.Save(d); err != nil {
			t.Fatal(err)
		}
		got, err := s.Load()
		if err != nil {
			t.Fatal(err)
		}
		if got.Settings.WANRestart != want {
			t.Errorf("wan_restart saved as %v reads back as %v", want, got.Settings.WANRestart)
		}
	}
}

// kill_switch is on by default and an operator's "off" survives a save.
func TestKillSwitchIsKept(t *testing.T) {
	t.Setenv("XWRT_CONFDIR", t.TempDir())
	if !Factory().Settings.KillSwitch {
		t.Fatal("kill_switch is off by default")
	}
	s := NewStore(New())
	for _, want := range []bool{false, true} {
		d := Factory()
		d.Settings.KillSwitch = want
		if err := s.Save(d); err != nil {
			t.Fatal(err)
		}
		got, err := s.Load()
		if err != nil {
			t.Fatal(err)
		}
		if got.Settings.KillSwitch != want {
			t.Errorf("kill_switch saved as %v reads back as %v", want, got.Settings.KillSwitch)
		}
	}
}

// A configuration kept across an upgrade still says dns '1.1.1.1', the old
// default. It is read as DNS over HTTPS; one that asks for TCP explicitly, or
// names some other server, is read exactly as written.
func TestTheOldDefaultResolverIsUpgraded(t *testing.T) {
	dir := t.TempDir()
	t.Setenv("XWRT_CONFDIR", dir)
	for in, want := range map[string]string{
		"1.1.1.1":                      "https://1.1.1.1/dns-query",
		"tcp://1.1.1.1":                "tcp://1.1.1.1",
		"8.8.8.8":                      "8.8.8.8",
		"https://dns.google/dns-query": "https://dns.google/dns-query",
	} {
		conf := "config xwrt 'main'\n\toption dns '" + in + "'\n"
		if err := os.WriteFile(filepath.Join(dir, "xwrt"), []byte(conf), 0o644); err != nil {
			t.Fatal(err)
		}
		got, err := NewStore(New()).Load()
		if err != nil {
			t.Fatal(err)
		}
		if got.Settings.DNS != want {
			t.Errorf("dns %q loads as %q, want %q", in, got.Settings.DNS, want)
		}
	}
}

// dns_port 53 is what someone types while trying to fix DNS, and it is the one
// value that stops the tunnel coming up at all: dnsmasq holds that port. It is
// replaced, and the replacement is said out loud.
func TestDNSPort53IsReplacedAndNamed(t *testing.T) {
	dir := t.TempDir()
	t.Setenv("XWRT_CONFDIR", dir)
	conf := "config xwrt 'main'\n\toption dns_port '53'\n\toption mode 'tproxy'\n"
	if err := os.WriteFile(filepath.Join(dir, "xwrt"), []byte(conf), 0o644); err != nil {
		t.Fatal(err)
	}
	got, err := NewStore(New()).Load()
	if err != nil {
		t.Fatal(err)
	}
	if got.Settings.DNSPort == 53 {
		t.Fatal("dns_port 53 was kept; the core cannot start on it")
	}
	if got.Settings.DNSPort != Factory().Settings.DNSPort {
		t.Errorf("dns_port became %d, want the default", got.Settings.DNSPort)
	}
	named := false
	for _, w := range got.Warnings {
		if strings.Contains(w, "dns_port 53") {
			named = true
		}
	}
	if !named {
		t.Errorf("the change was made silently: %v", got.Warnings)
	}
	// And only that one is touched: any other port is the operator's business.
	conf = "config xwrt 'main'\n\toption dns_port '5300'\n"
	os.WriteFile(filepath.Join(dir, "xwrt"), []byte(conf), 0o644)
	got, _ = NewStore(New()).Load()
	if got.Settings.DNSPort != 5300 || len(got.Warnings) != 0 {
		t.Errorf("an ordinary port was changed or warned about: %d %v",
			got.Settings.DNSPort, got.Warnings)
	}
}
