package stats

import (
	"reflect"
	"testing"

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
		{"unknown everywhere", routeros.Route{Gateway: "x%nope", ImmediateGW: "nope", VRFInterface: "nope"}, ""},
	}
	for _, c := range cases {
		if got := routeIface(c.r, wanIfaces); got != c.want {
			t.Errorf("%s: got %q want %q", c.name, got, c.want)
		}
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
		online, reason := evalWAN(c.ifc, c.dhcp, c.routes, c.extra)
		if online != c.online || reason != c.reason {
			t.Errorf("%s: got %v %q want %v %q", c.name, online, reason, c.online, c.reason)
		}
	}
}
