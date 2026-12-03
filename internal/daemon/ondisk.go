package daemon

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"time"
)

// The version on disk, as opposed to the version running.
//
// These are the same number almost always, and when they are not it is the
// most confusing state this daemon can be in. An install replaces the binary
// and restarts the service; if the restart does not take, the file is new and
// the process answering every question about it is old. Everything then
// reports the old version — correctly, because that is what is running — while
// the operator has just watched an installer say it finished.
//
// It happened the other way round too, and worse: an update that never
// downloaded anything, on a device whose resolver could not answer, left the
// old version in place while the interface had already moved on. Hours went
// into asking why a published release was not installing.
//
// So both numbers are reported, and the interface says so when they differ.
// The running one is compiled in; this reads the other by asking the file on
// disk what it is — which is the only way to find out, since the process
// cannot see a binary that replaced it.

// selfPath is the running binary, by the kernel's own link. After an install
// it points at the *new* file at the same path, which is exactly what makes
// this work.
const selfPath = "/proc/self/exe"

// onDiskBudget bounds the probe. It is a local exec of a Go binary printing
// one line; it answers in milliseconds or something is badly wrong, and this
// runs on a page somebody is waiting on.
const onDiskBudget = 3 * time.Second

// binaryVersion is a seam. Tests have no binary to ask.
var binaryVersion = func() string {
	// Only ever run this binary. Without the check a test binary execs
	// itself with a positional argument, which a Go test binary answers by
	// running every test again — once per probe, nested. That is not a
	// hypothetical: it turned a half-second suite into six and a half.
	if !isOwnBinary() {
		return ""
	}
	ctx, cancel := context.WithTimeout(context.Background(), onDiskBudget)
	defer cancel()

	out, err := exec.CommandContext(ctx, selfPath, "version").Output()
	if err != nil {
		return ""
	}
	return strings.TrimSpace(string(out))
}

// isOwnBinary reports whether the running executable is this daemon, by the
// two names it is installed under. One binary, two entry points: invoked as
// xwrtd it runs the daemon.
func isOwnBinary() bool {
	exe, err := os.Executable()
	if err != nil {
		return false
	}
	switch filepath.Base(exe) {
	case "xwrt", "xwrtd":
		return true
	}
	return false
}

// onDiskVersion returns the version of the binary at this daemon's own path,
// or "" when it could not be read. Empty is not an error to report: the answer
// is only ever used to say that two numbers differ, and "could not tell" is
// not that.
func onDiskVersion() string {
	v := binaryVersion()
	if v == "" || v == Version {
		return ""
	}
	return v
}
