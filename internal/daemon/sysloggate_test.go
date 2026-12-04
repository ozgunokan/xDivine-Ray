package daemon

import (
	"net"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"xwrt/internal/model"
)

// The line from the device, with what changes on every occurrence.
func dnsFault(i int) string {
	return "2026/12/04 17:02:43.4956" + uitoa(uint64(i%10)) + " [Error] app/dns: failed to read response length > io: read/write on closed pipe [" + uitoa(uint64(1000+i)) + "]"
}

func TestTheGateLetsTheFirstFewThrough(t *testing.T) {
	g := newSyslogGate()
	now := lt0
	sent := 0
	for i := 0; i < 400; i++ {
		if _, ok := g.pass(dnsFault(i), now); ok {
			sent++
		}
		now = now.Add(100 * time.Millisecond) // 40 s of flood
	}
	if sent != syslogFirst {
		t.Fatalf("%d of 400 copies of one line went to syslog in 40s, want %d", sent, syslogFirst)
	}
}

// After that, one every few minutes while it keeps happening, with the count of
// what was left out — the count being what the four hundred lines were saying.
func TestAFloodIsSummarisedNotSilenced(t *testing.T) {
	g := newSyslogGate()
	now := lt0
	var notes []string
	for i := 0; i < 3000; i++ { // 3000 over 15 minutes
		if note, ok := g.pass(dnsFault(i), now); ok && note != "" {
			notes = append(notes, note)
		}
		now = now.Add(300 * time.Millisecond)
	}
	if len(notes) != 2 && len(notes) != 3 {
		t.Fatalf("a quarter hour of flood produced %d summaries, want one per %s: %v",
			len(notes), syslogEvery, notes)
	}
	if !strings.Contains(notes[0], "more like it in the last 5m") {
		t.Errorf("the summary does not say how many or over how long: %q", notes[0])
	}
	// Sent at 0, 0.3 and 0.6 s; the next goes at 300.6 s. Everything between
	// — 999 lines — is what was held back, and that is the count.
	if !strings.Contains(notes[0], "and 999 more") {
		t.Errorf("the summary miscounts: %q", notes[0])
	}
	// And the next one counts from the last, not from the start, and comes a
	// full interval later rather than on every line after the first summary.
	if !strings.Contains(notes[1], "and 999 more like it in the last 5m") {
		t.Errorf("the second summary miscounts: %q", notes[1])
	}
}

// Different lines are different news.
func TestDifferentLinesAreGatedApart(t *testing.T) {
	g := newSyslogGate()
	for i := 0; i < 50; i++ {
		g.pass(dnsFault(i), lt0)
	}
	if _, ok := g.pass("[Error] proxy/vless/outbound: failed to find an available destination", lt0); !ok {
		t.Fatal("a new kind of fault was held back behind somebody else's flood")
	}
}

// A line that comes back after a quiet spell goes straight through, with no
// note: nothing was held.
func TestALineAfterAQuietSpellIsNotAnnotated(t *testing.T) {
	g := newSyslogGate()
	for i := 0; i < 3; i++ {
		g.pass(dnsFault(i), lt0)
	}
	note, ok := g.pass(dnsFault(9), lt0.Add(time.Hour))
	if !ok || note != "" {
		t.Fatalf("got %q, %v; want it through with no note", note, ok)
	}
}

// A new connection starts afresh.
func TestResetMakesItNewsAgain(t *testing.T) {
	g := newSyslogGate()
	for i := 0; i < 10; i++ {
		g.pass(dnsFault(i), lt0)
	}
	g.reset()
	if _, ok := g.pass(dnsFault(1), lt0); !ok {
		t.Fatal("after a reset the first occurrence was held back")
	}
}

// Past the table's size the gate gives up holding anything back.
func TestAFullGateFailsOpen(t *testing.T) {
	g := newSyslogGate()
	for i := 0; i < syslogKinds; i++ {
		g.pass("[Error] fault number "+strings.Repeat("x", i+1), lt0)
	}
	for i := 0; i < 10; i++ {
		if _, ok := g.pass(dnsFault(i), lt0); !ok {
			t.Fatalf("with the table full, occurrence %d was held back", i)
		}
	}
}

// --- through the ring, to a real socket -------------------------------------

func captureSyslog(t *testing.T, r *LogRing) func() []string {
	t.Helper()
	path := filepath.Join(t.TempDir(), "log")
	l, err := net.ListenUnixgram("unixgram", &net.UnixAddr{Name: path, Net: "unixgram"})
	if err != nil {
		t.Skipf("no unix datagram sockets here: %v", err)
	}
	t.Cleanup(func() { l.Close() })
	c, err := net.Dial("unixgram", path)
	if err != nil {
		t.Fatal(err)
	}
	r.sink = &syslogSink{tag: "xwrt", conn: c}

	// Read as it arrives, the way logd does: a datagram socket nobody is
	// draining fills up and then blocks the writer.
	var mu sync.Mutex
	var got []string
	go func() {
		buf := make([]byte, 4096)
		for {
			n, err := l.Read(buf)
			if err != nil {
				return
			}
			mu.Lock()
			got = append(got, string(buf[:n]))
			mu.Unlock()
		}
	}()
	return func() []string {
		time.Sleep(100 * time.Millisecond)
		mu.Lock()
		defer mu.Unlock()
		return append([]string(nil), got...)
	}
}

func TestAFloodFillsTheRingButNotTheSystemLog(t *testing.T) {
	r := NewLogRing(2000)
	read := captureSyslog(t, r)
	for i := 0; i < 300; i++ {
		r.AddProcessLine(model.SourceCore, dnsFault(i))
	}
	r.AddProcessLine(model.SourceCore, "[Error] something else entirely")

	if n := len(r.Entries(Query{Source: model.SourceCore})); n != 301 {
		t.Errorf("the log page has %d lines, want every one of the 301", n)
	}
	got := read()
	dns := 0
	other := false
	for _, l := range got {
		if strings.Contains(l, "app/dns") {
			dns++
		}
		if strings.Contains(l, "something else entirely") {
			other = true
		}
	}
	if dns != syslogFirst {
		t.Errorf("syslog got %d copies of the flooding line, want %d", dns, syslogFirst)
	}
	if !other {
		t.Error("a different fault did not reach syslog")
	}
}

// What syslog gets after the interval is the line with the count on it.
func TestTheSummaryReachesSyslog(t *testing.T) {
	now := lt0
	old := gateNow
	gateNow = func() time.Time { return now }
	t.Cleanup(func() { gateNow = old })

	r := NewLogRing(200)
	read := captureSyslog(t, r)
	for i := 0; i < 20; i++ {
		r.AddProcessLine(model.SourceCore, dnsFault(i))
	}
	now = now.Add(6 * time.Minute)
	r.AddProcessLine(model.SourceCore, dnsFault(99))

	got := read()
	if len(got) != syslogFirst+1 {
		t.Fatalf("syslog got %d lines, want %d: %v", len(got), syslogFirst+1, got)
	}
	if !strings.Contains(got[len(got)-1], "app/dns") ||
		!strings.Contains(got[len(got)-1], "and 17 more like it in the last 6m") {
		t.Errorf("the summary line is %q", got[len(got)-1])
	}
	// The log page keeps the core's line as it was written.
	es := r.Entries(Query{Source: model.SourceCore})
	if strings.Contains(es[len(es)-1].Message, "more like it") {
		t.Errorf("the note leaked into the log page: %q", es[len(es)-1].Message)
	}

	// And a new connection starts the count again.
	r.ResetFaults()
	r.AddProcessLine(model.SourceCore, dnsFault(100))
	if n := len(read()); n != syslogFirst+2 {
		t.Errorf("after a reset the first occurrence did not reach syslog (%d lines)", n)
	}
}

// WebSocket faults already reach the log one line per burst, carrying their
// own count. Gating those again would hide the bursts after the third.
func TestWebsocketBurstsAreNotGatedTwice(t *testing.T) {
	r := NewLogRing(200)
	read := captureSyslog(t, r)
	for i := 0; i < 5*burstSize; i++ {
		r.AddProcessLine(model.SourceCore,
			"[Error] transport/internet/websocket: failed to dial to 203.0.113.9:443 > EOF ["+uitoa(uint64(i))+"]")
	}
	if n := len(read()); n != 5 {
		t.Fatalf("syslog got %d websocket burst lines, want 5", n)
	}
}

// The daemon's own messages are never gated: they are written one per event,
// and the line watch's "stopped answering" is the one somebody needs to find.
func TestTheDaemonsOwnWarningsAreNotGated(t *testing.T) {
	r := NewLogRing(200)
	read := captureSyslog(t, r)
	for i := 0; i < 10; i++ {
		r.Step(model.StepLine).Warnf("the line on qmimux0 has stopped answering")
	}
	if n := len(read()); n != 10 {
		t.Fatalf("syslog got %d of 10 daemon warnings", n)
	}
}

// Info lines never went to syslog and still do not.
func TestCoreInfoStillStaysOutOfSyslog(t *testing.T) {
	r := NewLogRing(200)
	read := captureSyslog(t, r)
	r.AddProcessLine(model.SourceCore, "2026/12/04 17:02:43 [Info] app/dispatcher: taking detour")
	if n := len(read()); n != 0 {
		t.Fatalf("an info line reached syslog")
	}
}
