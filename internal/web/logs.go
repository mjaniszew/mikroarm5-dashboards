package web

import (
	"net/http"
	"strings"

	"github.com/mjaniszew/mikroarm5-dashboards/internal/routeros"
)

// maxLogs bounds one /api/logs response (newest kept): RouterOS memory
// logging defaults to 1000 lines but allows up to 65535.
const maxLogs = 5000

// maxLogQuery bounds the search text, in bytes.
const maxLogQuery = 200

type logJSON struct {
	ID      string `json:"id"`
	Time    string `json:"time"`    // as the router reports it
	Topics  string `json:"topics"`  // WinBox style: "system, info, account"
	Message string `json:"message"` // untrusted text: render as text only
	Level   string `json:"level"`   // "error", "warning" or ""; row colour
}

type logsJSON struct {
	Logs          []logJSON `json:"logs"`      // oldest first
	Total         int       `json:"total"`     // entries on the router, before filtering
	Truncated     bool      `json:"truncated"` // more matches than maxLogs
	NextRefreshMs int64     `json:"nextRefreshMs"`
}

func logLevel(topics []string) string {
	level := ""
	for _, t := range topics {
		switch t {
		case "error", "critical":
			return "error"
		case "warning":
			level = "warning"
		}
	}
	return level
}

// filterLogs keeps the entries whose message contains q, ignoring case, in
// router order, and at most the newest maxLogs of them.
func filterLogs(in []routeros.LogEntry, q string) ([]logJSON, bool) {
	q = strings.ToLower(q)
	out := make([]logJSON, 0, min(len(in), maxLogs))
	for _, e := range in {
		if q != "" && !strings.Contains(strings.ToLower(e.Message), q) {
			continue
		}
		out = append(out, logJSON{ID: e.ID, Time: e.Time, Topics: strings.Join(e.Topics, ", "),
			Message: e.Message, Level: logLevel(e.Topics)})
	}
	if len(out) > maxLogs {
		return out[len(out)-maxLogs:], true
	}
	return out, false
}

// apiLogs reads the router log on every request: logs are never stored,
// and the router is only asked while someone has the Logs page open.
func (s *server) apiLogs(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	q := strings.TrimSpace(r.URL.Query().Get("q"))
	if len(q) > maxLogQuery {
		jsonError(w, http.StatusBadRequest, "search text too long")
		return
	}
	entries, err := s.logs.Logs(r.Context())
	if err != nil {
		s.log.Warn("read router log failed", "err", err)
		jsonError(w, http.StatusBadGateway, err.Error())
		return
	}
	out, truncated := filterLogs(entries, q)
	writeJSON(w, 200, logsJSON{Logs: out, Total: len(entries), Truncated: truncated,
		NextRefreshMs: nextRefresh(s.st.Snapshot().UpdatedAt, s.now(), s.poll).Milliseconds()})
}
