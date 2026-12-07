package daemon

import (
	"context"
	"encoding/json"
	"os"
	"os/exec"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"time"
)

// The line log: when the upstream line went quiet, when it came back, and when
// the VPN was lost and got back — one line each, with the radio's signal at
// that moment where the modem can say, in a file that survives a reboot.
//
// The system log could not answer "how often does the line drop, and when".
// On the device that asked, it held about an hour: the core's DNS failures
// during an outage filled it and pushed out everything before. These events
// are rare (a handful a day on a bad line, none on a good one), so writing
// them to flash costs nothing that matters, and the file is cut to its last
// lineLogKeep lines.

// LineLogPath is where the line log lives. A variable so tests write elsewhere;
// exported so `xwrt line-log` can read it without the daemon.
var LineLogPath = "/etc/xwrt-line.log"

const lineLogKeep = 500

var lineLogMu sync.Mutex

// noteLineAsync runs a note off the caller's goroutine. A seam: the signal is
// read from the modem, which can take seconds, and callers hold the engine
// lock.
var noteLineAsync = func(f func()) { go f() }

// lineSignal says what the radio looks like, or "" when it cannot be asked.
// A seam: tests have no modem.
var lineSignal = func(iface string) string {
	if iface == "" || strings.ContainsAny(iface, " /;'\"") {
		return ""
	}
	uci := func(opt string) string {
		out, err := exec.Command("uci", "-q", "get", "network."+iface+"."+opt).Output()
		if err != nil {
			return ""
		}
		return strings.TrimSpace(string(out))
	}
	if uci("proto") != "qmi" {
		return ""
	}
	dev := uci("device")
	if !strings.HasPrefix(dev, "/dev/") {
		return ""
	}
	ctx, cancel := context.WithTimeout(context.Background(), 4*time.Second)
	defer cancel()
	out, err := exec.CommandContext(ctx, "uqmi", "-s", "-d", dev, "--get-signal-info").Output()
	if err != nil {
		return ""
	}
	return formatSignal(out)
}

// formatSignal turns uqmi's signal report into "lte rsrp=-89 rsrq=-14 snr=-6".
func formatSignal(raw []byte) string {
	// Anything that is not uqmi's JSON leaves the map empty, and says nothing.
	var sig map[string]any
	_ = json.Unmarshal(raw, &sig)
	var parts []string
	if t, ok := sig["type"].(string); ok && t != "" {
		parts = append(parts, t)
	}
	for _, k := range []string{"rsrp", "rsrq", "snr", "rssi"} {
		if v, ok := sig[k].(float64); ok {
			// uqmi reports snr as -1.2000000000000002; one decimal is what
			// the modem measures.
			parts = append(parts, k+"="+strconv.FormatFloat(v, 'f', -1, 32))
		}
	}
	return strings.Join(parts, " ")
}

// noteLine records an event in the line log, with the signal of the upstream
// interface iface (its OpenWrt name, as netenv.Env.WANInterface has it).
func noteLine(iface, event string) {
	at := clockNow().In(lineZone())
	noteLineAsync(func() {
		line := at.Format("2006-01-02 15:04:05 -07") + "  " + event
		if sig := lineSignal(iface); sig != "" {
			line += "  [" + sig + "]"
		}
		appendLineLog(line)
	})
}

// lineZone is the device's time zone, so the line log reads in the time the
// person reading it lives in.
//
// Go cannot see it on OpenWrt: there is no zoneinfo, and the zone is a POSIX
// rule in /etc/TZ ("<+03>-3"), which Go's TZ handling does not parse. Every
// other log line here is in UTC for that reason. This one is read by people
// asking "when does my line drop", so the simple, common case — a fixed offset
// with no daylight saving rule — is parsed here; anything else stays UTC, and
// the offset printed with every line says which it is.
var lineZone = func() *time.Location {
	b, err := os.ReadFile("/etc/TZ")
	if err != nil {
		return time.UTC
	}
	return posixZone(strings.TrimSpace(string(b)))
}

// posixZone parses a POSIX TZ rule with a fixed offset: "<+03>-3", "EET-2",
// "UTC0". A rule with daylight saving in it is not attempted.
func posixZone(rule string) *time.Location {
	m := posixFixed.FindStringSubmatch(rule)
	if m == nil {
		return time.UTC
	}
	h, _ := strconv.Atoi(m[2])
	mins := 0
	if m[3] != "" {
		mins, _ = strconv.Atoi(m[3])
	}
	// POSIX counts west of Greenwich as positive: "-3" is three hours east.
	off := -(h*3600 + mins*60)
	if strings.HasPrefix(m[2], "-") {
		off = -h*3600 + mins*60
	}
	return time.FixedZone(strings.Trim(m[1], "<>"), off)
}

var posixFixed = regexp.MustCompile(`^(<[^>]+>|[A-Za-z]{3,})([+-]?\d{1,2})(?::(\d{2}))?$`)

// appendLineLog adds a line and keeps the file to its last lineLogKeep lines.
func appendLineLog(line string) {
	lineLogMu.Lock()
	defer lineLogMu.Unlock()
	var lines []string
	if b, err := os.ReadFile(LineLogPath); err == nil {
		for _, l := range strings.Split(strings.TrimRight(string(b), "\n"), "\n") {
			if l != "" {
				lines = append(lines, l)
			}
		}
	}
	lines = append(lines, line)
	if len(lines) > lineLogKeep {
		lines = lines[len(lines)-lineLogKeep:]
	}
	tmp := LineLogPath + ".tmp"
	if err := os.WriteFile(tmp, []byte(strings.Join(lines, "\n")+"\n"), 0o644); err != nil {
		return
	}
	_ = os.Rename(tmp, LineLogPath)
}
