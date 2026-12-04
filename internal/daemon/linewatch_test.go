package daemon

import (
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"xwrt/internal/model"
	"xwrt/internal/netenv"
)

// The line watch, fed the counters a real line produced.

var lt0 = time.Date(2026, 12, 4, 8, 31, 0, 0, time.UTC)

// feed plays readings every two seconds — the stats clock — for d, with the
// counters moving by dtx/drx per reading, and returns the events seen.
func feedLine(w *lineWatch, start time.Time, d time.Duration, tx, rx *uint64, dtx, drx uint64) (time.Time, []lineEvent) {
	var evs []lineEvent
	now := start
	for end := start.Add(d); !now.After(end); now = now.Add(2 * time.Second) {
		*tx += dtx
		*rx += drx
		if ev := w.observe("qmimux0", now, *tx, *rx); ev != lineNothing {
			evs = append(evs, ev)
		}
	}
	return now, evs
}

// The case it exists for: out goes up, in stands still. Measured on the device
// during the real outage: 188 out, 0 in over a few seconds of probing.
func TestALineThatSendsAndHearsNothingIsDead(t *testing.T) {
	w := &lineWatch{}
	tx, rx := uint64(730000), uint64(1560000)
	now, evs := feedLine(w, lt0, 10*time.Second, &tx, &rx, 30, 40) // healthy
	if len(evs) != 0 {
		t.Fatalf("a healthy line produced %v", evs)
	}
	deadFrom := now
	now, evs = feedLine(w, now, 70*time.Second, &tx, &rx, 3, 0)
	if len(evs) != 1 || evs[0] != lineStalled {
		t.Fatalf("a dead line produced %v, want one stall", evs)
	}
	// Dated from when the packets started going unanswered, not from when the
	// minute ran out: that is the time a person compares against.
	if w.stalledSince.Before(deadFrom) || w.stalledSince.After(deadFrom.Add(2*time.Second)) {
		t.Errorf("stalled since %v, the line died at %v", w.stalledSince, deadFrom)
	}
	// Said once, however long it stays dead.
	now, evs = feedLine(w, now, 10*time.Minute, &tx, &rx, 3, 0)
	if len(evs) != 0 {
		t.Fatalf("a line that stays dead was reported again: %v", evs)
	}
	// And recovery is noticed on the first packet back.
	_, evs = feedLine(w, now, 2*time.Second, &tx, &rx, 3, 5)
	if len(evs) != 1 || evs[0] != lineRecovered || w.stalled {
		t.Fatalf("recovery produced %v (stalled=%v)", evs, w.stalled)
	}
}

// A quiet line is not a dead one. A router at night sends nothing and hears
// nothing, and there is no fault in that to report.
func TestAnIdleLineIsNeverJudged(t *testing.T) {
	w := &lineWatch{}
	tx, rx := uint64(1000), uint64(2000)
	_, evs := feedLine(w, lt0, 2*time.Hour, &tx, &rx, 0, 0)
	if len(evs) != 0 {
		t.Fatalf("an idle line produced %v", evs)
	}
}

// Nor is one that is slow to answer, or one that went quiet for a while and
// then sent a burst: the minute is counted from the first unanswered packet,
// not from the last time anything arrived.
func TestAReplyInsideTheMinuteIsEnough(t *testing.T) {
	w := &lineWatch{}
	tx, rx := uint64(1000), uint64(2000)
	now, _ := feedLine(w, lt0, 30*time.Minute, &tx, &rx, 0, 0) // idle for half an hour
	now, evs := feedLine(w, now, 50*time.Second, &tx, &rx, 25, 0)
	if len(evs) != 0 {
		t.Fatalf("a burst after a quiet half hour was judged dead within the minute: %v", evs)
	}
	now, evs = feedLine(w, now, 2*time.Second, &tx, &rx, 2, 1)
	_, evs2 := feedLine(w, now, 55*time.Second, &tx, &rx, 25, 0)
	if len(evs)+len(evs2) != 0 {
		t.Fatalf("a line that answered was judged dead: %v %v", evs, evs2)
	}
}

// A handful of packets unanswered is not a verdict: the threshold is there so
// that one lost keepalive on a quiet line does not become a warning.
func TestTooFewUnansweredPacketsIsNotAVerdict(t *testing.T) {
	w := &lineWatch{}
	tx, rx := uint64(1000), uint64(2000)
	w.observe("qmimux0", lt0, tx, rx)
	tx += 5
	w.observe("qmimux0", lt0.Add(2*time.Second), tx, rx)
	if ev := w.observe("qmimux0", lt0.Add(5*time.Minute), tx, rx); ev != lineNothing {
		t.Fatalf("five unanswered packets produced %v", ev)
	}
}

// The interface coming back recreated — the usual outcome of a restart —
// resets the counters to zero. That is a new line, not a dead one.
func TestARecreatedInterfaceStartsAfresh(t *testing.T) {
	w := &lineWatch{}
	tx, rx := uint64(1000), uint64(2000)
	now, _ := feedLine(w, lt0, 70*time.Second, &tx, &rx, 3, 0)
	if !w.stalled {
		t.Fatal("setup: the line should be judged dead")
	}
	if ev := w.observe("qmimux0", now, 10, 12); ev != lineRecovered {
		t.Fatalf("counters back at zero produced %v", ev)
	}
	if w.stalled {
		t.Fatal("a recreated interface is still marked dead")
	}
}

// Either counter going backwards is enough to say so. They are read one after
// the other, and an interface recreated between the two reads shows one counter
// from the old device and one from the new.
func TestEitherCounterGoingBackIsANewInterface(t *testing.T) {
	for _, c := range []struct {
		name   string
		tx, rx uint64
	}{
		{"sent count went back", 10, 0}, // rx is set to the old value below
		{"received count went back", 0, 12},
	} {
		w := &lineWatch{}
		tx, rx := uint64(1000), uint64(2000)
		now, _ := feedLine(w, lt0, 70*time.Second, &tx, &rx, 3, 0)
		if !w.stalled {
			t.Fatal("setup: the line should be judged dead")
		}
		ntx, nrx := c.tx, c.rx
		if ntx == 0 {
			ntx = tx + 3 // still climbing
		}
		if nrx == 0 {
			nrx = rx // unchanged
		}
		if ev := w.observe("qmimux0", now, ntx, nrx); ev != lineRecovered || w.stalled {
			t.Errorf("%s: produced %v (stalled=%v), want a fresh start", c.name, ev, w.stalled)
		}
	}
}

// Restarts, when allowed, are spaced: one that did not help is not helped by
// another a few seconds later.
func TestRestartsAreSpaced(t *testing.T) {
	w := &lineWatch{}
	if w.restartDue(lt0) {
		t.Fatal("a restart was due on a line that is not dead")
	}
	w.stalled = true
	if !w.restartDue(lt0) {
		t.Fatal("the first restart was refused")
	}
	if w.restartDue(lt0.Add(time.Minute)) {
		t.Fatal("a second restart a minute later was allowed")
	}
	if !w.restartDue(lt0.Add(lineRestartEvery)) {
		t.Fatal("a restart after the interval was refused")
	}
}

// --- the engine's side ------------------------------------------------------

// fakeSysNet makes a /sys/class/net with one interface whose counters the test
// moves.
type fakeSysNet struct {
	dir string
	tx  uint64
	rx  uint64
}

func newFakeSysNet(t *testing.T, dev string) *fakeSysNet {
	t.Helper()
	f := &fakeSysNet{dir: t.TempDir(), tx: 1000, rx: 2000}
	os.MkdirAll(filepath.Join(f.dir, dev, "statistics"), 0o755)
	old := sysClassNet
	sysClassNet = f.dir
	t.Cleanup(func() { sysClassNet = old })
	f.write(dev)
	return f
}

func (f *fakeSysNet) write(dev string) {
	st := filepath.Join(f.dir, dev, "statistics")
	os.WriteFile(filepath.Join(st, "tx_packets"), []byte(uitoa(f.tx)+"\n"), 0o644)
	os.WriteFile(filepath.Join(st, "rx_packets"), []byte(uitoa(f.rx)+"\n"), 0o644)
}

func uitoa(v uint64) string { return strconv.FormatUint(v, 10) }

func lineEngine(t *testing.T, restart bool) (*Engine, *[]string, *sync.Mutex) {
	t.Helper()
	e := &Engine{Log: NewLogRing(200)}
	e.connected = true
	e.settings = model.Defaults()
	e.settings.WANRestart = restart
	e.env = &netenv.Env{WANDevice: "qmimux0", WANInterface: "lte"}

	var mu sync.Mutex
	var restarted []string
	old := restartInterface
	restartInterface = func(iface string) error {
		mu.Lock()
		restarted = append(restarted, iface)
		mu.Unlock()
		return nil
	}
	t.Cleanup(func() { restartInterface = old })
	return e, &restarted, &mu
}

// The status page is where this is seen, and the log says what it is — in
// words that point away from DNS, which is what the symptom looks like.
func TestADeadLineReachesTheStatusAndTheLog(t *testing.T) {
	f := newFakeSysNet(t, "qmimux0")
	e, restarted, mu := lineEngine(t, false)

	now := lt0
	for i := 0; i < 40; i++ {
		f.tx += 3
		f.write("qmimux0")
		e.checkLine(now)
		now = now.Add(2 * time.Second)
	}
	st := e.Status()
	if st.LineStalledSince == "" {
		t.Fatal("a dead line is not on the status page")
	}
	found := false
	for _, l := range e.Log.Entries(Query{}) {
		if l.Step == model.StepLine && strings.Contains(l.Message, "stopped answering") &&
			strings.Contains(l.Message, "ifup lte") {
			found = true
		}
	}
	if !found {
		t.Fatalf("the log does not say the line stopped answering, or how to fix it: %v",
			e.Log.Entries(Query{}))
	}
	// Not allowed to restart, so it did not.
	time.Sleep(20 * time.Millisecond)
	mu.Lock()
	n := len(*restarted)
	mu.Unlock()
	if n != 0 {
		t.Fatalf("the interface was restarted without wan_restart: %v", *restarted)
	}

	// And it clears when the line answers.
	f.tx += 3
	f.rx += 10
	f.write("qmimux0")
	e.checkLine(now)
	if e.Status().LineStalledSince != "" {
		t.Fatal("a line that answers again is still reported dead")
	}
}

// With wan_restart on, the interface — by its OpenWrt name, which ifup takes —
// is restarted once, and not again inside the interval.
func TestWithWanRestartTheInterfaceIsRestartedOnce(t *testing.T) {
	f := newFakeSysNet(t, "qmimux0")
	e, restarted, mu := lineEngine(t, true)

	now := lt0
	for i := 0; i < 200; i++ { // over six minutes dead
		f.tx += 3
		f.write("qmimux0")
		e.checkLine(now)
		now = now.Add(2 * time.Second)
	}
	deadline := time.Now().Add(time.Second)
	for {
		mu.Lock()
		n := len(*restarted)
		mu.Unlock()
		if n > 0 || time.Now().After(deadline) {
			break
		}
		time.Sleep(5 * time.Millisecond)
	}
	mu.Lock()
	defer mu.Unlock()
	if len(*restarted) != 1 || (*restarted)[0] != "lte" {
		t.Fatalf("restarted %v, want lte exactly once", *restarted)
	}
	if e.Status().LineRestarts != 1 {
		t.Errorf("line_restarts = %d", e.Status().LineRestarts)
	}
}
