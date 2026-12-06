package daemon

import (
	"testing"
	"time"
)

// The browser's clock (see ClockFromBrowser). The case that needs it: a device
// that booted at its firmware's build date, weeks back, on a line that reaches
// nothing until the tunnel is up.

var firmwareDay = truth.AddDate(0, 0, -24)

func TestAWeeksOutClockIsSetFromTheBrowser(t *testing.T) {
	h := newClockHarness(t, firmwareDay)

	h.engine.ClockFromBrowser(truth)

	if len(h.setTo) != 1 || !h.setTo[0].Equal(truth) {
		t.Fatalf("the clock was set to %v, want [%s]", h.setTo, truth)
	}
	if h.net.count() != 0 {
		t.Fatalf("the browser's time needed %d network probes", h.net.count())
	}
}

// Ahead is as wrong as behind: certificates are rejected as expired.
func TestAClockAheadOfTheBrowserIsAlsoSet(t *testing.T) {
	h := newClockHarness(t, truth.AddDate(0, 0, 24))

	h.engine.ClockFromBrowser(truth)

	if len(h.setTo) != 1 || !h.setTo[0].Equal(truth) {
		t.Fatalf("a clock weeks ahead was set to %v", h.setTo)
	}
}

// A browser on a PC a few seconds out is not worth a write to the clock, and
// a browser is not more precise than that.
func TestABrowserASecondsOffMovesNothing(t *testing.T) {
	// Fixed numbers, not ones derived from the floor, so that moving the floor
	// is something a test notices.
	h := newClockHarness(t, truth.Add(10*time.Second))

	h.engine.ClockFromBrowser(truth)

	if len(h.setTo) != 0 {
		t.Fatalf("a clock 10s from the browser was written")
	}
}

// A minute is already outside the window a REALITY operator might set.
func TestAMinuteOutIsSet(t *testing.T) {
	h := newClockHarness(t, truth.Add(-time.Minute))

	h.engine.ClockFromBrowser(truth)

	if len(h.setTo) != 1 {
		t.Fatalf("a clock a minute behind the browser was left alone")
	}
}

// While the tunnel is up the network check has run with two sources agreeing;
// a laptop with a wrong clock must not undo it.
func TestTheBrowserDoesNotOverruleAConnectedDevice(t *testing.T) {
	h := newClockHarness(t, truth)
	h.engine.connected = true

	h.engine.ClockFromBrowser(truth.AddDate(0, 0, -24))

	if len(h.setTo) != 0 {
		t.Fatalf("a connected device's clock was set from the browser: %v", h.setTo)
	}
}

func TestTheBrowserObeysTheSetting(t *testing.T) {
	h := newClockHarness(t, firmwareDay)
	h.engine.settings.SyncTime = false

	h.engine.ClockFromBrowser(truth)

	if len(h.setTo) != 0 {
		t.Fatalf("the clock was set with sync_time off: %v", h.setTo)
	}
}

// No time sent (the CLI, an older page) and a browser that is itself unset are
// not sources.
func TestNoOrImpossibleBrowserTimeIsIgnored(t *testing.T) {
	for _, bt := range []time.Time{{}, time.Unix(0, 0)} {
		h := newClockHarness(t, firmwareDay)
		h.engine.ClockFromBrowser(bt)
		if len(h.setTo) != 0 {
			t.Fatalf("browser time %v set the clock to %v", bt, h.setTo)
		}
	}
}

func TestTheBrowserSetIsLogged(t *testing.T) {
	h := newClockHarness(t, firmwareDay)

	h.engine.ClockFromBrowser(truth)

	for _, e := range h.engine.Log.Entries(Query{}) {
		if containsAll(e.Message, "clock", "browser") {
			return
		}
	}
	t.Fatal("the clock was set from the browser and the log does not say so")
}
