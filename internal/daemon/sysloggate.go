package daemon

import (
	"fmt"
	"strings"
	"sync"
	"time"
)

// What the core repeats, kept out of logread.
//
// The in-memory log keeps every line, because that is where somebody reading
// the log page goes looking, and it turns over by itself. The system log is
// different: it is shared with everything else on the router, it is the first
// place anyone helping looks, and on a real device a line that had stopped
// answering filled it with "app/dns: failed to read response length > io:
// read/write on closed pipe" a few hundred times — every other message on the
// router pushed out, and the one that mattered never there to begin with.
//
// So each kind of line the core writes reaches the system log the first few
// times, which is enough to search for and enough to see it started, and after
// that once every few minutes while it keeps happening, carrying how many were
// left out. The count is the part worth having: "and 412 more like it in the
// last 5m" says what four hundred copies of the line said, in one.

const (
	// syslogFirst is how many of each kind go through as they are.
	syslogFirst = 3
	// syslogEvery is how often one more goes through after that, with the
	// count of those held back.
	syslogEvery = 5 * time.Minute
	// syslogKinds bounds the table. A core writing more distinct kinds than
	// this is not flooding with one line, so what it writes goes through.
	syslogKinds = 200
)

// gateNow is the gate's clock, a seam so a test can let five minutes pass.
var gateNow = time.Now

type gateEntry struct {
	n        int
	lastSent time.Time
	held     int
}

// syslogGate decides which of the core's lines are copied to the system log.
type syslogGate struct {
	mu    sync.Mutex
	items map[string]*gateEntry
}

func newSyslogGate() *syslogGate {
	return &syslogGate{items: map[string]*gateEntry{}}
}

// pass says whether one line goes to the system log, and what is added to it
// when it does.
func (g *syslogGate) pass(line string, now time.Time) (note string, ok bool) {
	key := faultKey(line)
	if key == "" {
		return "", true
	}
	g.mu.Lock()
	defer g.mu.Unlock()

	e, found := g.items[key]
	if !found {
		if len(g.items) >= syslogKinds {
			// Fail open: a gate that cannot tell what it is holding back
			// must not hold anything back.
			return "", true
		}
		e = &gateEntry{}
		g.items[key] = e
	}
	e.n++
	if e.n <= syslogFirst {
		e.lastSent = now
		return "", true
	}
	if now.Sub(e.lastSent) < syslogEvery {
		e.held++
		return "", false
	}
	span := now.Sub(e.lastSent).Round(time.Minute).String() // "5m0s"
	if strings.HasSuffix(span, "m0s") {
		span = strings.TrimSuffix(span, "0s")
	}
	held := e.held
	e.held = 0
	e.lastSent = now
	if held == 0 {
		return "", true
	}
	return fmt.Sprintf("  [and %d more like it in the last %s, not copied here]", held, span), true
}

// reset forgets what was seen, which the engine does when it starts a core: a
// new connection's first failures are news again.
func (g *syslogGate) reset() {
	g.mu.Lock()
	g.items = map[string]*gateEntry{}
	g.mu.Unlock()
}
