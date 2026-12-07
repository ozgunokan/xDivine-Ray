package daemon

import (
	"fmt"
	"time"

	"xwrt/internal/model"
)

// Keeping the VPN on after it falls over.
//
// Restore keeps trying at startup. Nothing kept trying after that. A connection
// that failed while the daemon was running — the line went silent, the hotplug
// hook asked for a rebuild, the rebuild could not reach the server — was tried
// once and then left: not connected, the leak guard holding the LAN off the
// internet, and nothing scheduled. And because UpstreamChanged only rebuilt a
// connection that was up, the line coming back with a new address changed
// nothing either.
//
// Measured on a device: the LTE data path stopped passing anything at 20:44,
// the rebuild at 21:14 failed (the server's name could not be resolved over a
// line that answered nothing), the line was carrying data again by 22:10 —
// and the LAN stayed offline until somebody connected by hand.
//
// So while the VPN is meant to be on (the operator connected it and has not
// disconnected it), a failed connect starts a retry loop, on the same schedule
// as the startup one: ten seconds, doubling, at most five minutes apart. And
// the line coming up again wakes that loop at once rather than at its next
// turn.

// meantOn is whether these settings ask for a connection: the operator turned
// the VPN on and has not turned it off, and something is selected.
func meantOn(s model.Settings) bool {
	return s.Enabled && s.Active != ""
}

// spawnRetry runs the retry loop. A seam: tests must not leave a goroutine
// dialling after they return.
var spawnRetry = func(f func()) { go f() }

// startRetryLocked starts the retry loop, or wakes it if it is already running.
func (e *Engine) startRetryLocked() {
	if e.stopping {
		return
	}
	if e.retrying {
		e.kickRetryLocked()
		return
	}
	e.retrying = true
	e.retryStarts++
	e.retrySince = clockNow()
	noteLine(e.wanIfaceLocked(), "VPN connection lost; retrying in the background")
	spawnRetry(e.keepTrying)
}

// wanIfaceLocked is the upstream interface's OpenWrt name, for the line log.
func (e *Engine) wanIfaceLocked() string {
	if e.env == nil {
		return ""
	}
	return e.env.WANInterface
}

// kickRetryLocked cuts the loop's current wait short.
func (e *Engine) kickRetryLocked() {
	select {
	case e.retryKick <- struct{}{}:
	default:
	}
}

// keepTrying is the loop: until connected, stopped, or the operator turns the
// VPN off.
func (e *Engine) keepTrying() {
	defer func() {
		e.mu.Lock()
		e.retrying = false
		e.mu.Unlock()
	}()
	e.Log.Warnf("the connection failed while the VPN is " +
		"on; trying again in the background until it works (10 s, then less " +
		"often, at most every 5 minutes)")

	n := restoreLoop(
		func() error {
			target := ""
			if d, err := e.store.Load(); err == nil {
				target = d.Settings.Active
			}
			return e.Connect(target)
		},
		e.retryDone,
		e.retryWait,
	)
	e.mu.Lock()
	ok, iface, since := e.connected, e.wanIfaceLocked(), e.retrySince
	e.mu.Unlock()
	if ok {
		down := clockNow().Sub(since).Round(time.Second)
		e.Log.Infof("reconnected after %d attempt(s), %s after the connection was lost", n, down)
		noteLine(iface, fmt.Sprintf("VPN reconnected after %d attempt(s), down %s", n, down))
	}
}

// retryDone is when there is nothing left to retry.
func (e *Engine) retryDone() bool {
	e.mu.Lock()
	c, s := e.connected, e.stopping
	e.mu.Unlock()
	if c || s {
		return true
	}
	d, err := e.store.Load()
	return err == nil && !meantOn(d.Settings)
}

// retryWait sleeps between attempts, and reports whether to go on. The line
// coming back ends the wait early.
func (e *Engine) retryWait(d time.Duration) bool {
	select {
	case <-e.stopCh:
		return false
	case <-e.retryKick:
		return true
	case <-time.After(d):
		return true
	}
}
