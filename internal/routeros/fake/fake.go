// Package fake provides an in-memory RouterOS REST server for tests and dev.
package fake

import (
	"encoding/json"
	"math/rand/v2"
	"net/http"
	"strconv"
	"sync"
)

// Iface is one fake interface.
type Iface struct {
	Name     string
	Type     string
	Running  bool
	Disabled bool
	Rx, Tx   uint64
}

// Resource is the fake /system/resource state.
type Resource struct {
	CPULoad, CPUCount                    int
	FreeMem, TotalMem, FreeHDD, TotalHDD uint64
	Uptime, Version, Board, Arch         string
}

// Router is an http.Handler emulating the RouterOS REST API.
type Router struct {
	User, Password string

	mu       sync.Mutex
	res      Resource
	temp     *float64
	ifaces   []Iface
	identity string
	failNext []int
}

// New returns a Router with data resembling a real hEX S.
func New() *Router {
	t := 53.0
	return &Router{
		User: "admin", Password: "admin",
		res: Resource{
			CPULoad: 3, CPUCount: 2,
			FreeMem: 444403712, TotalMem: 536870912,
			FreeHDD: 108593152, TotalHDD: 134217728,
			Uptime: "1h49m15s", Version: "7.25.3", Board: "hEX S", Arch: "arm",
		},
		temp:     &t,
		identity: "hEXer",
		ifaces: []Iface{
			{Name: "ether2_pihole", Type: "ether", Running: true, Rx: 19505, Tx: 2489882},
			{Name: "ether3_ap", Type: "ether", Running: true, Rx: 4373423, Tx: 13528573},
			{Name: "wan_eth1", Type: "ether", Running: true, Rx: 285402747, Tx: 31000000},
			{Name: "sfp1", Type: "ether", Running: false},
			{Name: "lan_bridge", Type: "bridge", Running: true, Rx: 90000000, Tx: 280000000},
			{Name: "lo", Type: "loopback", Running: true},
			{Name: "lte1", Type: "lte", Running: false},
			{Name: "vlan10", Type: "vlan", Running: true, Rx: 1000, Tx: 2000},
		},
	}
}

// SetInterfaces replaces the interface list.
func (r *Router) SetInterfaces(ifs []Iface) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.ifaces = append([]Iface(nil), ifs...)
}

// AddTraffic adds to the counters of the named interface.
func (r *Router) AddTraffic(name string, rx, tx uint64) {
	r.mu.Lock()
	defer r.mu.Unlock()
	for i := range r.ifaces {
		if r.ifaces[i].Name == name {
			r.ifaces[i].Rx += rx
			r.ifaces[i].Tx += tx
		}
	}
}

// SetResource replaces the resource data.
func (r *Router) SetResource(res Resource) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.res = res
}

// SetHealthTemp sets the temperature; nil removes the sensor.
func (r *Router) SetHealthTemp(t *float64) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.temp = t
}

// FailNext makes the next request (after auth) respond with status.
// Calls queue up.
func (r *Router) FailNext(status int) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.failNext = append(r.failNext, status)
}

// Advance grows counters of running interfaces by plausible random amounts
// and nudges CPU load and temperature.
func (r *Router) Advance() {
	r.mu.Lock()
	defer r.mu.Unlock()
	for i := range r.ifaces {
		if !r.ifaces[i].Running || r.ifaces[i].Type == "loopback" {
			continue
		}
		r.ifaces[i].Rx += uint64(rand.IntN(2_000_000))
		r.ifaces[i].Tx += uint64(rand.IntN(500_000))
	}
	r.res.CPULoad = rand.IntN(40)
	if r.temp != nil {
		t := 45 + float64(rand.IntN(200))/10
		r.temp = &t
	}
}

func (r *Router) ServeHTTP(w http.ResponseWriter, req *http.Request) {
	u, p, ok := req.BasicAuth()
	if !ok || u != r.User || p != r.Password {
		writeErr(w, http.StatusUnauthorized, "Unauthorized")
		return
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	if len(r.failNext) > 0 {
		st := r.failNext[0]
		r.failNext = r.failNext[1:]
		writeErr(w, st, "Injected failure")
		return
	}
	var body any
	switch req.URL.Path {
	case "/rest/system/resource":
		x := r.res
		body = map[string]string{
			"architecture-name": x.Arch, "board-name": x.Board, "version": x.Version,
			"cpu-count": strconv.Itoa(x.CPUCount), "cpu-load": strconv.Itoa(x.CPULoad),
			"free-memory": u64(x.FreeMem), "total-memory": u64(x.TotalMem),
			"free-hdd-space": u64(x.FreeHDD), "total-hdd-space": u64(x.TotalHDD),
			"uptime": x.Uptime, "platform": "MikroTik",
		}
	case "/rest/system/health":
		list := []map[string]string{{".id": "*D", "name": "voltage", "type": "V", "value": "23.7"}}
		if r.temp != nil {
			list = append(list, map[string]string{
				".id": "*1BBD", "name": "board-temperature1", "type": "C",
				"value": strconv.FormatFloat(*r.temp, 'f', -1, 64),
			})
		}
		body = list
	case "/rest/interface":
		list := make([]map[string]string, 0, len(r.ifaces))
		for i, f := range r.ifaces {
			list = append(list, map[string]string{
				".id": "*" + strconv.Itoa(i+1), "name": f.Name, "type": f.Type,
				"running": strconv.FormatBool(f.Running), "disabled": strconv.FormatBool(f.Disabled),
				"rx-byte": u64(f.Rx), "tx-byte": u64(f.Tx),
			})
		}
		body = list
	case "/rest/system/identity":
		body = map[string]string{"name": r.identity}
	default:
		writeErr(w, http.StatusNotFound, "no such command")
		return
	}
	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(body)
}

func u64(v uint64) string { return strconv.FormatUint(v, 10) }

func writeErr(w http.ResponseWriter, status int, msg string) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(map[string]any{"error": status, "message": msg})
}
