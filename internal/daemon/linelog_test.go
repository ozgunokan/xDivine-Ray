package daemon

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"xwrt/internal/model"
)

// The line log (see linelog.go): rare events, kept across reboots, cut to its
// last lineLogKeep lines.

func useLineLog(t *testing.T) string {
	t.Helper()
	old := LineLogPath
	LineLogPath = filepath.Join(t.TempDir(), "line.log")
	t.Cleanup(func() { LineLogPath = old })
	return LineLogPath
}

func readLineLog(t *testing.T) []string {
	t.Helper()
	b, err := os.ReadFile(LineLogPath)
	if err != nil {
		return nil
	}
	return strings.Split(strings.TrimRight(string(b), "\n"), "\n")
}

func TestTheLineLogKeepsItsLastLines(t *testing.T) {
	useLineLog(t)
	for i := 0; i < lineLogKeep+7; i++ {
		appendLineLog("event " + itoaT(i))
	}
	got := readLineLog(t)
	if len(got) != lineLogKeep {
		t.Fatalf("%d lines kept, want %d", len(got), lineLogKeep)
	}
	if got[0] != "event 7" || got[len(got)-1] != "event "+itoaT(lineLogKeep+6) {
		t.Fatalf("kept %q .. %q", got[0], got[len(got)-1])
	}
}

// A file longer than the limit (an older build, an edit by hand) is cut back
// to it, not trimmed one line per event.
func TestAnOversizedLineLogIsCutBack(t *testing.T) {
	path := useLineLog(t)
	var b strings.Builder
	for i := 0; i < lineLogKeep+50; i++ {
		b.WriteString("old " + itoaT(i) + "\n")
	}
	if err := os.WriteFile(path, []byte(b.String()), 0o644); err != nil {
		t.Fatal(err)
	}
	appendLineLog("new")
	got := readLineLog(t)
	if len(got) != lineLogKeep || got[len(got)-1] != "new" {
		t.Fatalf("%d lines after one append to an oversized log; last %q", len(got), got[len(got)-1])
	}
}

func itoaT(n int) string {
	if n == 0 {
		return "0"
	}
	s := ""
	for n > 0 {
		s = string(rune('0'+n%10)) + s
		n /= 10
	}
	return s
}

func TestALineNoteCarriesTimeAndSignal(t *testing.T) {
	useLineLog(t)
	oldNow, oldSig, oldZone := clockNow, lineSignal, lineZone
	t.Cleanup(func() { clockNow, lineSignal, lineZone = oldNow, oldSig, oldZone })
	clockNow = func() time.Time { return time.Date(2026, 12, 7, 17, 44, 0, 0, time.UTC) }
	lineZone = func() *time.Location { return posixZone("<+03>-3") }
	var asked string
	lineSignal = func(iface string) string { asked = iface; return "lte rsrp=-89 snr=-6" }

	noteLine("lte", "line stopped answering")

	got := readLineLog(t)
	want := "2026-12-07 20:44:00 +03  line stopped answering  [lte rsrp=-89 snr=-6]"
	if len(got) != 1 || got[0] != want {
		t.Fatalf("got %q, want %q", got, want)
	}
	if asked != "lte" {
		t.Fatalf("the signal was asked of %q", asked)
	}
}

func TestNoSignalNoBrackets(t *testing.T) {
	useLineLog(t)
	noteLine("", "something")
	if got := readLineLog(t); len(got) != 1 || strings.Contains(got[0], "[") {
		t.Fatalf("got %q", got)
	}
}

func TestSignalIsFormattedFromUqmi(t *testing.T) {
	got := formatSignal([]byte(`{"type":"lte","rssi":-56,"rsrq":-14,"rsrp":-89,"snr":-6}`))
	if got != "lte rsrp=-89 rsrq=-14 snr=-6 rssi=-56" {
		t.Fatalf("got %q", got)
	}
	if formatSignal([]byte("not json")) != "" {
		t.Fatal("garbage was formatted")
	}
	// What uqmi really sends for a fractional SNR.
	if got := formatSignal([]byte(`{"snr":-1.2000000000000002}`)); got != "snr=-1.2" {
		t.Fatalf("got %q", got)
	}
}

func TestPosixZones(t *testing.T) {
	at := time.Date(2026, 12, 7, 12, 0, 0, 0, time.UTC)
	for rule, want := range map[string]string{
		"<+03>-3":                    "15:00 +0300",
		"EET-2":                      "14:00 +0200",
		"UTC0":                       "12:00 +0000",
		"EST5":                       "07:00 -0500",
		"<+0530>-5:30":               "17:30 +0530",
		"<-0330>3:30":                "08:30 -0330",
		"CET-1CEST,M3.5.0,M10.5.0/3": "12:00 +0000", // daylight saving: not attempted
		"":                           "12:00 +0000",
	} {
		if got := at.In(posixZone(rule)).Format("15:04 -0700"); got != want {
			t.Errorf("%q: got %s, want %s", rule, got, want)
		}
	}
}

// The outage and the recovery both land in the log.
func TestLosingAndRegainingTheVPNIsLogged(t *testing.T) {
	useLineLog(t)
	e, _ := guardEngine(t, func(s *model.Settings) { s.Enabled = true })
	_ = e.Connect("p1")
	got := readLineLog(t)
	if len(got) != 1 || !strings.Contains(got[0], "VPN connection lost") {
		t.Fatalf("after a lost connection the line log says %q", got)
	}

	// The loop's end, connected.
	e.connected = true
	e.keepTrying()
	got = readLineLog(t)
	if len(got) != 2 || !strings.Contains(got[1], "VPN reconnected") {
		t.Fatalf("after reconnecting the line log says %q", got)
	}
}

func TestTheLineComingUpIsLogged(t *testing.T) {
	useLineLog(t)
	e, _ := guardEngine(t, func(s *model.Settings) { s.Enabled = true })
	_ = e.UpstreamChanged("lte")
	got := readLineLog(t)
	if len(got) < 1 || !strings.Contains(strings.Join(got, "\n"), "lte came up") {
		t.Fatalf("the line log says %q", got)
	}
}
