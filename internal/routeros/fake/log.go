package fake

import (
	"fmt"
	"time"
)

// maxLogLines matches the RouterOS default memory-lines of the memory log.
const maxLogLines = 1000

// logLine is one /log row.
type logLine struct{ id, time, topics, message string }

// logSamples is the rotation of messages the fake log is made of.
var logSamples = [][2]string{
	{"system,info,account", "user admin logged in from 12.0.0.1 via winbox"},
	{"dhcp,info", "default_lan_dhcp assigned 12.0.1.10 for 02:00:00:00:00:01 laptop"},
	{"interface,info", "ether3_ap link up (speed 1G, full duplex)"},
	{"wireless,info", "02:00:00:00:00:02@wifi1: connected, signal strength -58"},
	{"system,error,critical", "login failure for user admin from 203.0.113.7 via ssh"},
	{"firewall,warning", "input: in:wan_eth1 out:(unknown 0), proto TCP (SYN), 203.0.113.7:40000->12.0.0.1:22, len 60"},
	{"dhcp,info", "default_lan_dhcp deassigned 12.0.1.10 for 02:00:00:00:00:01 laptop"},
	{"system,info,account", "user admin logged out from 12.0.0.1 via winbox"},
	{"script,info", "backup done"},
	{"interface,info", "ether3_ap link down"},
}

// seedLog fills the log with 30 lines one minute apart, ending now.
// Callers hold r.mu.
func (r *Router) seedLog() {
	now := r.now()
	for i := 30; i > 0; i-- {
		r.appendLog(now.Add(-time.Duration(i) * time.Minute))
	}
}

// appendLog adds the next sample line at t, dropping the oldest line over
// maxLogLines. Callers hold r.mu.
func (r *Router) appendLog(t time.Time) {
	s := logSamples[r.nextLog%len(logSamples)]
	r.logs = append(r.logs, logLine{id: fmt.Sprintf("*%X", 0x2000+r.nextLog),
		time: t.Format(time.DateTime), topics: s[0], message: s[1]})
	r.nextLog++
	if n := len(r.logs) - maxLogLines; n > 0 {
		r.logs = append(r.logs[:0], r.logs[n:]...)
	}
}

// logBody renders /log like RouterOS (extra-info included; the client
// asks for a proplist, which the fake ignores).
func (r *Router) logBody() []map[string]string {
	list := make([]map[string]string, 0, len(r.logs))
	for _, l := range r.logs {
		list = append(list, map[string]string{".id": l.id, "time": l.time, "topics": l.topics,
			"message": l.message, "extra-info": ""})
	}
	return list
}

// FillLog replaces the log with n lines (at most the 1000-line buffer), ten
// seconds apart and ending now, so that every Advance drops the oldest line
// like a full router buffer.
func (r *Router) FillLog(n int) {
	r.mu.Lock()
	defer r.mu.Unlock()
	n = min(n, maxLogLines)
	r.logs = r.logs[:0]
	now := r.now()
	for i := n; i > 0; i-- {
		r.appendLog(now.Add(-time.Duration(i) * 10 * time.Second))
	}
}
