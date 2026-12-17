package stats

import (
	"reflect"
	"testing"
	"time"

	"github.com/mjaniszew/mikroarm5-dashboards/internal/routeros"
)

var wanIfaces = map[string]bool{"wan_eth1": true, "pppoe-out1": true, "lte1": true, "ether1": true}

func TestRouteIface(t *testing.T) {
	cases := []struct {
		name string
		r    routeros.Route
		want string
	}{
		{"immediate-gw with %iface", routeros.Route{Gateway: "192.168.2.1", ImmediateGW: "192.168.2.1%wan_eth1"}, "wan_eth1"},
		{"immediate-gw is iface", routeros.Route{Gateway: "10.0.0.1", ImmediateGW: "pppoe-out1"}, "pppoe-out1"},
		{"gateway is iface", routeros.Route{Gateway: "pppoe-out1"}, "pppoe-out1"},
		{"gateway with %iface", routeros.Route{Gateway: "10.0.0.1%ether1"}, "ether1"},
		{"vrf-interface", routeros.Route{Gateway: "10.1.1.1", VRFInterface: "lte1"}, "lte1"},
		{"unresolved recursive", routeros.Route{Gateway: "1.1.1.1"}, ""},
		{"unknown after % falls through", routeros.Route{Gateway: "lte1", ImmediateGW: "10.0.0.1%nope"}, "lte1"},
		{"immediate-gw wins over gateway", routeros.Route{Gateway: "pppoe-out1", ImmediateGW: "10.0.0.1%wan_eth1"}, "wan_eth1"},
		{"unknown everywhere", routeros.Route{Gateway: "x%nope", ImmediateGW: "nope", VRFInterface: "nope"}, ""},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			if got := routeIface(c.r, wanIfaces); got != c.want {
				t.Errorf("got %q want %q", got, c.want)
			}
		})
	}
}

func TestRouteMemoryResolve(t *testing.T) {
	m := routeMemory{}
	r1 := routeros.Route{ID: "*1", Gateway: "1.1.1.1", ImmediateGW: "192.168.2.1%wan_eth1", Active: true}
	r2 := routeros.Route{ID: "*2", Gateway: "pppoe-out1", Active: true}
	r3 := routeros.Route{ID: "*3", Gateway: "lte1", Disabled: true}
	r4 := routeros.Route{ID: "*4", Gateway: "8.8.8.8"} // never mapped
	got := m.resolve([]routeros.Route{r1, r2, r3, r4}, wanIfaces)
	want := map[string][]routeros.Route{"wan_eth1": {r1}, "pppoe-out1": {r2}}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("first: %v", got)
	}
	if !reflect.DeepEqual(m, routeMemory{"*1": "wan_eth1", "*2": "pppoe-out1"}) {
		t.Fatalf("memory: %v", m)
	}
	// *1 becomes unresolved (immediate-gw empty), *2 disappears.
	r1b := routeros.Route{ID: "*1", Gateway: "1.1.1.1", Inactive: true}
	got = m.resolve([]routeros.Route{r1b}, wanIfaces)
	if !reflect.DeepEqual(got, map[string][]routeros.Route{"wan_eth1": {r1b}}) {
		t.Fatalf("second: %v", got)
	}
	if !reflect.DeepEqual(m, routeMemory{"*1": "wan_eth1"}) {
		t.Fatalf("pruned memory: %v", m)
	}
	// A disabled route is dropped from the result but keeps its memory entry.
	r1c := routeros.Route{ID: "*1", Gateway: "1.1.1.1", Disabled: true}
	if got = m.resolve([]routeros.Route{r1c}, wanIfaces); len(got) != 0 {
		t.Fatalf("disabled: %v", got)
	}
	if !reflect.DeepEqual(m, routeMemory{"*1": "wan_eth1"}) {
		t.Fatalf("disabled memory: %v", m)
	}
}

func TestEvalWAN(t *testing.T) {
	up := routeros.Interface{Name: "wan_eth1", Running: true}
	dhcp := func(status string) []routeros.DHCPClient {
		return []routeros.DHCPClient{{Interface: "wan_eth1", Status: status}}
	}
	inactive := routeros.Route{ID: "*1", Inactive: true}
	active := routeros.Route{ID: "*2", Active: true}
	standby := routeros.Route{ID: "*3"}
	cases := []struct {
		name   string
		ifc    routeros.Interface
		dhcp   []routeros.DHCPClient
		routes []routeros.Route
		extra  bool
		online bool
		reason string
	}{
		{"disabled", routeros.Interface{Name: "wan_eth1", Disabled: true, Running: true}, nil, nil, true, false, ReasonDisabled},
		{"not running", routeros.Interface{Name: "wan_eth1"}, nil, nil, true, false, ReasonLinkDown},
		{"dhcp searching", up, dhcp("searching..."), nil, true, false, ReasonNoLease},
		{"dhcp requesting", up, dhcp("requesting..."), nil, true, false, ReasonNoLease},
		{"dhcp stopped", up, dhcp("stopped"), nil, true, false, ReasonNoLease},
		{"dhcp error", up, dhcp("error"), nil, true, false, ReasonNoLease},
		{"dhcp renewing", up, dhcp("renewing..."), nil, true, true, ""},
		{"dhcp rebinding", up, dhcp("rebinding..."), nil, true, true, ""},
		{"dhcp unknown", up, dhcp("weird"), nil, true, true, ""},
		{"dhcp bound", up, dhcp("bound"), nil, true, true, ""},
		{"dhcp client disabled", up, []routeros.DHCPClient{{Interface: "wan_eth1", Status: "searching...", Disabled: true}}, nil, true, true, ""},
		{"dhcp other iface", up, []routeros.DHCPClient{{Interface: "ether1", Status: "searching..."}}, nil, true, true, ""},
		{"all routes inactive", up, dhcp("bound"), []routeros.Route{inactive, inactive}, true, false, ReasonGateway},
		{"one of two inactive", up, nil, []routeros.Route{inactive, active}, true, true, ""},
		{"standby only", up, nil, []routeros.Route{standby}, true, true, ""},
		{"no routes link decides", up, nil, nil, true, true, ""},
		{"extra false link only", up, dhcp("searching..."), []routeros.Route{inactive}, false, true, ""},
		{"extra false link down", routeros.Interface{Name: "wan_eth1"}, nil, nil, false, false, ReasonLinkDown},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			online, reason := evalWAN(c.ifc, c.dhcp, c.routes, c.extra)
			if online != c.online || reason != c.reason {
				t.Errorf("got %v %q want %v %q", online, reason, c.online, c.reason)
			}
		})
	}
}

func TestTrackWAN(t *testing.T) {
	base := time.Date(2026, 12, 17, 12, 0, 0, 0, time.UTC)
	at := func(m int) time.Time { return base.Add(time.Duration(m) * time.Minute) }
	now, prevPoll := at(0), at(-1)
	var zero time.Time
	half := now.Add(-30 * time.Second) // between prevPoll and now
	halfUp := half.Add(10 * time.Second)
	boot := prevPoll.Add(10 * time.Second)
	upPrev := &WANTrack{Online: true, Since: at(-600), LastDown: at(-700), LastUp: at(-700), Outages: 3, LinkDowns: 5}
	downPrev := &WANTrack{Online: false, Reason: ReasonGateway, Since: at(-30), LastDown: at(-30), LastUp: at(-30), Outages: 4, LinkDowns: 6}
	cases := []struct {
		name     string
		prev     *WANTrack
		o        wanObs
		prevPoll time.Time
		rebootAt time.Time
		want     WANTrack
	}{
		{"first online from router counters", nil,
			wanObs{Online: true, LinkDowns: 7, LinkUp: at(-100), LinkDown: at(-101)}, zero, zero,
			WANTrack{Online: true, Since: at(-100), LastDown: at(-101), LastUp: at(-101), Outages: 7, LinkDowns: 7}},
		{"first online no router times", nil,
			wanObs{Online: true}, zero, zero,
			WANTrack{Online: true, Since: now}},
		{"first offline by link", nil,
			wanObs{Reason: ReasonLinkDown, LinkDowns: 2, LinkUp: at(-60), LinkDown: at(-5)}, zero, zero,
			WANTrack{Reason: ReasonLinkDown, Since: at(-5), LastDown: at(-5), LastUp: at(-5), Outages: 2, LinkDowns: 2}},
		{"first offline by link without time", nil,
			wanObs{Reason: ReasonLinkDown, LinkDowns: 2}, zero, zero,
			WANTrack{Reason: ReasonLinkDown, Since: now, LastDown: now, Outages: 2, LinkDowns: 2}},
		{"first sight disabled not counted", nil,
			wanObs{Reason: ReasonDisabled, LinkDowns: 1}, zero, zero,
			WANTrack{Reason: ReasonDisabled, Since: now, LastDown: now, Outages: 1, LinkDowns: 1}},
		{"first offline by route counts one", nil,
			wanObs{Reason: ReasonGateway, LinkDowns: 2, LinkDown: at(-50)}, zero, zero,
			WANTrack{Reason: ReasonGateway, Since: now, LastDown: now, Outages: 3, LinkDowns: 2}},
		{"up stays up", upPrev,
			wanObs{Online: true, LinkDowns: 5, LinkUp: at(-600)}, prevPoll, zero,
			*upPrev},
		{"flap delta 2 while up", upPrev,
			wanObs{Online: true, LinkDowns: 7, LinkDown: half, LinkUp: halfUp}, prevPoll, zero,
			WANTrack{Online: true, Since: halfUp, LastDown: half, LastUp: half, Outages: 5, LinkDowns: 7}},
		{"stale-time flap uses now", upPrev,
			wanObs{Online: true, LinkDowns: 6, LinkDown: at(-700), LinkUp: at(-650)}, prevPoll, zero,
			WANTrack{Online: true, Since: now, LastDown: now, LastUp: now, Outages: 4, LinkDowns: 6}},
		{"flap without router times", upPrev,
			wanObs{Online: true, LinkDowns: 6}, prevPoll, zero,
			WANTrack{Online: true, Since: now, LastDown: now, LastUp: now, Outages: 4, LinkDowns: 6}},
		{"counter decrease keeps outages", upPrev,
			wanObs{Online: true, LinkDowns: 1}, prevPoll, zero,
			WANTrack{Online: true, Since: at(-600), LastDown: at(-700), LastUp: at(-700), Outages: 3, LinkDowns: 1}},
		{"reboot while online", upPrev,
			wanObs{Online: true, LinkDowns: 0, LinkUp: at(-2)}, prevPoll, at(-3),
			WANTrack{Online: true, Since: at(-2), LastDown: at(-3), LastUp: at(-3), Outages: 4}},
		{"reboot while online with post-boot flaps", upPrev,
			wanObs{Online: true, LinkDowns: 2, LinkUp: at(-2)}, prevPoll, at(-3),
			WANTrack{Online: true, Since: at(-2), LastDown: at(-3), LastUp: at(-3), Outages: 6, LinkDowns: 2}},
		{"reboot while online counter above prev", upPrev,
			wanObs{Online: true, LinkDowns: 9, LinkUp: at(-2)}, prevPoll, at(-3),
			WANTrack{Online: true, Since: at(-2), LastDown: at(-3), LastUp: at(-3), Outages: 13, LinkDowns: 9}},
		{"reboot while online link up before boot", upPrev,
			wanObs{Online: true, LinkDowns: 0, LinkUp: at(-900)}, prevPoll, at(-3),
			WANTrack{Online: true, Since: now, LastDown: at(-3), LastUp: at(-3), Outages: 4}},
		{"up to down by link uses router time", upPrev,
			wanObs{Reason: ReasonLinkDown, LinkDowns: 6, LinkDown: half}, prevPoll, zero,
			WANTrack{Reason: ReasonLinkDown, Since: half, LastDown: half, LastUp: half, Outages: 4, LinkDowns: 6}},
		{"up to down by link, stale router time", upPrev,
			wanObs{Reason: ReasonLinkDown, LinkDowns: 5, LinkDown: at(-700)}, prevPoll, zero,
			WANTrack{Reason: ReasonLinkDown, Since: now, LastDown: now, LastUp: prevPoll, Outages: 4, LinkDowns: 5}},
		{"up to down by link delta 3", upPrev,
			wanObs{Reason: ReasonDisabled, LinkDowns: 8}, prevPoll, zero,
			WANTrack{Reason: ReasonDisabled, Since: now, LastDown: now, LastUp: prevPoll, Outages: 6, LinkDowns: 8}},
		{"up to down without previous poll", upPrev,
			wanObs{Reason: ReasonGateway, LinkDowns: 5}, zero, zero,
			WANTrack{Reason: ReasonGateway, Since: now, LastDown: now, LastUp: now, Outages: 4, LinkDowns: 5}},
		{"up to down by route uses now", upPrev,
			wanObs{Reason: ReasonGateway, LinkDowns: 5, LinkDown: half}, prevPoll, zero,
			WANTrack{Reason: ReasonGateway, Since: now, LastDown: now, LastUp: prevPoll, Outages: 4, LinkDowns: 5}},
		{"up to down after reboot", upPrev,
			wanObs{Reason: ReasonGateway}, prevPoll, at(-1),
			WANTrack{Reason: ReasonGateway, Since: at(-1), LastDown: at(-1), LastUp: at(-1), Outages: 4}},
		{"up to down after reboot by link", upPrev,
			wanObs{Reason: ReasonLinkDown, LinkDowns: 3, LinkDown: half}, prevPoll, boot,
			WANTrack{Reason: ReasonLinkDown, Since: boot, LastDown: boot, LastUp: boot, Outages: 6, LinkDowns: 3}},
		{"future router time clamped", upPrev,
			wanObs{Reason: ReasonLinkDown, LinkDowns: 6, LinkDown: at(5)}, prevPoll, zero,
			WANTrack{Reason: ReasonLinkDown, Since: now, LastDown: now, LastUp: prevPoll, Outages: 4, LinkDowns: 6}},
		{"down stays down across reboot", downPrev,
			wanObs{Reason: ReasonGateway, LinkDowns: 1}, prevPoll, boot,
			WANTrack{Reason: ReasonGateway, Since: at(-30), LastDown: at(-30), LastUp: at(-30), Outages: 4, LinkDowns: 1}},
		{"down stays down", downPrev,
			wanObs{Reason: ReasonLinkDown, LinkDowns: 9, LinkDown: at(-1)}, prevPoll, zero,
			WANTrack{Reason: ReasonLinkDown, Since: at(-30), LastDown: at(-30), LastUp: at(-30), Outages: 4, LinkDowns: 9}},
		{"down to up by link uses router up time", downPrev,
			wanObs{Online: true, LinkDowns: 6, LinkUp: half}, prevPoll, zero,
			WANTrack{Online: true, Since: half, LastDown: at(-30), LastUp: at(-30), Outages: 4, LinkDowns: 6}},
		{"down to up by route uses now", downPrev,
			wanObs{Online: true, LinkDowns: 6, LinkUp: at(-90)}, prevPoll, zero,
			WANTrack{Online: true, Since: now, LastDown: at(-30), LastUp: at(-30), Outages: 4, LinkDowns: 6}},
		{"down to up future up time clamped", downPrev,
			wanObs{Online: true, LinkDowns: 6, LinkUp: at(10)}, prevPoll, zero,
			WANTrack{Online: true, Since: now, LastDown: at(-30), LastUp: at(-30), Outages: 4, LinkDowns: 6}},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			var before WANTrack
			if c.prev != nil {
				before = *c.prev
			}
			got := trackWAN(c.prev, c.o, now, c.prevPoll, c.rebootAt)
			if got != c.want {
				t.Errorf("\n got  %+v\n want %+v", got, c.want)
			}
			if c.prev != nil && *c.prev != before {
				t.Error("prev mutated")
			}
		})
	}
}
