package mode

import (
	"errors"
	"os"
	"testing"
)

// files answers reads from a fixed set and fails the test on anything else, so
// a parser that opens a file it had no business opening is caught at the read.
func files(t *testing.T, m map[string]string) func(string) ([]byte, error) {
	return func(path string) ([]byte, error) {
		v, ok := m[path]
		if !ok {
			t.Errorf("read %s, which nothing named", path)
			return nil, os.ErrNotExist
		}
		return []byte(v), nil
	}
}

// What OpenWrt 23.05 and later actually run: the conf-dir is not on the command
// line at all, it is a line in the file -C names. Reading only the command line
// found nothing here, and the daemon fell back to committing noresolv to flash.
func TestConfDirIsReadFromTheFileTheCommandLineNames(t *testing.T) {
	args := []string{"/usr/sbin/dnsmasq", "-C", "/var/etc/dnsmasq.conf.cfg01411c",
		"-k", "-x", "/var/run/dnsmasq/dnsmasq.cfg01411c.pid"}
	read := files(t, map[string]string{
		"/var/etc/dnsmasq.conf.cfg01411c": "# auto-generated config file from /etc/config/dhcp\n" +
			"conf-file=/etc/dnsmasq.conf\n" +
			"domain-needed\n" +
			"local=/lan/\n" +
			"  conf-dir=/tmp/dnsmasq.cfg01411c.d\n" +
			"no-resolv\n",
	})

	dir, ok := confDirFromCmdline(args, read)
	if !ok || dir != "/tmp/dnsmasq.cfg01411c.d" {
		t.Fatalf("got %q, %v; want the conf-dir written in the -C file", dir, ok)
	}
}

// The spellings dnsmasq accepts for the two options, each of which has to be
// understood or the device falls back to editing flash.
func TestConfDirSpellings(t *testing.T) {
	conf := map[string]string{"/etc/x.conf": "conf-dir=/tmp/from-file,*.conf\n"}
	cases := []struct {
		name string
		args []string
		want string
	}{
		{"long with =, filter dropped", []string{"dnsmasq", "--conf-dir=/tmp/dnsmasq.d/cfg01411c,*"}, "/tmp/dnsmasq.d/cfg01411c"},
		{"long, separate", []string{"dnsmasq", "--conf-dir", "/tmp/a"}, "/tmp/a"},
		{"short, separate", []string{"dnsmasq", "-7", "/tmp/b"}, "/tmp/b"},
		{"short, joined", []string{"dnsmasq", "-7/tmp/c"}, "/tmp/c"},
		{"-C joined", []string{"dnsmasq", "-C/etc/x.conf"}, "/tmp/from-file"},
		{"--conf-file=", []string{"dnsmasq", "--conf-file=/etc/x.conf"}, "/tmp/from-file"},
		{"--conf-file, separate", []string{"dnsmasq", "--conf-file", "/etc/x.conf"}, "/tmp/from-file"},
	}
	for _, c := range cases {
		dir, ok := confDirFromCmdline(c.args, files(t, conf))
		if !ok || dir != c.want {
			t.Errorf("%s: got %q, %v; want %q", c.name, dir, ok, c.want)
		}
	}
}

// The command line is what dnsmasq obeys first, so it wins over the file —
// and the file is then never read.
func TestCommandLineConfDirWinsOverTheFile(t *testing.T) {
	args := []string{"dnsmasq", "-C", "/etc/x.conf", "--conf-dir=/tmp/cmdline"}
	read := func(string) ([]byte, error) {
		return []byte("conf-dir=/tmp/file\n"), nil
	}
	if dir, _ := confDirFromCmdline(args, read); dir != "/tmp/cmdline" {
		t.Fatalf("got %q; the command line should win", dir)
	}
}

// procd starts dnsmasq inside ujail, and the jail's own process carries a -C of
// its own: the capabilities file. That process is not dnsmasq and nothing it
// names may be read as dnsmasq's configuration.
func TestTheJailAroundDnsmasqIsNotDnsmasq(t *testing.T) {
	args := []string{"/sbin/ujail", "-t", "5", "-n", "dnsmasq",
		"-C", "/etc/capabilities/dnsmasq.json", "-r", "/tmp/dnsmasq.cfg01411c.d",
		"--", "/usr/sbin/dnsmasq", "-C", "/var/etc/dnsmasq.conf.cfg01411c"}
	if dir, ok := confDirFromCmdline(args, files(t, nil)); ok {
		t.Fatalf("found %q in the jail's arguments", dir)
	}
}

// A file with no conf-dir, or one that cannot be read, is no answer — which
// sends the caller on to its other ways of finding one rather than to a
// directory nobody reads.
func TestNoConfDirAnywhereIsNoAnswer(t *testing.T) {
	args := []string{"dnsmasq", "-C", "/etc/a.conf", "-C", "/etc/missing.conf"}
	read := func(p string) ([]byte, error) {
		if p == "/etc/a.conf" {
			return []byte("domain-needed\nconf-file=/etc/b.conf\n"), nil
		}
		return nil, errors.New("no such file")
	}
	if dir, ok := confDirFromCmdline(args, read); ok {
		t.Fatalf("found %q where there is none", dir)
	}
}
