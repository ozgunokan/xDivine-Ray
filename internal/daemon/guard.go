package daemon

import (
	"os"
	"strconv"
	"strings"

	"xwrt/internal/fw"
	"xwrt/internal/model"
	"xwrt/internal/netenv"
)

// When the leak guard is up. The rules themselves are in fw/guard.go; this is
// the part that decides their lifetime, which is the whole of what makes them
// a kill switch rather than another capture rule.
//
//	connect starts           up — before anything is torn down, so a server
//	                         switch or a rebuild has no gap
//	connect fails            stays up if the VPN was on; down again if this was
//	                         the first attempt from "off", so trying out a
//	                         server that does not work cannot cut the LAN off
//	Disconnect, reset        down — the operator turned the VPN off
//	daemon stops             stays up if it will reconnect at the next start
//	                         (auto_connect), so a restart or an upgrade leaks
//	                         nothing; down otherwise
//	daemon starts            up at once if it is about to reconnect, so the
//	                         minutes a router spends booting leak nothing
//	kill_switch off          down, whatever else is true

// Seams, so the lifecycle can be tested without a kernel.
var (
	applyGuard  = fw.ApplyGuard
	revertGuard = fw.RevertGuard
	guardThere  = fw.GuardInstalled
)

// resolverUID finds the user dnsmasq runs as. Never root: that is who this
// daemon runs as, and its own lookup of the server's name has to get out for
// a connect to happen at all, so a dnsmasq running as root is not held in.
var resolverUID = func() (int, bool) {
	b, err := os.ReadFile("/etc/passwd")
	if err != nil {
		return 0, false
	}
	return uidOf(string(b), "dnsmasq")
}

func uidOf(passwd, name string) (int, bool) {
	for _, line := range strings.Split(passwd, "\n") {
		f := strings.Split(line, ":")
		if len(f) < 3 || f[0] != name {
			continue
		}
		uid, err := strconv.Atoi(f[2])
		if err != nil || uid <= 0 {
			return 0, false
		}
		return uid, true
	}
	return 0, false
}

// guardSupported says whether this device can have the guard: nftables only.
var guardSupported = func(env *netenv.Env) bool {
	return env != nil && env.Firewall == netenv.FirewallNFT
}

// raiseGuardLocked installs or refreshes the guard for these settings, or
// takes it down if they do not want one.
func (e *Engine) raiseGuardLocked(s *model.Settings) {
	if !s.KillSwitch {
		e.lowerGuardLocked()
		return
	}
	if !guardSupported(e.env) {
		return
	}
	plan := e.planLocked(s)
	if s.DNSMode == model.DNSDnsmasq {
		if uid, ok := resolverUID(); ok {
			plan.GuardResolver, plan.ResolverUID = true, uid
		}
	}
	if err := applyGuard(plan); err != nil {
		// Not a failed connect: the tunnel can still come up and carry
		// everything it captures. What is lost is the protection around it,
		// and that is worth a warning nobody can miss.
		e.Log.Step(model.StepFirewall).Warnf("the leak guard could not be "+
			"installed, so traffic can go out around the tunnel while it is "+
			"being rebuilt: %v", err)
		return
	}
	e.guarded = true
}

// lowerGuardLocked takes the guard down.
func (e *Engine) lowerGuardLocked() {
	if !e.guarded {
		return
	}
	revertGuard()
	e.guarded = false
}

// reapplyGuardLocked puts the guard back if something removed it while it was
// meant to be there — a firewall reload that flushed more than its own table.
func (e *Engine) reapplyGuardLocked() {
	if !e.guarded || guardThere() {
		return
	}
	e.Log.Step(model.StepFirewall).Infof("the leak guard was removed by a firewall reload; reapplying")
	e.raiseGuardLocked(&e.settings)
}
