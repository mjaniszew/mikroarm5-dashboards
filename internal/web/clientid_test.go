package web

import "testing"

func TestClientID(t *testing.T) {
	if got := clientID("02:00:00:00:0A:01"); got != "020000000a01" {
		t.Fatalf("clientID %q", got)
	}
	for _, in := range []string{"020000000a01", "020000000A01", "02:00:00:00:0a:01", "02-00-00-00-0A-01"} {
		if got, ok := parseClientID(in); !ok || got != "02:00:00:00:0A:01" {
			t.Errorf("parseClientID(%q) = %q, %v", in, got, ok)
		}
	}
	for _, in := range []string{"", "02000000000", "0200000000011", "zz0000000001", "02:00:00:00:0a:01/x"} {
		if got, ok := parseClientID(in); ok {
			t.Errorf("parseClientID(%q) accepted as %q", in, got)
		}
	}
}
