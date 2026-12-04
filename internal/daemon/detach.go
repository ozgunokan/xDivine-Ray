package daemon

import (
	"os"
	"os/exec"
	"strconv"
	"syscall"
)

// detach puts a command in a process group of its own.
//
// It matters for exactly one command: the installer. Stopping this service
// signals the whole process group, and the installer is the one thing that
// must survive being stopped by what it is installing.
func detach(cmd *exec.Cmd) {
	if cmd.SysProcAttr == nil {
		cmd.SysProcAttr = &syscall.SysProcAttr{}
	}
	cmd.SysProcAttr.Setsid = true
}

// rootCgroupProcs is where a process is written to move it to the root cgroup;
// a variable so a test can point it at a file.
var rootCgroupProcs = "/sys/fs/cgroup/cgroup.procs"

// leaveServiceCgroup moves a started process out of this service's cgroup.
//
// A process group is not enough on a current OpenWrt: procd gives each service
// a cgroup and, when it stops the service, kills every process in it. The
// installer is started from here and stops this service a second later, so
// left where it was born it is killed halfway — which is what happened to the
// 1.0.31 -> 1.0.32 update: service stopped, nothing installed, and the leak
// guard holding the LAN off the internet with no daemon left to lower it.
//
// The new bundle's install.sh moves itself as well, because an update is
// carried out by the new version's installer; this covers the moment between
// here and that line. Best effort: no cgroup v2, no move, nothing lost.
func leaveServiceCgroup(pid int) error {
	f, err := os.OpenFile(rootCgroupProcs, os.O_WRONLY, 0)
	if err != nil {
		return err
	}
	defer f.Close()
	_, err = f.WriteString(strconv.Itoa(pid))
	return err
}
