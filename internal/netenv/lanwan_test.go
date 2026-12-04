package netenv

import (
	"strings"
	"testing"
)

// The upstream device must never appear as a LAN device.
//
// It did, on an LTE router using QMAP — the arrangement where a QMI modem
// carries several sessions over one USB endpoint and the data interface is
// l3_device qmimux0, under a UCI name that looks nothing like "wan". ubus
// listed it as up and addressed, nothing recognised it as upstream by name,
// and it was filed as a client network. The result was reported by its owner:
//
//	lan_devices: ["br-lan", "qmimux0"]
//	wan_device:  "qmimux0"
//
// with the carrier's own address range added to the LAN ranges. Both halves
// are damaging. Capture rules are built for the LAN devices, so they were
// installed on the upstream interface; and the bypass list is built from the
// LAN ranges, so the addresses the tunnel itself has to reach were in the list
// of addresses never to capture.
//
// The fix cannot be another name to recognise, because the name is the part
// that varies. It is the device: whatever ends up being upstream is removed
// from the LAN side afterwards, so it does not matter which pass decided it —
// ubus, the routing table, or an operator's override.

func TestTheUpstreamDeviceIsNotALANDevice(t *testing.T) {
	e := &Env{
		LANDevices: []string{"br-lan", "qmimux0"},
		WANDevice:  "qmimux0",
	}
	e.dropWANFromLAN()

	if got := strings.Join(e.LANDevices, ","); got != "br-lan" {
		t.Fatalf("lan_devices is %q; the upstream device is still in it", got)
	}
}

func TestWithNoUpstreamNothingIsDropped(t *testing.T) {
	// Detection can fail to name an upstream at all. Dropping everything, or
	// dropping by guesswork, would be worse than leaving the lists alone.
	e := &Env{LANDevices: []string{"br-lan", "eth1"}}
	e.dropWANFromLAN()

	if len(e.LANDevices) != 2 {
		t.Fatalf("lan_devices became %v with no upstream known", e.LANDevices)
	}
}

func TestAnUpstreamThatIsNotInTheListChangesNothing(t *testing.T) {
	e := &Env{LANDevices: []string{"br-lan"}, WANDevice: "eth0"}
	e.dropWANFromLAN()

	if len(e.LANDevices) != 1 || e.LANDevices[0] != "br-lan" {
		t.Fatalf("lan_devices became %v", e.LANDevices)
	}
}

// Only the upstream device's own ranges are dropped. A LAN can legitimately
// be addressed out of anything, including ranges that look like a carrier's,
// and deciding by address rather than by device would quietly unmanage
// somebody's network.
func TestOnlyTheUpstreamsOwnRangesAreDropped(t *testing.T) {
	e := &Env{
		LANDevices: []string{"br-lan", "qmimux0"},
		LANCIDRs:   []string{"192.168.1.0/24", "10.24.23.224/27"},
		WANDevice:  "qmimux0",
	}
	// deviceCIDRs reads the kernel and will find nothing for a device that
	// does not exist here, so the ranges are left alone — which is the
	// conservative half of the rule and worth pinning down on its own.
	e.dropWANFromLAN()

	if len(e.LANCIDRs) != 2 {
		t.Fatalf("ranges were dropped without the device being there to own "+
			"them: %v", e.LANCIDRs)
	}
}

// QMAP and rmnet devices are recognised as upstream by name as well, which is
// what lets their resolvers be collected before the routing table has been
// read. The device rule above is what makes it correct; this only makes it
// early.
func TestQMAPDevicesLookLikeUpstream(t *testing.T) {
	for _, name := range []string{"qmimux0", "qmimux1", "rmnet_data0"} {
		if !isWANName(name) {
			t.Errorf("%s is not recognised as an upstream name", name)
		}
	}
	for _, name := range []string{"lan", "br-lan", "guest", "iot"} {
		if isWANName(name) {
			t.Errorf("%s is being treated as an upstream name", name)
		}
	}
}

// The real shape of the fault, read the way the device reports it.
//
// This is the MF297D's own ubus dump, trimmed: an LTE data interface whose
// UCI name says nothing about being upstream, whose l3_device is qmimux0, and
// which carries the default route. Nothing in the first pass recognises it,
// so it was filed as a client network alongside br-lan.
//
// Parsing and classification are exercised together on purpose. Testing the
// filter alone leaves the part that actually broke — whether anything calls
// it, and whether it is called late enough — uncovered, and that is precisely
// the part that was missing.
func TestAQMAPUplinkIsNotFiledAsALAN(t *testing.T) {
	dump := &ubusDumpResult{Interface: []ubusInterface{
		{
			Interface: "lan", Up: true, Device: "br-lan", L3Device: "br-lan",
			IPv4: []struct {
				Address string `json:"address"`
				Mask    int    `json:"mask"`
			}{{Address: "192.168.1.1", Mask: 24}},
		},
		{
			// The modem package's own name for it, which looks like nothing.
			Interface: "modem_1_1_2", Up: true, Device: "wwan0", L3Device: "qmimux0",
			Proto: "qmi",
			IPv4: []struct {
				Address string `json:"address"`
				Mask    int    `json:"mask"`
			}{{Address: "10.24.23.240", Mask: 27}},
			Route: []struct {
				Target  string `json:"target"`
				Mask    int    `json:"mask"`
				Nexthop string `json:"nexthop"`
			}{{Target: "0.0.0.0", Mask: 0, Nexthop: "10.24.23.241"}},
			DNSServer: []string{"217.31.228.208", "217.31.228.210"},
		},
	}}

	e := &Env{}
	e.fromUbus(dump)
	e.classify()

	if e.WANDevice != "qmimux0" {
		t.Fatalf("the upstream device was detected as %q", e.WANDevice)
	}
	// What ifup takes. The device name is not an interface name, and the
	// modem's interface name is not "wan" — restarting a dead line needs the
	// one that carries the default route.
	if e.WANInterface != "modem_1_1_2" {
		t.Fatalf("the upstream interface was detected as %q", e.WANInterface)
	}
	for _, d := range e.LANDevices {
		if d == "qmimux0" {
			t.Fatalf("the upstream device is in lan_devices: %v", e.LANDevices)
		}
	}
	if len(e.LANDevices) != 1 || e.LANDevices[0] != "br-lan" {
		t.Fatalf("lan_devices is %v, want just the bridge", e.LANDevices)
	}
	// And its resolvers were still collected, which is what the bootstrap
	// lookup needs when the device's own resolver points into the tunnel.
	if len(e.WANResolvers) != 2 {
		t.Fatalf("the link's resolvers were not collected: %v", e.WANResolvers)
	}
}

// And Detect itself has to apply it.
//
// The test above proves the rule; this proves something is using it. Those
// are different failures and only one of them had ever happened: the filter
// is new, but the sequence it has to sit at the end of is not, and a filter
// nothing calls looks exactly like a filter that works.
func TestDetectAppliesTheClassification(t *testing.T) {
	const dump = `{"interface":[
	  {"interface":"lan","up":true,"device":"br-lan","l3_device":"br-lan",
	   "ipv4-address":[{"address":"192.168.1.1","mask":24}]},
	  {"interface":"modem_1_1_2","up":true,"device":"wwan0","l3_device":"qmimux0",
	   "proto":"qmi","ipv4-address":[{"address":"10.24.23.240","mask":27}],
	   "route":[{"target":"0.0.0.0","mask":0,"nexthop":"10.24.23.241"}],
	   "dns-server":["217.31.228.208"]}
	]}`

	old := run
	t.Cleanup(func() { run = old })
	run = func(name string, args ...string) (string, error) {
		if name == "ubus" {
			return dump, nil
		}
		// Everything else detection reaches for — nft, iptables, ip — is
		// absent here, which is the same answer it would get on a machine
		// that does not have them.
		return "", errNotHere
	}

	e := Detect(Overrides{})

	for _, d := range e.LANDevices {
		if d == "qmimux0" {
			t.Fatalf("Detect left the upstream device in lan_devices: %v", e.LANDevices)
		}
	}
	if e.WANDevice != "qmimux0" {
		t.Fatalf("Detect found the upstream device as %q", e.WANDevice)
	}
}

var errNotHere = errNotInstalled{}

type errNotInstalled struct{}

func (errNotInstalled) Error() string { return "not installed here" }

// The upstream's own range leaves the LAN list whichever way it is written.
//
// ubus hands over a LAN as its network ("10.24.23.224/27") and the kernel hands
// over the upstream device as its address ("10.24.23.229/27"). Compared as text
// they never matched, so on a QMAP router the device came out of lan_devices
// and its carrier range stayed in lan_cidrs — seen in `xwrt env` on a real one.
// The test above could not see it: with no such device on the machine running
// the tests, deviceCIDRs answered nothing and there was nothing to compare.
func TestTheUpstreamsRangeIsDroppedWrittenAsAnAddress(t *testing.T) {
	old := deviceCIDRs
	t.Cleanup(func() { deviceCIDRs = old })
	deviceCIDRs = func(dev string) []string {
		if dev == "qmimux0" {
			return []string{"10.24.23.229/27"}
		}
		return nil
	}

	e := &Env{
		LANDevices: []string{"br-lan", "qmimux0"},
		LANCIDRs:   []string{"192.168.1.0/24", "10.24.23.224/27"},
		WANDevice:  "qmimux0",
	}
	e.classify()

	if strings.Join(e.LANCIDRs, ",") != "192.168.1.0/24" {
		t.Fatalf("lan_cidrs became %v; the upstream's range is still in it", e.LANCIDRs)
	}
}

// The fallback reads LAN ranges off the device, which gives its address; ubus
// gives the network. Both mean the same LAN and must come out as one network.
func TestLANRangesAreNetworks(t *testing.T) {
	e := &Env{LANCIDRs: []string{"192.168.1.1/24", "192.168.1.0/24", "not-a-cidr"}}
	e.classify()

	if got := strings.Join(e.LANCIDRs, ","); got != "192.168.1.0/24,not-a-cidr" {
		t.Fatalf("lan_cidrs became %v", e.LANCIDRs)
	}
}
