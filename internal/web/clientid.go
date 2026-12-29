package web

import (
	"encoding/hex"
	"strings"
)

var macSeparators = strings.NewReplacer(":", "", "-", "")

// clientID is the URL id of a client: its MAC as 12 lower-case hex digits.
func clientID(mac string) string { return strings.ToLower(macSeparators.Replace(mac)) }

// parseClientID turns an id (12 hex digits, ':' or '-' separators allowed)
// into the upper-case colon MAC used by stats.
func parseClientID(id string) (string, bool) {
	h := strings.ToUpper(macSeparators.Replace(id))
	if len(h) != 12 {
		return "", false
	}
	if _, err := hex.DecodeString(h); err != nil {
		return "", false
	}
	var b strings.Builder
	for i := 0; i < 12; i += 2 {
		if i > 0 {
			b.WriteByte(':')
		}
		b.WriteString(h[i : i+2])
	}
	return b.String(), true
}
