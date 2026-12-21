package stats

import (
	"fmt"
	"maps"
	"reflect"
	"slices"
	"testing"
	"time"

	"github.com/mjaniszew/mikroarm5-dashboards/internal/routeros"
)

// lowerCap sets *v to n for the test and restores it afterwards.
func lowerCap(t *testing.T, v *int, n int) {
	t.Helper()
	old := *v
	*v = n
	t.Cleanup(func() { *v = old })
}

func keysOf[V any](m map[string]V) []string { return slices.Sorted(maps.Keys(m)) }

func keepSet(keys ...string) func(string) bool {
	return func(k string) bool { return slices.Contains(keys, k) }
}

func TestCapDaily(t *testing.T) {
	mk := func() map[string]map[string]Bytes {
		return map[string]map[string]Bytes{
			"a": {"2026-12-01": {Rx: 1}, "2026-12-10": {Rx: 1}}, // last seen 12-10
			"b": {"2026-12-05": {Rx: 1}},
			"c": {"2026-12-05": {Rx: 1}}, // ties with b, evicted after b
			"d": {"2026-12-15": {Rx: 1}},
			"e": {"2026-12-01": {Rx: 1}}, // oldest
		}
	}
	for _, tc := range []struct {
		name string
		n    int
		keep func(string) bool
		want []string
	}{
		{"under cap", 5, nil, []string{"a", "b", "c", "d", "e"}},
		{"over cap", 3, nil, []string{"a", "c", "d"}},
		{"tie by key", 2, nil, []string{"a", "d"}},
		{"kept oldest survives", 2, keepSet("e"), []string{"d", "e"}},
		{"only kept left", 1, keepSet("b", "e"), []string{"b", "e"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			m := mk()
			n := capDaily(m, tc.n, tc.keep)
			if got := keysOf(m); !reflect.DeepEqual(got, tc.want) {
				t.Errorf("keys = %v, want %v", got, tc.want)
			}
			if n != 5-len(tc.want) {
				t.Errorf("removed = %d, want %d", n, 5-len(tc.want))
			}
		})
	}
}

func TestCapPorts(t *testing.T) {
	mk := func() map[string]PortSeen {
		return map[string]PortSeen{
			"a": {Port: "p", Day: "2026-12-10"},
			"b": {Port: "p", Day: "2026-12-05"},
			"c": {Port: "p", Day: "2026-12-05"},
			"d": {Port: "p", Day: "2026-12-15"},
			"e": {Port: "p", Day: "2026-12-01"},
		}
	}
	for _, tc := range []struct {
		name string
		n    int
		keep func(string) bool
		want []string
	}{
		{"under cap", 5, nil, []string{"a", "b", "c", "d", "e"}},
		{"over cap", 3, nil, []string{"a", "c", "d"}},
		{"tie by key", 2, nil, []string{"a", "d"}},
		{"kept oldest survives", 2, keepSet("e"), []string{"d", "e"}},
		{"only kept left", 1, keepSet("b", "e"), []string{"b", "e"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			m := mk()
			n := capPorts(m, tc.n, tc.keep)
			if got := keysOf(m); !reflect.DeepEqual(got, tc.want) {
				t.Errorf("keys = %v, want %v", got, tc.want)
			}
			if n != 5-len(tc.want) {
				t.Errorf("removed = %d, want %d", n, 5-len(tc.want))
			}
		})
	}
}

// hourClients is a client table with count new MACs for hour h, each with a
// bound lease, a bridge host entry and one connection with traffic.
func hourClients(h, count int) routeros.ClientData {
	var d routeros.ClientData
	for i := range count {
		mac := fmt.Sprintf("02:00:00:%02X:%02X:%02X", h>>8, h&0xff, i)
		ip := fmt.Sprintf("10.%d.%d.%d", h>>8, h&0xff, i+1)
		d.Leases = append(d.Leases, routeros.Lease{MAC: mac, Address: ip, Status: "bound"})
		d.Hosts = append(d.Hosts, routeros.BridgeHost{MAC: mac, Port: "ether2", VID: 1})
		d.Conns = append(d.Conns, conn(fmt.Sprintf("*%d-%d", h, i), ip, "1.1.1.1", 100, 1000))
	}
	return d
}

// checkDayKeys fails when a day key lies outside [now-29d, now+1d].
func checkDayKeys(t *testing.T, now time.Time, p Persisted) {
	t.Helper()
	cutoff := now.AddDate(0, 0, -(keepDays - 1)).Format(dayFormat)
	latest := now.AddDate(0, 0, 1).Format(dayFormat)
	bad := func(d string) bool { return d < cutoff || d > latest }
	for _, m := range []map[string]map[string]Bytes{p.Daily, p.ClientDaily} {
		for k, days := range m {
			for d := range days {
				if bad(d) {
					t.Fatalf("%s: day %s outside [%s, %s]", k, d, cutoff, latest)
				}
			}
		}
	}
	for k, ps := range p.ClientPorts {
		if bad(ps.Day) {
			t.Fatalf("%s: port day %s outside [%s, %s]", k, ps.Day, cutoff, latest)
		}
	}
}

// Rotating MACs (20 new ones every hour for 60 days) never grow the
// MAC-keyed maps past their caps, and current clients are always kept.
func TestClientMapsBoundedOverLongRun(t *testing.T) {
	lowerCap(t, &maxClientMACs, 100)
	lowerCap(t, &maxClientPorts, 150)
	const perHour = 20
	e := newEnv(t, eth(0, 0))
	for h := range 60 * 24 {
		e.c.setClients(hourClients(h, perHour), nil)
		e.tick(t, time.Hour)
		p := e.st.Export()
		if len(p.ClientDaily) > maxClientMACs || len(p.ClientPorts) > maxClientPorts || len(p.ClientLastSeen) > maxClientMACs {
			t.Fatalf("hour %d: %d MACs, %d ports, %d last seen", h, len(p.ClientDaily), len(p.ClientPorts), len(p.ClientLastSeen))
		}
		for _, l := range hourClients(h, perHour).Leases {
			if _, ok := p.ClientPorts[l.MAC]; !ok {
				t.Fatalf("hour %d: current client %s port evicted", h, l.MAC)
			}
			if _, ok := p.ClientLastSeen[l.MAC]; !ok {
				t.Fatalf("hour %d: current client %s last seen evicted", h, l.MAC)
			}
			if _, ok := p.ClientDaily[l.MAC]; h > 0 && !ok {
				t.Fatalf("hour %d: current client %s history evicted", h, l.MAC)
			}
		}
		if h%24 == 23 {
			checkDayKeys(t, e.now, p)
		}
	}
	// ports of MACs evicted from ClientLastSeen are forgotten (never seen, no
	// lease), so ClientPorts stays below its cap
	if p := e.st.Export(); len(p.ClientDaily) != maxClientMACs {
		t.Errorf("cap not reached: %d MACs, %d ports", len(p.ClientDaily), len(p.ClientPorts))
	}
}

// 400 dynamic interfaces (e.g. PPPoE server sessions) over time never grow
// Daily past maxDailyIfaces; interfaces in the current poll are kept.
func TestDailyIfacesBounded(t *testing.T) {
	lowerCap(t, &maxDailyIfaces, 50)
	e := newEnv(t, eth(0, 0))
	dyn := func(k int) string { return fmt.Sprintf("<pppoe-u%d>", k) }
	for i := range 402 {
		// dyn(k) is up for ticks k..k+2 with a growing counter, so it gets
		// traffic on its second and third tick.
		ifaces := []routeros.Interface{eth(uint64(i)*1000, 0)}
		for k := max(0, i-2); k <= i && k < 400; k++ {
			ifaces = append(ifaces, routeros.Interface{Name: dyn(k), Type: "pppoe-in", Running: true,
				RxBytes: uint64(i-k+1) * 1000, TxBytes: 10})
		}
		e.c.mu.Lock()
		e.c.ifaces = ifaces
		e.c.mu.Unlock()
		e.tick(t, time.Hour)
		d := e.st.Export().Daily
		if len(d) > maxDailyIfaces {
			t.Fatalf("tick %d: %d interfaces in Daily", i, len(d))
		}
		for _, in := range ifaces {
			if _, ok := d[in.Name]; !ok && in.RxBytes > 1000 {
				t.Fatalf("tick %d: current interface %s evicted", i, in.Name)
			}
		}
	}
	if d := e.st.Export().Daily; len(d) != maxDailyIfaces {
		t.Errorf("cap not reached: %d interfaces", len(d))
	}
}
