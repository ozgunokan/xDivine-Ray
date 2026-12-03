package mode

import (
	"net"
	"testing"
)

// answerWith runs a resolver on a loopback port that answers every question
// with the given rcode, and returns the port.
func answerWith(t *testing.T, rcode byte) int {
	t.Helper()
	c, err := net.ListenPacket("udp", "127.0.0.1:0")
	if err != nil {
		t.Skip("no loopback UDP here:", err)
	}
	t.Cleanup(func() { c.Close() })
	go func() {
		buf := make([]byte, 512)
		for {
			n, from, err := c.ReadFrom(buf)
			if err != nil {
				return
			}
			reply := append([]byte(nil), buf[:n]...)
			reply[2] |= 0x80                 // a response
			reply[3] = reply[3]&0xf0 | rcode // with this rcode
			c.WriteTo(reply, from)
		}
	}()
	return c.LocalAddr().(*net.UDPAddr).Port
}

// dnsmasq with no upstream answers REFUSED. It is on its socket, which is the
// only question waitForLocalResolver asks — and treating REFUSED as "not back
// yet" made every teardown on such a device wait out the whole fifteen-second
// budget, measured at eighteen-second stops on a real router.
func TestARefusingResolverIsListening(t *testing.T) {
	port := answerWith(t, rcodeRefused)
	if err := probeListening(port); err != nil {
		t.Fatalf("a resolver that answered REFUSED was taken for one that is "+
			"not up: %v", err)
	}
}

// And REFUSED is told apart from the other failures, because it is the one
// that means dnsmasq has nobody to ask.
func TestRefusedIsRecognisedAsSuch(t *testing.T) {
	refused := probeOnce(answerWith(t, rcodeRefused))
	if !isRefusedAnswer(refused) {
		t.Fatalf("REFUSED was not recognised: %v", refused)
	}
	for _, rcode := range []byte{1, 2, 4} {
		if err := probeOnce(answerWith(t, rcode)); isRefusedAnswer(err) {
			t.Fatalf("rcode %d was taken for REFUSED", rcode)
		}
	}
	if err := probeOnce(answerWith(t, 0)); err != nil {
		t.Fatalf("NOERROR is not a failure: %v", err)
	}
}
