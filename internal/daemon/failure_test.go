package daemon

import (
	"errors"
	"fmt"
	"strings"
	"testing"

	"xwrt/internal/fault"
	"xwrt/internal/model"
)

func TestStepErrorCarriesContextThroughWrapping(t *testing.T) {
	inner := errors.New("address already in use")
	se := fail(model.StepCore, "core.start", "/usr/bin/xray", inner).
		from(model.SourceCore).
		withLines([]string{"first line", "second line"}).
		withHint("hint.install_xray")

	// Wrapping must not lose the context: the engine returns these through
	// several layers before anything files them.
	wrapped := fmt.Errorf("connect: %w", se)

	var got *stepError
	if !errors.As(wrapped, &got) {
		t.Fatal("step context did not survive wrapping")
	}
	if got.step != model.StepCore || got.source != model.SourceCore {
		t.Fatalf("wrong attribution: %+v", got)
	}
	if !errors.Is(wrapped, inner) {
		t.Fatal("the underlying error must still be matchable")
	}
	if got.detail != "first line\nsecond line" {
		t.Fatalf("detail lines lost: %q", got.detail)
	}
}

func TestRecordFilesStepContext(t *testing.T) {
	e := &Engine{Log: newTestRing(50)}
	e.record(fail(model.StepFirewall, "fw.apply", "nftables", errors.New("kernel said no")).
		withDetail("nft: syntax error").
		withHint("hint.fw_install_tools"))

	errs := e.Log.Errors(0)
	if len(errs) != 1 {
		t.Fatalf("want one journal entry, got %d", len(errs))
	}
	if errs[0].Step != model.StepFirewall {
		t.Fatalf("step not filed: %+v", errs[0])
	}
	if errs[0].Detail != "nft: syntax error" || errs[0].Hint != hints["hint.fw_install_tools"] {
		t.Fatalf("detail or hint not filed: %+v", errs[0])
	}
	// The codes travel with the entry, because the interface renders from
	// them rather than from the English above.
	if errs[0].Code != "fw.apply" || errs[0].HintCode != "hint.fw_install_tools" {
		t.Fatalf("translation keys not filed: %+v", errs[0])
	}
	if len(errs[0].Args) != 2 || errs[0].Args[0] != "nftables" ||
		errs[0].Args[1] != "kernel said no" {
		t.Fatalf("interpolated values not filed: %q", errs[0].Args)
	}
	if !strings.Contains(errs[0].Message, "kernel said no") {
		t.Fatalf("message lost the cause: %q", errs[0].Message)
	}
}

// An error from somewhere that knows nothing about steps still has to be
// recorded, just without the context. Silently dropping it would be the worst
// possible outcome for a logging change whose point is that nothing is silent.
func TestRecordFilesPlainErrors(t *testing.T) {
	e := &Engine{Log: newTestRing(50)}
	e.record(errors.New("something went wrong"))

	errs := e.Log.Errors(0)
	if len(errs) != 1 || errs[0].Step != model.StepNone {
		t.Fatalf("unexpected journal: %+v", errs)
	}
	if e.Log.LastError() == nil {
		t.Fatal("a plain error must still raise the banner")
	}
}

func TestRecordIgnoresNil(t *testing.T) {
	e := &Engine{Log: newTestRing(10)}
	e.record(nil)
	if len(e.Log.Errors(0)) != 0 {
		t.Fatal("nil must record nothing")
	}
}

func TestTunnelHintNamesTheRightPackage(t *testing.T) {
	s := &model.Settings{HevBin: "/usr/bin/hev-socks5-tunnel"}
	cases := []struct {
		err  string
		want string
	}{
		{"/dev/net/tun is missing: install kmod-tun", "kmod-tun"},
		{`exec: "hev-socks5-tunnel": executable file not found in $PATH`, "hev-socks5-tunnel"},
		{"device xwrt0 did not appear within 5s", "never created the device"},
	}
	for _, c := range cases {
		err := errors.New(c.err)
		got := tunnelHint(fail(model.StepTunnel, "tunnel.start", err), err, s)
		if !strings.Contains(got.hint, c.want) {
			t.Errorf("tunnelHint(%q) = %q, want it to mention %q", c.err, got.hint, c.want)
		}
		if got.hintCode == "" {
			t.Errorf("tunnelHint(%q) gave a hint with no code to translate it by", c.err)
		}
	}
	unknown := errors.New("some unrelated failure")
	if got := tunnelHint(fail(model.StepTunnel, "tunnel.start", unknown), unknown, s); got.hint != "" {
		t.Error("an unrecognised failure should get no hint rather than a wrong one")
	}
}

// The hint after "nothing passes through the tunnel" must say what was
// observed, not what is most often true.
//
// It used to name the pinned certificate whenever one was set, on the grounds
// that a renewed certificate breaks a pin while everything else still looks
// healthy. That reasoning is sound and the rule built on it was still wrong,
// because the same silence is produced by a name that will not resolve, a
// server that is not answering, and a credential the far end stopped
// accepting. On a router whose resolver points into the tunnel, a failed
// connect breaks the lookup too — so "could not even look" was the ordinary
// outcome and "the certificate changed" was the ordinary answer to it. Two
// hours went into a certificate that had never changed.
func TestNoDataHintSaysWhatWasObserved(t *testing.T) {
	hintFor := func(p *model.Profile, g *model.Group, l *pinLook) *stepError {
		return noDataHint(fail(model.StepCore, "core.no_data", errors.New("timeout")), p, g, l)
	}
	pinned := &model.Profile{ID: "p1", PinnedCert: "aa"}

	// A handshake happened and the fingerprint really differs.
	changed := hintFor(pinned, nil, &pinLook{Changed: true, Previous: "aa"})
	if !strings.Contains(changed.hint, "pins") || !strings.Contains(changed.hint, "fetch-cert p1") {
		t.Errorf("a confirmed pin change does not name the pin or the fix: %q", changed.hint)
	}
	// The profile id travels as an argument, not baked into the sentence, or
	// the translated hint would name no profile at all.
	if changed.hintCode != "hint.pinned_cert" || len(changed.hintArgs) != 1 ||
		changed.hintArgs[0] != "p1" {
		t.Errorf("the pin hint does not carry the profile id for translation: %+v", changed)
	}

	// The name never became an address. This is the case that was being
	// misreported, and the one with a completely different fix.
	unresolved := hintFor(pinned, nil, &pinLook{Unreachable: true, Unresolved: true,
		Err: errors.New("i/o timeout")})
	if unresolved.hintCode != "hint.server_unresolved" {
		t.Errorf("a name that would not resolve is reported as %q", unresolved.hintCode)
	}
	if strings.Contains(unresolved.hint, "pins the server's certificate") {
		t.Errorf("a DNS failure is still being blamed on the certificate: %q", unresolved.hint)
	}

	// Resolved, but nothing answered.
	unreachable := hintFor(pinned, nil, &pinLook{Unreachable: true,
		Err: errors.New("connection refused")})
	if unreachable.hintCode != "hint.server_unreachable" {
		t.Errorf("an unreachable server is reported as %q", unreachable.hintCode)
	}
	if strings.Contains(unreachable.hint, "pins the server's certificate") {
		t.Errorf("an unreachable server is still being blamed on the certificate: %q",
			unreachable.hint)
	}

	// Looked, and the certificate is the one pinned. Then the pin is the one
	// thing that has been ruled out, and saying it is the problem is worse
	// than saying nothing.
	same := hintFor(pinned, nil, &pinLook{Changed: false})
	if same.hintCode == "hint.pinned_cert" {
		t.Error("the certificate matched and the hint still blames the pin")
	}

	if h := hintFor(&model.Profile{ID: "p2"}, nil, nil); strings.Contains(h.hint, "pins") {
		t.Errorf("a profile with no pin should not be told about pins: %q", h.hint)
	}

	if h := hintFor(nil, &model.Group{ID: "g1"}, nil); !strings.Contains(h.hint, "member") {
		t.Errorf("a group's hint should talk about its members: %q", h.hint)
	}
}

// A step that only forwards someone else's failure must forward its name too.
// Without this, the DNS step's message translates to "%s" wrapped around an
// English sentence — which is exactly the half-translated error box the whole
// scheme exists to avoid.
func TestATaggedCauseKeepsItsName(t *testing.T) {
	inner := fault.Tagf("dns.core_not_answering", []any{15353, errors.New("timeout")},
		"the core is not answering DNS on port %d: %w", 15353, errors.New("timeout"))

	se := fail(model.StepDNS, "dns.apply", inner)

	if se.code != "dns.core_not_answering" {
		t.Fatalf("the cause's name was dropped: %q", se.code)
	}
	if len(se.args) != 2 || se.args[0] != "15353" {
		t.Fatalf("the cause's values were dropped: %q", se.args)
	}
	// And the English is still the cause's own sentence, unchanged.
	if !strings.Contains(se.Error(), "not answering DNS on port 15353") {
		t.Fatalf("the English message changed: %q", se.Error())
	}
	// errors.Is has to keep working through both wrappings.
	if !errors.Is(se, inner) {
		t.Fatal("the cause is no longer matchable through the step error")
	}
}

// The reverse: a step with something of its own to say keeps its own name,
// even when the cause happens to carry one.
func TestAStepWithItsOwnSentenceKeepsIt(t *testing.T) {
	inner := fault.Tagf("fw.none_found", nil, "no supported firewall found")
	se := fail(model.StepFirewall, "fw.apply", "nftables", inner)
	if se.code != "fw.apply" {
		t.Fatalf("the step's own name was overwritten by its cause: %q", se.code)
	}
}
