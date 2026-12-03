package daemon

import (
	"context"
	"errors"
	"testing"
	"time"

	"xwrt/internal/bootdns"
	"xwrt/internal/model"
	"xwrt/internal/netenv"
)

// bootResolver is read from two places that are holding the engine lock when
// they ask: the connect path resolving the server's name, and the pin check
// reading its certificate. A mutex taken twice on one goroutine is not a slow
// daemon, it is a stopped one — and it would stop at the exact moment this
// whole arrangement exists to rescue.
//
// This was written after making precisely that mistake: a lock was added to
// bootResolver so it could refresh detection, and nothing failed, because no
// test connects. The snapshot it reads is published by refreshEnvLocked
// instead, which is the only place the resolvers change.
func TestBootResolverNeverWaitsOnTheEngineLock(t *testing.T) {
	e := &Engine{}

	e.mu.Lock()
	defer e.mu.Unlock()

	done := make(chan struct{})
	go func() {
		e.bootResolver()
		close(done)
	}()

	select {
	case <-done:
	case <-time.After(2 * time.Second):
		t.Fatal("bootResolver blocks on the engine lock, which the connect " +
			"path is holding when it calls this")
	}
}

func TestTheResolversArePublishedWhenDetectionRuns(t *testing.T) {
	e := &Engine{}
	if got := e.bootResolver().Servers; len(got) != 0 {
		t.Fatalf("resolvers appeared before detection ran: %v", got)
	}

	servers := []string{"217.31.228.208", "217.31.228.210"}
	e.wanResolvers.Store(&servers)

	got := e.bootResolver().Servers
	if len(got) != 2 || got[0] != servers[0] {
		t.Fatalf("the published resolvers did not come back: %v", got)
	}
}

// refreshEnvLocked is the one place that publishes them, so a detection that
// finds resolvers must leave them where bootResolver can read them.
func TestWhatDetectionFoundIsWhatGetsPublished(t *testing.T) {
	e := &Engine{}
	env := &netenv.Env{WANResolvers: []string{"217.31.228.208", "217.31.228.210"}}

	e.publishResolvers(env)

	got := e.bootResolver().Servers
	if len(got) != 2 || got[0] != "217.31.228.208" || got[1] != "217.31.228.210" {
		t.Fatalf("detection found %v and %v was published", env.WANResolvers, got)
	}

	// A copy, so a later detection replacing the env cannot change a list
	// somebody is already resolving against.
	env.WANResolvers[0] = "9.9.9.9"
	if again := e.bootResolver().Servers; again[0] != "217.31.228.208" {
		t.Fatal("the published list shares memory with the env it came from")
	}

	// And nothing detected is an empty list, not a stale one.
	e.publishResolvers(nil)
	if got := e.bootResolver().Servers; len(got) != 0 {
		t.Fatalf("a detection that found nothing left %v behind", got)
	}
}

// The update check goes out over whatever line the device has, and on this
// hardware that is exactly when the system resolver cannot answer. If it dials
// through the ordinary resolver, the one thing that could replace a broken
// version is broken by the same fault — so a failure here has to be a
// resolution failure from bootdns, not from net.Dialer.
func TestAnUpdateDialUsesTheBootstrapResolver(t *testing.T) {
	e := &Engine{}
	e.settings = model.Defaults()
	// Not connected, so no proxy: this is the direct branch.
	e.connected = false
	// No usable resolvers and the system one left out would need a seam;
	// instead point it at an address nothing answers on, so the only way the
	// error can be a ResolveError is through bootdns.
	servers := []string{"127.0.0.1:59"}
	e.wanResolvers.Store(&servers)

	ctx, cancel := context.WithTimeout(context.Background(), 8*time.Second)
	defer cancel()

	_, err := e.dialByTunnel(ctx, "tcp", "no-such-host.invalid:443")
	if err == nil {
		t.Fatal("dialling an unresolvable name reported success")
	}
	var re *bootdns.ResolveError
	if !errors.As(err, &re) {
		t.Fatalf("the update dial did not go through the bootstrap resolver: %v", err)
	}
}
