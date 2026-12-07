package daemon

import (
	"testing"
	"time"

	"xwrt/internal/model"
	"xwrt/internal/ucicfg"
)

// See retry.go. Measured on a device: the line stopped passing data, the
// rebuild failed once, and nothing tried again — the LAN stayed behind the leak
// guard after the line had come back, until somebody connected by hand.

func TestAFailedReconnectKeepsTrying(t *testing.T) {
	e, _ := guardEngine(t, func(s *model.Settings) { s.Enabled = true })
	if err := e.Connect("p1"); err == nil {
		t.Fatal("setup: the connect was meant to fail")
	}
	if e.retryStarts != 1 || !e.retrying {
		t.Fatalf("a failed connect with the VPN on started %d retry loops (running=%v)",
			e.retryStarts, e.retrying)
	}
}

// Trying out a server from "off" that does not work is not an outage to
// recover from: nothing retries it behind the operator's back.
func TestAFailedFirstConnectIsNotRetried(t *testing.T) {
	e, _ := guardEngine(t, nil)
	if err := e.Connect("p1"); err == nil {
		t.Fatal("setup: the connect was meant to fail")
	}
	if e.retryStarts != 0 {
		t.Fatalf("a failed connect from off started %d retry loops", e.retryStarts)
	}
}

// One loop, however many attempts fail; a later failure only wakes it.
func TestFailuresDoNotStackLoops(t *testing.T) {
	e, _ := guardEngine(t, func(s *model.Settings) { s.Enabled = true })
	_ = e.Connect("p1")
	_ = e.Connect("p1")
	_ = e.Connect("p1")
	if e.retryStarts != 1 {
		t.Fatalf("%d retry loops for three failures", e.retryStarts)
	}
}

// The line coming back while the VPN is on and down is the moment to try.
func TestTheLineComingBackStartsAConnect(t *testing.T) {
	e, _ := guardEngine(t, func(s *model.Settings) { s.Enabled = true })
	if err := e.UpstreamChanged("lte"); err != nil {
		t.Fatal(err)
	}
	if e.retryStarts != 1 {
		t.Fatalf("the line came up with the VPN on and down; %d retry loops", e.retryStarts)
	}

	// And with a loop already running it is woken rather than doubled.
	if err := e.UpstreamChanged("lte"); err != nil {
		t.Fatal(err)
	}
	if e.retryStarts != 1 {
		t.Fatalf("%d retry loops after the line came up twice", e.retryStarts)
	}
	select {
	case <-e.retryKick:
	default:
		t.Fatal("the running loop was not woken")
	}
}

// With the VPN off, the line coming up is none of this daemon's business.
func TestTheLineComingBackWithTheVPNOffDoesNothing(t *testing.T) {
	e, _ := guardEngine(t, nil)
	_ = e.UpstreamChanged("lte")
	if e.retryStarts != 0 {
		t.Fatalf("the VPN is off and the line coming up started %d retry loops", e.retryStarts)
	}
}

// A daemon on its way down starts nothing.
func TestNoRetryWhileStopping(t *testing.T) {
	e, _ := guardEngine(t, func(s *model.Settings) { s.Enabled = true })
	e.stopping = true
	_ = e.UpstreamChanged("lte")
	e.mu.Lock()
	e.startRetryLocked()
	e.mu.Unlock()
	if e.retryStarts != 0 {
		t.Fatalf("%d retry loops started while stopping", e.retryStarts)
	}
}

// The loop ends when the operator turns the VPN off, and says it is not
// running any more.
func TestTheLoopStopsWhenTheVPNIsTurnedOff(t *testing.T) {
	e, store := guardEngine(t, func(s *model.Settings) { s.Enabled = true })
	if e.retryDone() {
		t.Fatal("the VPN is on and down, and the loop thinks it is done")
	}
	if _, err := store.Update(func(d *ucicfg.Data) error {
		d.Settings.Enabled = false
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	if !e.retryDone() {
		t.Fatal("the VPN was turned off and the loop would go on")
	}

	e.retrying = true
	finished := make(chan struct{})
	go func() { e.keepTrying(); close(finished) }()
	select {
	case <-finished:
	case <-time.After(5 * time.Second):
		t.Fatal("the loop did not end with the VPN off")
	}
	if e.retrying {
		t.Fatal("the loop ended and still says it is running")
	}
}

func TestAConnectedDeviceHasNothingToRetry(t *testing.T) {
	e, _ := guardEngine(t, func(s *model.Settings) { s.Enabled = true })
	e.connected = true
	if !e.retryDone() {
		t.Fatal("a connected device would be retried")
	}
	e.connected = false
	e.stopping = true
	if !e.retryDone() {
		t.Fatal("a stopping daemon would be retried")
	}
}

// The wait is cut short by a kick, and ends for good on shutdown.
func TestTheWaitIsWokenByTheLine(t *testing.T) {
	e, _ := guardEngine(t, func(s *model.Settings) { s.Enabled = true })
	e.mu.Lock()
	e.kickRetryLocked()
	e.mu.Unlock()
	start := time.Now()
	if !e.retryWait(time.Hour) {
		t.Fatal("a kick ended the loop instead of waking it")
	}
	if time.Since(start) > 5*time.Second {
		t.Fatal("a kick did not cut the wait short")
	}

	e.Close()
	if e.retryWait(time.Hour) {
		t.Fatal("the wait goes on after shutdown")
	}
}

func TestMeantOn(t *testing.T) {
	for _, tc := range []struct {
		enabled bool
		active  string
		want    bool
	}{
		{true, "p1", true},
		{false, "p1", false},
		{true, "", false},
	} {
		s := model.Settings{Enabled: tc.enabled, Active: tc.active}
		if got := meantOn(s); got != tc.want {
			t.Errorf("enabled=%v active=%q: meantOn=%v", tc.enabled, tc.active, got)
		}
	}
}
