package daemon

import (
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"xwrt/internal/model"
)

// A line that is up and carries nothing.
//
// wanwatch.go handles a link that goes down and comes back somewhere else:
// netifd announces it and the connection is rebuilt. This is the other way a
// mobile line fails, and the worse one, because nothing announces it. The
// interface stays up, keeps its address and its gateway, and every packet
// leaves and none comes back. On a real device that lasted from 08:31 to 20:04:
// eight and a half hours of "connected" on the status page, while the only
// trace was the core's DNS failing a few hundred times — "failed to read
// response length", which reads as a DNS problem and is not one. Restarting the
// interface by hand brought it back in twenty seconds, with a new address.
//
// The test for it is the one a person would make: is anything coming back?
// The interface's own packet counters answer that without sending a thing.
// Packets going out and none coming in, for a minute, is a dead line. A quiet
// line — nothing going out either — is not judged at all, so an idle router at
// night is never mistaken for a broken one.

const (
	// lineStallAfter is how long packets may go unanswered. Long enough that a
	// slow reply, or a burst that leaves just before a counter is read, never
	// looks like a fault; short enough that it is found in minutes, not hours.
	lineStallAfter = 60 * time.Second
	// lineStallPackets is how many must have gone out unanswered in that time.
	// The core's keepalives and a phone's background chatter pass this within
	// the minute on a line that is in use; on one that is not, nothing is said.
	lineStallPackets = 20
	// lineRestartEvery limits how often the interface is restarted for it, when
	// the operator has allowed that. A restart that did not help is not helped
	// by another one a few seconds later.
	lineRestartEvery = 15 * time.Minute
)

type lineEvent int

const (
	lineNothing lineEvent = iota
	// lineStalled: the line has stopped answering. Reported once per stall.
	lineStalled
	// lineRecovered: something came back after a stall.
	lineRecovered
)

// lineWatch is the judgement, with nothing in it that touches the device:
// counters go in, an event comes out.
type lineWatch struct {
	dev    string
	have   bool
	baseTx uint64
	baseRx uint64
	// waitingSince is when packets first went out after the last one came
	// in. Zero while nothing is waiting for an answer.
	waitingSince time.Time

	stalled      bool
	stalledSince time.Time
	lastRestart  time.Time
}

// observe takes one reading of the interface's counters.
func (w *lineWatch) observe(dev string, now time.Time, tx, rx uint64) lineEvent {
	// A different device, or counters that went backwards, is an interface
	// that was recreated. Start again from here; whatever was stalled is not
	// the line now in use.
	if !w.have || dev != w.dev || tx < w.baseTx || rx < w.baseRx {
		was := w.stalled
		*w = lineWatch{dev: dev, have: true, baseTx: tx, baseRx: rx, lastRestart: w.lastRestart}
		if was {
			return lineRecovered
		}
		return lineNothing
	}

	if rx > w.baseRx {
		w.baseTx, w.baseRx = tx, rx
		w.waitingSince = time.Time{}
		if w.stalled {
			w.stalled = false
			w.stalledSince = time.Time{}
			return lineRecovered
		}
		return lineNothing
	}

	// Nothing has come in since the base reading.
	if tx > w.baseTx && w.waitingSince.IsZero() {
		w.waitingSince = now
	}
	if !w.stalled && !w.waitingSince.IsZero() &&
		now.Sub(w.waitingSince) >= lineStallAfter &&
		tx-w.baseTx >= lineStallPackets {
		w.stalled = true
		w.stalledSince = w.waitingSince
		return lineStalled
	}
	return lineNothing
}

// restartDue says whether the interface may be restarted now, and if so
// records that it is being.
func (w *lineWatch) restartDue(now time.Time) bool {
	if !w.stalled {
		return false
	}
	if !w.lastRestart.IsZero() && now.Sub(w.lastRestart) < lineRestartEvery {
		return false
	}
	w.lastRestart = now
	return true
}

// unanswered is how many packets have gone out since the last one came in.
func (w *lineWatch) unanswered(tx uint64) uint64 {
	if tx < w.baseTx {
		return 0
	}
	return tx - w.baseTx
}

// Seams.
var (
	sysClassNet = "/sys/class/net"
	// restartInterface brings an OpenWrt interface down and up again. ifup does
	// both, and netifd then announces the interface, which is what makes the
	// connection rebuild itself on whatever address the line comes back with.
	restartInterface = func(iface string) error {
		return exec.Command("ifup", iface).Run()
	}
)

// lineCounters reads an interface's packet counters.
func lineCounters(dev string) (tx, rx uint64, ok bool) {
	if dev == "" || strings.ContainsAny(dev, "/.") {
		return 0, 0, false
	}
	read := func(name string) (uint64, bool) {
		b, err := os.ReadFile(filepath.Join(sysClassNet, dev, "statistics", name))
		if err != nil {
			return 0, false
		}
		v, err := strconv.ParseUint(strings.TrimSpace(string(b)), 10, 64)
		return v, err == nil
	}
	tx, okT := read("tx_packets")
	rx, okR := read("rx_packets")
	return tx, rx, okT && okR
}

// checkLine is called on the stats clock while connected.
func (e *Engine) checkLine(now time.Time) {
	e.mu.Lock()
	dev, iface := "", ""
	if e.env != nil {
		dev, iface = e.env.WANDevice, e.env.WANInterface
	}
	allowed := e.settings.WANRestart
	e.mu.Unlock()

	tx, rx, ok := lineCounters(dev)
	if !ok {
		return
	}

	e.mu.Lock()
	ev := e.line.observe(dev, now, tx, rx)
	since := e.line.stalledSince
	waited := e.line.unanswered(tx)
	restart := allowed && iface != "" && e.line.restartDue(now)
	if restart {
		e.lineRestarts++
	}
	e.mu.Unlock()

	step := e.Log.Step(model.StepLine)
	switch ev {
	case lineStalled:
		advice := "nothing will change until it does; restarting the interface " +
			"(ifup " + orDash(iface) + ") is what usually brings a mobile line back, " +
			"and setting wan_restart lets this daemon do that itself"
		if allowed {
			advice = "restarting the interface"
		}
		step.Warnf("the line on %s has stopped answering: %d packets out and "+
			"none back since %s. The tunnel cannot work over it, so failures "+
			"elsewhere (DNS above all) are this; %s",
			dev, waited, since.Format("15:04:05"), advice)
		noteLine(iface, fmt.Sprintf("line stopped answering on %s (nothing back since %s, %d packets out)",
			dev, since.Format("15:04:05"), waited))
	case lineRecovered:
		step.Infof("the line on %s is answering again", dev)
		noteLine(iface, "line answering again on "+dev)
	}

	if restart {
		step.Warnf("restarting %s (ifup %s) because the line has not answered since %s",
			dev, iface, since.Format("15:04:05"))
		noteLine(iface, "restarting "+iface+" (wan_restart)")
		// Not under the lock and not waited on: ifup returns at once, and the
		// rebuild comes back in through the hotplug announcement.
		go func() {
			if err := restartInterface(iface); err != nil {
				step.Warnf("ifup %s failed: %v", iface, err)
			}
		}()
	}
}

func orDash(s string) string {
	if s == "" {
		return "-"
	}
	return s
}
