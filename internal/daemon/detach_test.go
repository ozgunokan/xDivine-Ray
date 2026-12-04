package daemon

import (
	"os"
	"path/filepath"
	"testing"
)

// The installer is written into the root cgroup by its pid: that is the whole
// of what keeps a service stop from killing it (see leaveServiceCgroup).
func TestLeaveServiceCgroupWritesThePid(t *testing.T) {
	path := filepath.Join(t.TempDir(), "cgroup.procs")
	if err := os.WriteFile(path, nil, 0o644); err != nil {
		t.Fatal(err)
	}
	old := rootCgroupProcs
	rootCgroupProcs = path
	defer func() { rootCgroupProcs = old }()

	if err := leaveServiceCgroup(4242); err != nil {
		t.Fatalf("leaveServiceCgroup: %v", err)
	}
	got, _ := os.ReadFile(path)
	if string(got) != "4242" {
		t.Errorf("wrote %q, want %q", got, "4242")
	}
}

// Without cgroup v2 there is nothing to leave, and saying so is an error the
// caller logs, not a failed update.
func TestLeaveServiceCgroupWithoutCgroups(t *testing.T) {
	old := rootCgroupProcs
	rootCgroupProcs = filepath.Join(t.TempDir(), "absent", "cgroup.procs")
	defer func() { rootCgroupProcs = old }()
	if err := leaveServiceCgroup(1); err == nil {
		t.Error("no error for a missing cgroup.procs")
	}
}
