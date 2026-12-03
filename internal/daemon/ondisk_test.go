package daemon

import (
	"testing"
	"time"
)

// The two version numbers, and the state where they disagree.
//
// An install replaces the binary and restarts the service. When the restart
// does not take, the file is new and the process answering every question
// about it is old — so everything reports the old version, correctly, right
// after an installer has said it finished. That reads as "the update did
// nothing", and the one fact that would explain it is the one nothing was
// showing.
func TestTheDiskVersionIsOnlyReportedWhenItDiffers(t *testing.T) {
	old := binaryVersion
	t.Cleanup(func() { binaryVersion = old })

	oldVer := Version
	Version = "1.0.30"
	t.Cleanup(func() { Version = oldVer })

	// The ordinary case: the file and the process agree, and saying so twice
	// would be noise on a page somebody reads every release.
	binaryVersion = func() string { return "1.0.30" }
	if got := onDiskVersion(); got != "" {
		t.Errorf("matching versions reported a difference: %q", got)
	}

	// The confusing case, which has to be said.
	binaryVersion = func() string { return "1.0.31" }
	if got := onDiskVersion(); got != "1.0.31" {
		t.Errorf("a replaced binary was not reported: %q", got)
	}

	// Could not tell. Not an error to raise: the answer is only ever used to
	// say two numbers differ, and "unknown" is not that.
	binaryVersion = func() string { return "" }
	if got := onDiskVersion(); got != "" {
		t.Errorf("an unreadable binary produced %q", got)
	}
}

// It reaches the interface through the update status, which is what the About
// page already asks for.
func TestTheUpdateStatusCarriesIt(t *testing.T) {
	old := binaryVersion
	t.Cleanup(func() { binaryVersion = old })
	oldVer := Version
	Version = "1.0.30"
	t.Cleanup(func() { Version = oldVer })
	binaryVersion = func() string { return "1.0.31" }

	e := &Engine{}
	if got := e.Update().OnDisk; got != "1.0.31" {
		t.Fatalf("the update status reports the disk version as %q", got)
	}

	binaryVersion = func() string { return "1.0.30" }
	if got := e.Update().OnDisk; got != "" {
		t.Fatalf("agreeing versions were reported as a difference: %q", got)
	}
}

// The probe runs this binary and only this binary.
//
// Without that check a test binary execs itself with a positional argument,
// which a Go test binary answers by running every test again — once per
// probe, nested. It turned a half-second suite into six and a half before
// anybody noticed what the seconds were.
func TestTheProbeRefusesToRunAnythingButThisDaemon(t *testing.T) {
	if isOwnBinary() {
		t.Fatalf("the test binary is being treated as the daemon, so the " +
			"probe would exec it and run the whole suite again, recursively")
	}
	// And with the guard in place the unseamed probe is a no-op here, which
	// is observable as speed: without it the exec recurses until the context
	// kills it, so the call takes the whole budget instead of no time at all.
	// Checking the return value cannot see this — the timeout turns the
	// recursion into an error, which reads the same as a clean refusal.
	start := time.Now()
	got := binaryVersion()
	took := time.Since(start)

	if got != "" {
		t.Fatalf("the probe ran against %q", got)
	}
	if took > onDiskBudget/4 {
		t.Fatalf("the probe took %v, so it executed something instead of "+
			"refusing; on a test binary that something is the whole suite, "+
			"again, nested", took)
	}
}
