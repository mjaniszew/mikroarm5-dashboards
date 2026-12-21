package stats

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"reflect"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/mjaniszew/mikroarm5-dashboards/internal/routeros"
	"github.com/mjaniszew/mikroarm5-dashboards/internal/storage"
)

type stubClient struct {
	mu        sync.Mutex
	res       routeros.Resource
	health    routeros.Health
	ifaces    []routeros.Interface
	identity  string
	err       error
	idErr     error
	healthErr error
	idCalls   int

	clients    routeros.ClientData
	clientsErr error
	resCalls   int
	rules      []routeros.GraphingRule
	rulesErr   error
	rulesCalls int
	wan        routeros.WANData
	wanErr     error
	loc        *time.Location
	clockErr   error
	wanCalls   int
	clockCalls int
}

func (c *stubClient) WAN(context.Context) (routeros.WANData, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.wanCalls++
	d := c.wan
	d.Routes = append([]routeros.Route(nil), c.wan.Routes...)
	d.DHCPClients = append([]routeros.DHCPClient(nil), c.wan.DHCPClients...)
	return d, c.wanErr
}
func (c *stubClient) Clock(context.Context) (*time.Location, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.clockCalls++
	if c.loc == nil && c.clockErr == nil {
		return time.UTC, nil
	}
	return c.loc, c.clockErr
}

func (c *stubClient) Resource(context.Context) (routeros.Resource, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.resCalls++
	return c.res, c.err
}
func (c *stubClient) Health(context.Context) (routeros.Health, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.healthErr != nil {
		return routeros.Health{}, c.healthErr
	}
	return c.health, c.err
}
func (c *stubClient) Interfaces(context.Context) ([]routeros.Interface, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	return append([]routeros.Interface{}, c.ifaces...), c.err
}
func (c *stubClient) GraphingInterfaces(context.Context) ([]routeros.GraphingRule, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.rulesCalls++
	return append([]routeros.GraphingRule(nil), c.rules...), c.rulesErr
}
func (c *stubClient) Identity(context.Context) (string, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.idCalls++
	return c.identity, c.idErr
}
func (c *stubClient) Clients(context.Context) (routeros.ClientData, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.clientsErr != nil {
		return routeros.ClientData{}, c.clientsErr
	}
	d := c.clients
	d.Conns = append([]routeros.Connection{}, c.clients.Conns...)
	return d, c.err
}
func (c *stubClient) setRx(name string, rx, tx uint64) {
	c.mu.Lock()
	defer c.mu.Unlock()
	for i := range c.ifaces {
		if c.ifaces[i].Name == name {
			c.ifaces[i].RxBytes, c.ifaces[i].TxBytes = rx, tx
		}
	}
}

type env struct {
	c   *stubClient
	st  *State
	col *Collector
	now time.Time
}

func newEnv(t *testing.T, ifaces ...routeros.Interface) *env {
	t.Helper()
	e := &env{c: &stubClient{ifaces: ifaces, identity: "rb"}, st: NewState(),
		now: time.Date(2026, 12, 11, 12, 0, 0, 0, time.Local)}
	e.col = NewCollector(e.c, e.st, func(Persisted) error { return nil },
		time.Hour, time.Hour, func() time.Time { return e.now },
		slog.New(slog.NewTextHandler(io.Discard, nil)))
	return e
}

func (e *env) tick(t *testing.T, d time.Duration) Snapshot {
	t.Helper()
	e.now = e.now.Add(d)
	if err := e.col.Tick(context.Background()); err != nil {
		t.Fatal(err)
	}
	return e.st.Snapshot()
}

func eth(rx, tx uint64) routeros.Interface {
	return routeros.Interface{Name: "ether1", Type: "ether", Running: true, RxBytes: rx, TxBytes: tx}
}

func find(s Snapshot, name string) IfaceView {
	for _, i := range s.Interfaces {
		if i.Name == name {
			return i
		}
	}
	return IfaceView{}
}

func day(e *env, iface string, offset int) Bytes {
	return e.st.Export().Daily[iface][e.now.AddDate(0, 0, offset).Format("2006-01-02")]
}

func TestFirstTickBaseline(t *testing.T) {
	e := newEnv(t, eth(1000, 2000))
	s := e.tick(t, 0)
	if v := find(s, "ether1"); v.RxBps != 0 || v.TxBps != 0 || v.Rx30d != 0 {
		t.Fatalf("%+v", v)
	}
	if len(e.st.Export().Daily["ether1"]) != 0 {
		t.Fatal("daily should be empty")
	}
	if s.Identity != "rb" || s.Stale {
		t.Fatalf("%+v", s)
	}
}

func TestSecondTickRate(t *testing.T) {
	e := newEnv(t, eth(1000, 0))
	e.tick(t, 0)
	e.c.setRx("ether1", 5_001_000, 1_000_000)
	s := e.tick(t, 5*time.Second)
	v := find(s, "ether1")
	if v.RxBps != 8_000_000 {
		t.Fatalf("rx bps %v", v.RxBps)
	}
	if v.TxBps != 1_600_000 {
		t.Fatalf("tx bps %v", v.TxBps)
	}
	if b := day(e, "ether1", 0); b.Rx != 5_000_000 || b.Tx != 1_000_000 {
		t.Fatalf("bucket %+v", b)
	}
	if v.Rx30d != 5_000_000 {
		t.Fatalf("30d %d", v.Rx30d)
	}
}

func TestCounterReset(t *testing.T) {
	e := newEnv(t, eth(10_000_000, 0))
	e.tick(t, 0)
	e.c.setRx("ether1", 500, 0)
	s := e.tick(t, 10*time.Second)
	if b := day(e, "ether1", 0); b.Rx != 500 {
		t.Fatalf("bucket %+v", b)
	}
	if v := find(s, "ether1"); v.RxBps != 400 {
		t.Fatalf("bps %v", v.RxBps)
	}
}

func TestDayRollover(t *testing.T) {
	e := newEnv(t, eth(0, 0))
	e.now = time.Date(2026, 12, 11, 23, 59, 55, 0, time.Local)
	e.tick(t, 0)
	e.c.setRx("ether1", 100, 0)
	e.tick(t, 10*time.Second) // now 2026-12-12 00:00:05
	if b := day(e, "ether1", 0); b.Rx != 100 {
		t.Fatalf("new day bucket %+v", b)
	}
	if b := day(e, "ether1", -1); b.Rx != 0 {
		t.Fatalf("old day bucket %+v", b)
	}
}

func TestPruning(t *testing.T) {
	e := newEnv(t, eth(0, 0))
	imp := emptyPersisted()
	imp.Daily["ether1"] = map[string]Bytes{}
	for _, off := range []int{0, -29, -30, -45} {
		imp.Daily["ether1"][e.now.AddDate(0, 0, off).Format("2006-01-02")] = Bytes{Rx: 10, Tx: 1}
	}
	imp.Daily["gone"] = map[string]Bytes{e.now.AddDate(0, 0, -40).Format("2006-01-02"): {Rx: 1}}
	e.st.Import(imp)
	s := e.tick(t, 0)
	if v := find(s, "ether1"); v.Rx30d != 20 || v.Tx30d != 2 {
		t.Fatalf("%+v", v)
	}
	if n := len(e.st.Export().Daily["ether1"]); n != 2 {
		t.Fatalf("buckets %d", n)
	}
	if _, ok := e.st.Export().Daily["gone"]; ok {
		t.Fatal("empty old iface should be dropped")
	}
}

func TestTotalRxPhysicalOnly(t *testing.T) {
	e := newEnv(t,
		routeros.Interface{Name: "wan_eth1", Type: "ether"},
		routeros.Interface{Name: "lan_bridge", Type: "bridge"},
		routeros.Interface{Name: "vlan10", Type: "vlan"},
		routeros.Interface{Name: "lte1", Type: "lte"},
		routeros.Interface{Name: "lo", Type: "loopback"})
	e.tick(t, 0)
	for _, n := range []string{"wan_eth1", "lan_bridge", "vlan10", "lte1", "lo"} {
		e.c.setRx(n, 1_000_000, 500_000)
	}
	s := e.tick(t, time.Second)
	if s.TotalRxBps != 16_000_000 {
		t.Fatalf("total rx %v", s.TotalRxBps)
	}
	if s.TotalTxBps != 8_000_000 {
		t.Fatalf("total tx %v", s.TotalTxBps)
	}
	if !find(s, "wan_eth1").Physical || find(s, "vlan10").Physical {
		t.Fatal("physical flag")
	}
	if s.Interfaces[0].Name != "lan_bridge" {
		t.Fatalf("not sorted: %v", s.Interfaces[0].Name)
	}
}

func TestWAN(t *testing.T) {
	e := newEnv(t,
		routeros.Interface{Name: "wan_eth1", Type: "ether"},
		routeros.Interface{Name: "lte1", Type: "lte"},
		routeros.Interface{Name: "ether2", Type: "ether"})
	if s := e.tick(t, 0); s.WAN != nil {
		t.Fatal("WAN should be nil")
	}
	e.st.SetSettings(SettingsInput{WAN: ptr("wan_eth1,lte1,bogus")})
	e.c.setRx("wan_eth1", 1000, 500)
	e.c.setRx("lte1", 2000, 250)
	e.c.setRx("ether2", 9999, 9999)
	s := e.tick(t, time.Second)
	if s.WAN == nil {
		t.Fatal("WAN nil")
	}
	if s.WAN.RxBps != 24000 || s.WAN.TxBps != 6000 {
		t.Fatalf("%+v", s.WAN)
	}
	if !reflect.DeepEqual(s.WAN.Unknown, []string{"bogus"}) {
		t.Fatalf("unknown %v", s.WAN.Unknown)
	}
	if !reflect.DeepEqual(s.WAN.Interfaces, []string{"wan_eth1", "lte1"}) {
		t.Fatalf("matched %v", s.WAN.Interfaces)
	}
}

func TestSetSettingsUsesSeenInterfaces(t *testing.T) {
	e := newEnv(t, eth(0, 0))
	e.tick(t, 0)
	_, unk, _ := e.st.SetSettings(SettingsInput{WAN: ptr("ether1,nope")})
	if !reflect.DeepEqual(unk, []string{"nope"}) {
		t.Fatalf("%v", unk)
	}
}

func TestRouterErrorKeepsSnapshot(t *testing.T) {
	e := newEnv(t, eth(0, 0))
	e.c.res = routeros.Resource{CPULoad: 7}
	e.tick(t, 0)
	e.c.mu.Lock()
	e.c.err = errors.New("boom")
	e.c.mu.Unlock()
	e.now = e.now.Add(time.Second)
	if err := e.col.Tick(context.Background()); err == nil {
		t.Fatal("want error")
	}
	s := e.st.Snapshot()
	if !s.Stale || s.LastError != "boom" || s.Resource.CPULoad != 7 || len(s.Interfaces) != 1 {
		t.Fatalf("%+v", s)
	}
	e.c.mu.Lock()
	e.c.err = nil
	e.c.mu.Unlock()
	s = e.tick(t, time.Second)
	if s.Stale || s.LastError != "" {
		t.Fatalf("%+v", s)
	}
}

func TestIdentityFailureNonFatal(t *testing.T) {
	e := newEnv(t, eth(0, 0))
	e.c.idErr = errors.New("nope")
	s := e.tick(t, 0)
	if s.Stale {
		t.Fatal("stale")
	}
}

func TestRestartWithImportedCounters(t *testing.T) {
	e := newEnv(t, eth(5_000, 0))
	imp := emptyPersisted()
	imp.LastCounters["ether1"] = Bytes{Rx: 1_000}
	imp.LastCounters["other"] = Bytes{Rx: 50} // not present now
	e.st.Import(imp)
	s := e.tick(t, 0)
	if v := find(s, "ether1"); v.RxBps != 0 {
		t.Fatalf("rate %v", v.RxBps)
	}
	if b := day(e, "ether1", 0); b.Rx != 4_000 {
		t.Fatalf("bucket %+v", b)
	}
	// reboot during downtime: new < last adds new
	e2 := newEnv(t, eth(300, 0))
	imp2 := emptyPersisted()
	imp2.LastCounters["ether1"] = Bytes{Rx: 1_000}
	e2.st.Import(imp2)
	e2.tick(t, 0)
	if b := day(e2, "ether1", 0); b.Rx != 300 {
		t.Fatalf("bucket %+v", b)
	}
}

func TestRunPersists(t *testing.T) {
	e := newEnv(t, eth(0, 0))
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	var n, afterCancel atomic.Int32
	col := NewCollector(e.c, e.st, func(Persisted) error {
		n.Add(1)
		if ctx.Err() != nil {
			afterCancel.Add(1)
		}
		return nil
	}, 10*time.Millisecond, time.Hour, time.Now,
		slog.New(slog.NewTextHandler(io.Discard, nil)))
	done := make(chan struct{})
	go func() { col.Run(ctx); close(done) }()
	deadline := time.Now().Add(5 * time.Second)
	for e.st.Snapshot().UpdatedAt.IsZero() && time.Now().Before(deadline) {
		time.Sleep(5 * time.Millisecond)
	}
	if e.st.Snapshot().UpdatedAt.IsZero() {
		t.Fatal("no immediate tick")
	}
	if n.Load() != 0 {
		t.Fatal("persist before cancel with 1h interval")
	}
	cancel()
	select {
	case <-done:
	case <-time.After(5 * time.Second):
		t.Fatal("Run did not return")
	}
	if afterCancel.Load() != 1 {
		t.Fatalf("final persist after cancel: %d", afterCancel.Load())
	}
}

// runFor runs a real-clock collector for d and returns the persist count.
func runFor(t *testing.T, e *env, poll, persist, d time.Duration) int32 {
	t.Helper()
	var n atomic.Int32
	col := NewCollector(e.c, e.st, func(Persisted) error { n.Add(1); return nil },
		poll, persist, time.Now, slog.New(slog.NewTextHandler(io.Discard, nil)))
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() { col.Run(ctx); close(done) }()
	time.Sleep(d)
	got := n.Load() // before the final persist on cancel
	cancel()
	<-done
	return got
}

func TestRunUsesPersistInterval(t *testing.T) {
	e := newEnv(t, eth(0, 0))
	if n := runFor(t, e, time.Hour, 20*time.Millisecond, 500*time.Millisecond); n < 3 {
		t.Errorf("persists in 500ms with 20ms interval = %d; want >= 3", n)
	}
}

func TestRunUsesPollInterval(t *testing.T) {
	e := newEnv(t, eth(0, 0))
	runFor(t, e, 20*time.Millisecond, time.Hour, 500*time.Millisecond)
	e.c.mu.Lock()
	n := e.c.resCalls
	e.c.mu.Unlock()
	if n < 3 {
		t.Errorf("Resource calls in 500ms with 20ms poll = %d; want >= 3", n)
	}
}

func TestPersistNow(t *testing.T) {
	e := newEnv(t)
	want := errors.New("disk")
	e.col.persist = func(Persisted) error { return want }
	if err := e.col.PersistNow(); !errors.Is(err, want) {
		t.Fatal(err)
	}
}

func TestConcurrentSnapshot(t *testing.T) {
	e := newEnv(t, eth(0, 0))
	stop := make(chan struct{})
	var wg sync.WaitGroup
	wg.Add(1)
	go func() {
		defer wg.Done()
		for {
			select {
			case <-stop:
				return
			default:
				_ = e.st.Snapshot()
				_ = e.st.Export()
				e.st.SetSettings(SettingsInput{WAN: ptr("ether1")})
			}
		}
	}()
	for i := 0; i < 50; i++ {
		e.c.setRx("ether1", uint64(i*1000), 0)
		e.tick(t, time.Second)
	}
	close(stop)
	wg.Wait()
}

func TestPersistNowSerialised(t *testing.T) {
	e := newEnv(t)
	var inside, overlap atomic.Int32
	e.col.persist = func(Persisted) error {
		if inside.Add(1) > 1 {
			overlap.Add(1)
		}
		time.Sleep(time.Millisecond)
		inside.Add(-1)
		return nil
	}
	var wg sync.WaitGroup
	for i := 0; i < 16; i++ {
		wg.Add(1)
		go func() { defer wg.Done(); _ = e.col.PersistNow() }()
	}
	wg.Wait()
	if overlap.Load() != 0 {
		t.Fatal("persist calls overlapped")
	}
}

func TestVanishedInterfaceCountersDropped(t *testing.T) {
	e := newEnv(t, eth(1000, 0))
	e.tick(t, 0)
	e.c.setRx("ether1", 2000, 0)
	e.tick(t, time.Second)
	e.c.mu.Lock()
	e.c.ifaces = nil
	e.c.mu.Unlock()
	e.tick(t, time.Second)
	p := e.st.Export()
	if _, ok := p.LastCounters["ether1"]; ok {
		t.Fatal("LastCounters entry kept")
	}
	if b := day(e, "ether1", 0); b.Rx != 1000 {
		t.Fatalf("history lost: %+v", b)
	}
	// reappears with a big counter: baseline only
	e.c.mu.Lock()
	e.c.ifaces = []routeros.Interface{eth(9_000_000, 0)}
	e.c.mu.Unlock()
	e.tick(t, time.Second)
	if b := day(e, "ether1", 0); b.Rx != 1000 {
		t.Fatalf("bytes added on re-sighting: %+v", b)
	}
}

func TestHealthFailureNonFatal(t *testing.T) {
	e := newEnv(t, eth(0, 0))
	temp := 50.0
	e.c.health = routeros.Health{TemperatureC: &temp}
	e.tick(t, 0)
	e.c.mu.Lock()
	e.c.healthErr = errors.New("health down")
	e.c.mu.Unlock()
	e.c.setRx("ether1", 1000, 0)
	s := e.tick(t, time.Second)
	if s.Stale || s.LastError != "" {
		t.Fatalf("stale: %+v", s)
	}
	if s.TemperatureC != nil {
		t.Fatal("temperature should be nil")
	}
	if v := find(s, "ether1"); v.RxBps != 8000 {
		t.Fatalf("rate %v", v.RxBps)
	}
}

func TestRebootInProcess(t *testing.T) {
	e := newEnv(t, eth(0, 0))
	e.c.res = routeros.Resource{Uptime: time.Hour}
	e.tick(t, 0)
	e.c.setRx("ether1", 5_000_000, 0)
	e.c.res.Uptime = time.Hour + 5*time.Second
	e.tick(t, 5*time.Second)
	// reboot: counters restart and already exceed the old value
	e.c.setRx("ether1", 6_000_000, 0)
	e.c.res.Uptime = 10 * time.Second
	e.tick(t, 5*time.Second)
	if b := day(e, "ether1", 0); b.Rx != 11_000_000 {
		t.Fatalf("bucket %+v", b)
	}
}

func TestRebootDuringDowntime(t *testing.T) {
	e := newEnv(t, eth(0, 0))
	e.c.res = routeros.Resource{Uptime: time.Hour}
	e.tick(t, 0)
	p := e.st.Export()
	if p.CountersAt.IsZero() || p.LastUptimeSeconds != 3600 {
		t.Fatalf("not recorded: %+v", p)
	}
	// new process, 10 minutes later; router rebooted 1 minute ago, counters at 8000 (> old 1000)
	e2 := newEnv(t, eth(8000, 0))
	p.LastCounters["ether1"] = Bytes{Rx: 1000}
	e2.st.Import(p)
	e2.now = e.now.Add(10 * time.Minute)
	e2.c.res = routeros.Resource{Uptime: time.Minute}
	e2.tick(t, 0)
	if b := day(e2, "ether1", 0); b.Rx != 8000 {
		t.Fatalf("bucket %+v", b)
	}
	// no reboot: uptime consistent with elapsed time
	e3 := newEnv(t, eth(8000, 0))
	p3 := e.st.Export()
	p3.LastCounters["ether1"] = Bytes{Rx: 1000}
	e3.st.Import(p3)
	e3.now = e.now.Add(10 * time.Minute)
	e3.c.res = routeros.Resource{Uptime: time.Hour + 10*time.Minute}
	e3.c.setRx("ether1", 1500, 0)
	e3.tick(t, 0)
	if b := day(e3, "ether1", 0); b.Rx != 500 {
		t.Fatalf("bucket %+v", b)
	}
}

func TestIdentityFetchedRarely(t *testing.T) {
	e := newEnv(t, eth(0, 0))
	for i := 0; i < 13; i++ {
		e.tick(t, time.Second)
	}
	if e.c.idCalls != 2 {
		t.Fatalf("identity calls %d, want 2", e.c.idCalls)
	}
	// failure: retried while identity is empty
	e2 := newEnv(t, eth(0, 0))
	e2.c.identity = ""
	for i := 0; i < 3; i++ {
		e2.tick(t, time.Second)
	}
	if e2.c.idCalls != 3 {
		t.Fatalf("identity calls %d, want 3", e2.c.idCalls)
	}
}

// clientA is a wired client behind ether3_ap with one connection.
func clientA(orig, repl uint64) routeros.ClientData {
	return routeros.ClientData{
		Leases: []routeros.Lease{{MAC: "AA:01", Address: "12.0.1.10", HostName: "laptop", Status: "bound"}},
		Hosts:  []routeros.BridgeHost{{MAC: "AA:01", Port: "ether3_ap", VID: 1}},
		Conns:  []routeros.Connection{conn("*1", "12.0.1.10", "1.1.1.1", orig, repl)},
	}
}

func (c *stubClient) setClients(d routeros.ClientData, err error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.clients, c.clientsErr = d, err
}

func findClient(t *testing.T, s Snapshot, mac string) ClientView {
	t.Helper()
	for _, v := range s.Clients {
		if v.MAC == mac {
			return v
		}
	}
	t.Fatalf("client %s not in %+v", mac, s.Clients)
	return ClientView{}
}

func clientDay(e *env, mac string, offset int) Bytes {
	return e.st.Export().ClientDaily[mac][e.now.AddDate(0, 0, offset).Format("2006-01-02")]
}

func TestClientsHappyPathAndFailure(t *testing.T) {
	e := newEnv(t, eth(0, 0))
	e.c.setClients(clientA(100, 1000), nil)
	s := e.tick(t, 0)
	// clientA's lease has a zero LastSeen (a DHCP message just now) and no Dynamic flag
	want := ClientView{MAC: "AA:01", Name: "laptop", IP: "12.0.1.10", Interface: "ether3_ap",
		DHCP: true, StaticLease: true, Active: true, LastSeen: e.now}
	if v := findClient(t, s, "AA:01"); !reflect.DeepEqual(v, want) {
		t.Fatalf("baseline %+v", v)
	}
	if s.ClientsAt != e.now || s.ClientsError != "" {
		t.Fatalf("%+v", s)
	}

	e.c.setClients(clientA(300, 2000), nil)
	s2 := e.tick(t, 10*time.Second)
	v := findClient(t, s2, "AA:01")
	if v.RxBps != 800 || v.TxBps != 160 || v.Rx30d != 1000 || v.Tx30d != 200 {
		t.Fatalf("tick 2 %+v", v)
	}
	if b := e.st.Export().ClientDaily["AA:01"]["2026-12-11"]; b != (Bytes{Rx: 1000, Tx: 200}) {
		t.Fatalf("daily %+v", b)
	}

	// tick 3: clients fail, the rest of the snapshot still updates
	e.c.setClients(clientA(9999, 9999), errors.New("conn table down"))
	e.c.mu.Lock()
	e.c.res.CPULoad = 42
	e.c.mu.Unlock()
	s3 := e.tick(t, 5*time.Second)
	if s3.Resource.CPULoad != 42 || s3.Stale || s3.ClientsError == "" {
		t.Fatalf("tick 3 %+v", s3)
	}
	if !reflect.DeepEqual(s3.Clients, s2.Clients) || s3.ClientsAt != s2.ClientsAt {
		t.Fatalf("clients not carried over: %+v", s3.Clients)
	}

	// tick 4: measured against tick 2 (15 s ago)
	e.c.setClients(clientA(600, 5000), nil)
	s4 := e.tick(t, 10*time.Second)
	v = findClient(t, s4, "AA:01")
	if s4.ClientsError != "" || v.RxBps != 1600 || v.TxBps != 160 || v.Rx30d != 4000 || v.Tx30d != 500 {
		t.Fatalf("tick 4 %+v %q", v, s4.ClientsError)
	}
}

func TestClientsWholeTickFailure(t *testing.T) {
	e := newEnv(t, eth(0, 0))
	e.c.setClients(clientA(0, 0), nil)
	e.tick(t, 0)
	e.c.setClients(clientA(0, 1000), nil)
	s2 := e.tick(t, 5*time.Second)
	e.c.mu.Lock()
	e.c.err = errors.New("boom")
	e.c.mu.Unlock()
	e.c.setClients(clientA(0, 5000), nil)
	e.now = e.now.Add(5 * time.Second)
	if err := e.col.Tick(context.Background()); err == nil {
		t.Fatal("want error")
	}
	if s := e.st.Snapshot(); !reflect.DeepEqual(s.Clients, s2.Clients) || s.ClientsAt != s2.ClientsAt {
		t.Fatalf("clients changed: %+v", s.Clients)
	}
	e.c.mu.Lock()
	e.c.err = nil
	e.c.mu.Unlock()
	e.c.setClients(clientA(0, 3500), nil)
	v := findClient(t, e.tick(t, 5*time.Second), "AA:01")
	if v.RxBps != 2000 || v.Rx30d != 3500 {
		t.Fatalf("%+v", v)
	}
}

func TestClientsPruneAndHistory(t *testing.T) {
	e := newEnv(t, eth(0, 0))
	imp := emptyPersisted()
	d := func(off int) string { return e.now.AddDate(0, 0, off).Format("2006-01-02") }
	imp.ClientDaily["AA:01"] = map[string]Bytes{d(0): {Rx: 10, Tx: 1}, d(-29): {Rx: 10, Tx: 1}, d(-30): {Rx: 10, Tx: 1}}
	imp.ClientDaily["ZZ:01"] = map[string]Bytes{d(-40): {Rx: 1}}
	imp.ClientDaily["BB:02"] = map[string]Bytes{d(-1): {Rx: 7, Tx: 3}}
	// seen an hour ago: absent, not gone (no data at all would be forgotten)
	imp.ClientLastSeen["BB:02"] = e.now.Add(-time.Hour).Unix()
	e.st.Import(imp)
	e.c.setClients(clientA(0, 0), nil)
	s := e.tick(t, 0)
	if v := findClient(t, s, "AA:01"); v.Rx30d != 20 || v.Tx30d != 2 {
		t.Fatalf("%+v", v)
	}
	p := e.st.Export()
	if len(p.ClientDaily["AA:01"]) != 2 {
		t.Fatalf("buckets %v", p.ClientDaily["AA:01"])
	}
	if _, ok := p.ClientDaily["ZZ:01"]; ok {
		t.Fatal("expired MAC kept")
	}
	if len(s.Clients) != 1 || len(p.ClientDaily["BB:02"]) != 1 {
		t.Fatalf("absent client history lost: %+v %v", s.Clients, p.ClientDaily)
	}
	// BB:02 comes back with its history
	cd := clientA(0, 0)
	cd.Hosts = append(cd.Hosts, routeros.BridgeHost{MAC: "BB:02", Port: "ether2", VID: 1})
	cd.ARP = []routeros.ARPEntry{{MAC: "BB:02", Address: "12.0.1.20", Interface: "lan_bridge", Status: "reachable", Complete: true}}
	e.c.setClients(cd, nil)
	if v := findClient(t, e.tick(t, 5*time.Second), "BB:02"); v.Rx30d != 7 || v.Tx30d != 3 {
		t.Fatalf("%+v", v)
	}
}

func TestClientsWirelessSetting(t *testing.T) {
	e := newEnv(t, eth(0, 0))
	e.c.setClients(clientA(0, 0), nil)
	if v := findClient(t, e.tick(t, 0), "AA:01"); v.Wireless {
		t.Fatal("wireless before setting")
	}
	e.st.SetSettings(SettingsInput{Wireless: ptr("ether3_ap")})
	if v := findClient(t, e.tick(t, 5*time.Second), "AA:01"); !v.Wireless {
		t.Fatal("not wireless after setting")
	}
}

func TestClientsRestartIsBaseline(t *testing.T) {
	e := newEnv(t, eth(0, 0))
	imp := emptyPersisted()
	imp.ClientDaily["AA:01"] = map[string]Bytes{e.now.Format("2006-01-02"): {Rx: 500, Tx: 50}}
	e.st.Import(imp)
	e.c.setClients(clientA(1_000_000, 9_000_000), nil)
	v := findClient(t, e.tick(t, 0), "AA:01")
	if v.Rx30d != 500 || v.Tx30d != 50 || v.RxBps != 0 {
		t.Fatalf("%+v", v)
	}
}

func TestClientsRouterReboot(t *testing.T) {
	e := newEnv(t, eth(0, 0))
	e.c.res = routeros.Resource{Uptime: time.Hour}
	e.c.setClients(clientA(100, 1000), nil)
	e.tick(t, 0)
	e.c.res.Uptime = time.Hour + 5*time.Second
	e.c.setClients(clientA(200, 2000), nil)
	e.tick(t, 5*time.Second)
	if b := clientDay(e, "AA:01", 0); b != (Bytes{Rx: 1000, Tx: 100}) {
		t.Fatalf("before reboot %+v", b)
	}
	// reboot: same id and endpoints, larger counters → baseline
	e.c.res.Uptime = 10 * time.Second
	e.c.setClients(clientA(300, 5000), nil)
	v := findClient(t, e.tick(t, 5*time.Second), "AA:01")
	if b := clientDay(e, "AA:01", 0); b != (Bytes{Rx: 1000, Tx: 100}) || v.RxBps != 0 {
		t.Fatalf("reboot credited %+v %+v", b, v)
	}
	// counting resumes; a reused id with new endpoints is a new connection
	e.c.res.Uptime = 15 * time.Second
	cd := clientA(400, 5100)
	cd.Conns = append(cd.Conns, conn("*1", "12.0.1.10", "2.2.2.2", 50, 70))
	e.c.setClients(cd, nil)
	e.tick(t, 5*time.Second)
	if b := clientDay(e, "AA:01", 0); b != (Bytes{Rx: 1170, Tx: 250}) {
		t.Fatalf("after reboot %+v", b)
	}
}

// watchTick is the Apple Watch behind the AP on ether3_ap. With host set its
// bridge host entry is present; otherwise only a stray entry on the bridge
// itself is.
func watchTick(host string) routeros.ClientData {
	d := routeros.ClientData{
		Leases:      []routeros.Lease{{MAC: "WA:01", Address: "12.0.1.243", HostName: "Watch", Status: "bound", Server: "default_lan_dhcp"}},
		DHCPServers: []routeros.DHCPServer{{Name: "default_lan_dhcp", Interface: "lan_bridge"}},
		ARP:         []routeros.ARPEntry{{MAC: "WA:01", Address: "12.0.1.243", Interface: "lan_bridge", Status: "stale", Complete: true}},
		Hosts:       []routeros.BridgeHost{{MAC: "WA:01", Port: "lan_bridge", VID: 1}},
	}
	if host != "" {
		d.Hosts = append(d.Hosts, routeros.BridgeHost{MAC: "WA:01", Port: host, VID: 1})
	}
	return d
}

// basicView drops the IPv6, DHCP and activity fields so a test can compare
// the rest of a view.
func basicView(v ClientView) ClientView {
	v.IPv6, v.DHCP, v.StaticLease, v.Active, v.LastSeen = nil, false, false, false, time.Time{}
	return v
}

func TestClientsRememberedPortAcrossTicks(t *testing.T) {
	e := newEnv(t, eth(0, 0), routeros.Interface{Name: "lan_bridge", Type: "bridge", Running: true})
	e.st.SetSettings(SettingsInput{Wireless: ptr("ether3_ap")})
	want := ClientView{MAC: "WA:01", Name: "Watch", IP: "12.0.1.243", Interface: "ether3_ap", Wireless: true}

	e.c.setClients(watchTick("ether3_ap"), nil)
	if v := findClient(t, e.tick(t, 0), "WA:01"); !reflect.DeepEqual(basicView(v), want) {
		t.Fatalf("tick 1 %+v", v)
	}
	e.c.setClients(watchTick(""), nil)
	if v := findClient(t, e.tick(t, 5*time.Second), "WA:01"); !reflect.DeepEqual(basicView(v), want) {
		t.Fatalf("tick 2 %+v", v)
	}
	today := e.now.Format("2006-01-02")
	if p := e.st.Export().ClientPorts; !reflect.DeepEqual(p, map[string]PortSeen{"WA:01": {Port: "ether3_ap", Day: today}}) {
		t.Fatalf("ports %v", p)
	}

	// survives a restart (Export -> Import) with no host entry
	dir := t.TempDir()
	if err := storage.Save(dir, e.st.Export()); err != nil {
		t.Fatal(err)
	}
	var loaded Persisted
	if err := storage.Load(dir, &loaded); err != nil {
		t.Fatal(err)
	}
	e2 := newEnv(t, eth(0, 0), routeros.Interface{Name: "lan_bridge", Type: "bridge", Running: true})
	e2.now = e.now
	e2.st.Import(loaded)
	e2.c.setClients(watchTick(""), nil)
	if v := findClient(t, e2.tick(t, time.Minute), "WA:01"); !reflect.DeepEqual(basicView(v), want) {
		t.Fatalf("after restart %+v", v)
	}

	// the device moves to a wired port: remembered port follows
	e2.c.setClients(watchTick("ether2"), nil)
	v := findClient(t, e2.tick(t, 5*time.Second), "WA:01")
	if v.Interface != "ether2" || v.Wireless {
		t.Fatalf("moved %+v", v)
	}
	if p := e2.st.Export().ClientPorts["WA:01"]; p.Port != "ether2" {
		t.Fatalf("port %+v", p)
	}

	// not seen for 30 days: forgotten
	e2.c.setClients(watchTick(""), nil)
	v = findClient(t, e2.tick(t, 30*24*time.Hour), "WA:01")
	if v.Interface != "" || v.Wireless {
		t.Fatalf("after 30 days %+v", v)
	}
	if p := e2.st.Export().ClientPorts; len(p) != 0 {
		t.Fatalf("ports not pruned %v", p)
	}
}

func TestClientsPortsKeptOnFailure(t *testing.T) {
	e := newEnv(t, eth(0, 0))
	e.c.setClients(watchTick("ether3_ap"), nil)
	e.tick(t, 0)
	e.c.setClients(routeros.ClientData{}, errors.New("down"))
	e.tick(t, 31*24*time.Hour)
	if p := e.st.Export().ClientPorts; len(p) != 1 {
		t.Fatalf("ports changed on failed poll %v", p)
	}
}

func (c *stubClient) setRes(r routeros.Resource, err error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.res, c.err = r, err
}

func TestTickRecordsResourceHistory(t *testing.T) {
	e := newEnv(t, eth(0, 0))
	e.c.setRes(routeros.Resource{CPULoad: 20, FreeMem: 25, TotalMem: 100, FreeHDD: 50, TotalHDD: 200}, nil)
	e.tick(t, 5*time.Second)
	e.tick(t, 5*time.Second)
	h := e.st.History(e.now)
	if len(h.Daily.Points) != 1 {
		t.Fatalf("daily %+v", h.Daily.Points)
	}
	if p := h.Daily.Points[0]; p.CPU != 20 || p.Mem != 75 || p.Disk != 150 {
		t.Fatalf("%+v", p)
	}
	if h.MemTotal != 100 || h.DiskTotal != 200 {
		t.Fatalf("totals %+v", h)
	}
	if n := e.st.Export().ResourceHistory.Daily.Points[0].N; n != 2 {
		t.Fatalf("n=%d", n)
	}
}

func TestTickFailureRecordsNoSample(t *testing.T) {
	e := newEnv(t, eth(0, 0))
	e.c.setRes(routeros.Resource{CPULoad: 20, TotalMem: 100}, nil)
	e.tick(t, 5*time.Second)
	before := e.st.Export().ResourceHistory
	e.c.setRes(routeros.Resource{CPULoad: 90, TotalMem: 100}, errors.New("down"))
	e.now = e.now.Add(10 * time.Minute)
	if err := e.col.Tick(context.Background()); err == nil {
		t.Fatal("expected error")
	}
	if after := e.st.Export().ResourceHistory; !reflect.DeepEqual(before, after) {
		t.Fatalf("history changed:\n%+v\n%+v", before, after)
	}
}

func TestHistorySurvivesPersistRoundTrip(t *testing.T) {
	e := newEnv(t, eth(0, 0))
	e.c.setRes(routeros.Resource{CPULoad: 33, FreeMem: 10, TotalMem: 100, FreeHDD: 5, TotalHDD: 50}, nil)
	e.tick(t, 5*time.Second)
	dir := t.TempDir()
	if err := storage.Save(dir, e.st.Export()); err != nil {
		t.Fatal(err)
	}
	var loaded Persisted
	if err := storage.Load(dir, &loaded); err != nil {
		t.Fatal(err)
	}
	st2 := NewState()
	st2.Import(loaded)
	if got, want := st2.Export().ResourceHistory, e.st.Export().ResourceHistory; !reflect.DeepEqual(got, want) {
		t.Fatalf("got %+v\nwant %+v", got, want)
	}
	if len(st2.History(e.now).Daily.Points) != 1 {
		t.Fatal("no points after round trip")
	}
}

func TestHistoryEmptySeriesSurvivesPersistRoundTrip(t *testing.T) {
	e := newEnv(t, eth(0, 0))
	e.c.setRes(routeros.Resource{CPULoad: 33, FreeMem: 10, TotalMem: 100, FreeHDD: 5, TotalHDD: 50}, nil)
	e.tick(t, 5*time.Second)
	p := e.st.Export()
	p.ResourceHistory.Weekly.Points = nil // empty series
	dir := t.TempDir()
	if err := storage.Save(dir, p); err != nil {
		t.Fatal(err)
	}
	var loaded Persisted
	if err := storage.Load(dir, &loaded); err != nil {
		t.Fatal(err)
	}
	st2 := NewState()
	st2.Import(loaded)
	v := st2.History(e.now)
	if v.Weekly.Points == nil || len(v.Weekly.Points) != 0 || v.Weekly.Step != 1800 {
		t.Fatalf("weekly %+v", v.Weekly)
	}
	if len(v.Daily.Points) != 1 || len(v.Monthly.Points) != 1 {
		t.Fatalf("daily %+v monthly %+v", v.Daily, v.Monthly)
	}
}

func TestHistoryAcrossBuckets(t *testing.T) {
	e := newEnv(t, eth(0, 0))
	e.now = time.Date(2026, 12, 11, 12, 0, 0, 0, time.UTC)
	e.c.setRes(routeros.Resource{CPULoad: 1, TotalMem: 100, TotalHDD: 100}, nil)
	for i := 0; i < 11*60/5; i++ {
		e.tick(t, 5*time.Second)
	}
	h := e.st.History(e.now)
	if len(h.Daily.Points) != 3 || len(h.Weekly.Points) != 1 || len(h.Monthly.Points) != 1 {
		t.Fatalf("lens %d %d %d", len(h.Daily.Points), len(h.Weekly.Points), len(h.Monthly.Points))
	}
}

func ifc(name, typ string, rx, tx uint64) routeros.Interface {
	return routeros.Interface{Name: name, Type: typ, Running: true, RxBytes: rx, TxBytes: tx}
}

func traffic(e *env) *TrafficHistory { return e.st.Export().TrafficHistory }

func TestCollectorRecordsGraphedTraffic(t *testing.T) {
	e := newEnv(t, ifc("wan", "ether", 1000, 1000), ifc("lan", "bridge", 0, 0), ifc("lo", "loopback", 0, 0))
	e.c.rules = []routeros.GraphingRule{{Interface: "wan"}}
	e.tick(t, 0)
	if th := traffic(e); len(th.Ifaces) != 0 || !reflect.DeepEqual(th.Graphed, []string{"wan"}) {
		t.Fatalf("first tick must be baseline only: %+v", th)
	}
	e.c.setRx("wan", 6000, 3500)
	e.c.setRx("lan", 100, 100)
	e.tick(t, 5*time.Second)
	th := traffic(e)
	if len(th.Ifaces) != 1 {
		t.Fatalf("%v", th.Ifaces)
	}
	if p := th.Ifaces["wan"].Daily.Points; len(p) != 1 || p[0].Rx != 5000 || p[0].Tx != 2500 || p[0].Ms != 5000 {
		t.Fatalf("%+v", p)
	}
	w := th.Ifaces["wan"] // peaks in bit/s: 5000 B * 8 / 5 s
	if p := w.DailyPeak.Points; len(p) != 1 || p[0].In != 8000 || p[0].Out != 4000 {
		t.Fatalf("daily peak %+v", p)
	}
	if p := w.MonthlyPeak.Points; len(p) != 1 || p[0].In != 8000 || p[0].Out != 4000 {
		t.Fatalf("monthly peak %+v", p)
	}
}

func TestCollectorTrafficFallback(t *testing.T) {
	e := newEnv(t, ifc("wan", "ether", 0, 0), ifc("lan", "bridge", 0, 0), ifc("lo", "loopback", 0, 0))
	e.tick(t, 0) // no rules -> every interface except loopback
	if g := traffic(e).Graphed; !reflect.DeepEqual(g, []string{"lan", "wan"}) {
		t.Fatalf("%v", g)
	}
	e.c.setRx("lan", 10, 10)
	e.tick(t, 5*time.Second) // lan gets data
	e.c.rules = []routeros.GraphingRule{{Interface: "wan"}}
	for i := 0; i < identityEvery; i++ {
		e.tick(t, 5*time.Second)
	}
	th := traffic(e)
	if !reflect.DeepEqual(th.Graphed, []string{"wan"}) || th.Ifaces["lan"] != nil {
		t.Fatalf("explicit rule after refresh: %+v", th)
	}
}

func TestCollectorFallbackKeepsMissingIface(t *testing.T) {
	e := newEnv(t, ifc("wan", "ether", 0, 0), ifc("lte1", "lte", 0, 0))
	e.tick(t, 0)
	e.c.setRx("lte1", 10, 10)
	e.tick(t, 5*time.Second)
	e.c.mu.Lock()
	e.c.ifaces = e.c.ifaces[:1] // lte1 drops out
	e.c.mu.Unlock()
	e.tick(t, 5*time.Second)
	th := traffic(e)
	if th.Ifaces["lte1"] == nil || !slices.Contains(th.Graphed, "lte1") {
		t.Fatalf("lte1 history lost: %+v", th)
	}
}

func TestCollectorRulesRefresh(t *testing.T) {
	e := newEnv(t, eth(0, 0))
	e.c.rulesErr = errors.New("boom")
	e.tick(t, 0) // tick 1: attempt, fails
	if e.c.rulesCalls != 1 {
		t.Fatalf("first tick must fetch rules: %d", e.c.rulesCalls)
	}
	for i := 0; i < identityEvery-1; i++ { // ticks 2..12: backoff
		e.tick(t, time.Second)
	}
	if e.c.rulesCalls != 1 {
		t.Fatalf("must back off after failure: %d", e.c.rulesCalls)
	}
	e.c.rulesErr = nil
	e.tick(t, time.Second) // tick 13: retry, success
	if e.c.rulesCalls != 2 {
		t.Fatalf("must retry after %d ticks: %d", identityEvery, e.c.rulesCalls)
	}
	for i := 0; i < identityEvery-1; i++ {
		e.tick(t, time.Second)
	}
	if e.c.rulesCalls != 2 {
		t.Fatalf("calls=%d before refresh", e.c.rulesCalls)
	}
	e.tick(t, time.Second)
	if e.c.rulesCalls != 3 {
		t.Fatalf("calls=%d after %d ticks", e.c.rulesCalls, identityEvery)
	}
}

func TestCollectorFallbackPrefersLiveIfaces(t *testing.T) {
	var ifaces []routeros.Interface
	for i := 0; i < 18; i++ {
		ifaces = append(ifaces, ifc(fmt.Sprintf("zzz%02d", i), "ether", 0, 0)) // sort after zz_gone
	}
	e := newEnv(t, ifaces...)
	th := NewTrafficHistory()
	th.SetGraphed([]string{"zz_gone"})
	th.Add(e.now, "zz_gone", 1, 1, 5)
	e.st.Import(Persisted{TrafficHistory: th})
	e.tick(t, time.Second) // rules readable, none enabled -> fallback
	g := traffic(e).Graphed
	if len(g) != trafficMaxIfaces || slices.Contains(g, "zz_gone") {
		t.Fatalf("live names must win the cap: %v", g)
	}
}

func TestCollectorFallbackPicksUpNewIfaceWhenRulesUnreadable(t *testing.T) {
	e := newEnv(t, ifc("wan", "ether", 0, 0))
	e.c.rulesErr = errors.New("boom")
	e.tick(t, 0)
	e.c.mu.Lock()
	e.c.ifaces = append(e.c.ifaces, ifc("lan", "bridge", 0, 0))
	e.c.mu.Unlock()
	e.tick(t, time.Second)
	if g := traffic(e).Graphed; !slices.Contains(g, "lan") {
		t.Fatalf("new interface not selected: %v", g)
	}
}

func TestCollectorKeepsPersistedSelectionUntilRulesKnown(t *testing.T) {
	e := newEnv(t, ifc("wan", "ether", 0, 0), ifc("lan", "bridge", 0, 0))
	th := NewTrafficHistory()
	th.SetGraphed([]string{"wan"})
	th.Add(e.now, "wan", 1, 1, 5)
	e.st.Import(Persisted{TrafficHistory: th})
	e.c.rulesErr = errors.New("boom")
	e.tick(t, time.Second)
	if g := traffic(e); !reflect.DeepEqual(g.Graphed, []string{"wan"}) || g.Ifaces["wan"] == nil {
		t.Fatalf("persisted selection lost: %+v", g)
	}
}

func TestCollectorSkipsLongGap(t *testing.T) {
	e := newEnv(t, eth(0, 0))
	e.tick(t, 0)
	e.c.setRx("ether1", 100, 100)
	e.tick(t, 5*time.Second)
	e.c.setRx("ether1", 200, 200)
	e.tick(t, 11*time.Minute)
	pts := traffic(e).Ifaces["ether1"].Daily.Points
	if len(pts) != 1 || pts[0].Rx != 100 {
		t.Fatalf("%+v", pts)
	}
}

// wanUp is a running WAN interface.
func wanUp(name string) routeros.Interface {
	return routeros.Interface{Name: name, Type: "ether", Running: true}
}

func (c *stubClient) setIface(name string, f func(*routeros.Interface)) {
	c.mu.Lock()
	defer c.mu.Unlock()
	for i := range c.ifaces {
		if c.ifaces[i].Name == name {
			f(&c.ifaces[i])
		}
	}
}

func (c *stubClient) setRoutes(r ...routeros.Route) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.wan.Routes = r
}

// calls returns the WAN and Clock call counts.
func (c *stubClient) calls() (wan, clock int) {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.wanCalls, c.clockCalls
}

func (c *stubClient) setWANErr(err error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.wanErr = err
}

func wanStatus(t *testing.T, s Snapshot, name string) WANStatusView {
	t.Helper()
	if s.WAN == nil {
		t.Fatal("WAN nil")
	}
	for _, v := range s.WAN.Status {
		if v.Name == name {
			return v
		}
	}
	t.Fatalf("no status for %q: %+v", name, s.WAN.Status)
	return WANStatusView{}
}

func TestWANStatusOrderAndUnknown(t *testing.T) {
	e := newEnv(t, wanUp("wan"), wanUp("lte"), eth(0, 0))
	e.st.SetSettings(SettingsInput{WAN: ptr("wan,lte,nope")})
	s := e.tick(t, 0)
	if s.WAN == nil || len(s.WAN.Status) != 3 {
		t.Fatalf("status %+v", s.WAN)
	}
	for i, n := range []string{"wan", "lte", "nope"} {
		if s.WAN.Status[i].Name != n {
			t.Fatalf("order %+v", s.WAN.Status)
		}
	}
	if v := s.WAN.Status[0]; v.State != "online" || !v.Since.Equal(e.now) {
		t.Fatalf("wan %+v", v)
	}
	if v := s.WAN.Status[2]; v.State != "unknown" || v.Reason != "not found" {
		t.Fatalf("nope %+v", v)
	}
	if _, ok := e.st.Export().WANStatus["nope"]; ok {
		t.Fatal("unknown iface must not be tracked")
	}
}

func TestWANRouteOutage(t *testing.T) {
	e := newEnv(t, wanUp("wan"))
	e.st.SetSettings(SettingsInput{WAN: ptr("wan")})
	e.c.setRoutes(routeros.Route{ID: "*1", ImmediateGW: "1.2.3.4%wan", Active: true})
	s := e.tick(t, 0)
	if v := wanStatus(t, s, "wan"); v.State != "online" || v.Outages != 0 {
		t.Fatalf("%+v", v)
	}
	t1 := e.now
	// unresolved gateway: immediate-gw gone, remembered by route ID
	e.c.setRoutes(routeros.Route{ID: "*1", Gateway: "1.2.3.4", Inactive: true})
	s = e.tick(t, 10*time.Second)
	v := wanStatus(t, s, "wan")
	if v.State != "offline" || v.Reason != ReasonGateway || v.Outages != 1 ||
		!v.LastUp.Equal(t1) || !v.Since.Equal(e.now) || !v.LastDown.Equal(e.now) {
		t.Fatalf("%+v", v)
	}
	e.c.setRoutes(routeros.Route{ID: "*1", ImmediateGW: "1.2.3.4%wan", Active: true})
	s = e.tick(t, 10*time.Second)
	if v := wanStatus(t, s, "wan"); v.State != "online" || v.Reason != "" || !v.Since.Equal(e.now) || v.Outages != 1 {
		t.Fatalf("%+v", v)
	}
}

func TestWANLinkDown(t *testing.T) {
	e := newEnv(t, wanUp("wan"))
	e.st.SetSettings(SettingsInput{WAN: ptr("wan")})
	e.tick(t, 0)
	down := e.now.Add(5 * time.Second)
	e.c.setIface("wan", func(i *routeros.Interface) {
		i.Running, i.LinkDowns = false, 1
		i.LastLinkDown = down.In(time.UTC).Format(time.DateTime) // stub clock is UTC
	})
	s := e.tick(t, 10*time.Second)
	v := wanStatus(t, s, "wan")
	if v.State != "offline" || v.Reason != ReasonLinkDown || v.Outages != 1 ||
		!v.LastDown.Equal(down) || !v.Since.Equal(down) {
		t.Fatalf("%+v", v)
	}
}

func TestWANFetchErrorLinkOnly(t *testing.T) {
	e := newEnv(t, wanUp("wan"))
	var buf bytes.Buffer
	e.col.log = slog.New(slog.NewTextHandler(&buf, nil))
	e.st.SetSettings(SettingsInput{WAN: ptr("wan")})
	e.c.setRoutes(routeros.Route{ID: "*1", ImmediateGW: "1.2.3.4%wan", Inactive: true})
	e.c.wanErr = errors.New("boom")
	e.tick(t, 0)
	s := e.tick(t, time.Second)
	if v := wanStatus(t, s, "wan"); v.State != "online" {
		t.Fatalf("link-only: %+v", v)
	}
	if n := strings.Count(buf.String(), "WAN fetch failed"); n != 1 {
		t.Fatalf("warnings %d:\n%s", n, buf.String())
	}
	e.c.mu.Lock()
	e.c.wanErr = nil
	e.c.mu.Unlock()
	s = e.tick(t, time.Second)
	if v := wanStatus(t, s, "wan"); v.State != "offline" || v.Reason != ReasonGateway {
		t.Fatalf("%+v", v)
	}
	if !strings.Contains(buf.String(), "WAN data readable again") {
		t.Fatalf("no recovery log:\n%s", buf.String())
	}
}

func TestWANNotFetchedWithoutList(t *testing.T) {
	e := newEnv(t, wanUp("wan"))
	for i := 0; i < identityEvery+1; i++ {
		e.tick(t, time.Second)
	}
	if w, c := e.c.calls(); w != 0 || c != 0 {
		t.Fatalf("wan %d clock %d", w, c)
	}
	if e.st.Export().WANStatus == nil {
		t.Fatal("nil map")
	}
}

func TestWANClockCadence(t *testing.T) {
	e := newEnv(t, wanUp("wan"))
	e.st.SetSettings(SettingsInput{WAN: ptr("wan")})
	e.c.mu.Lock()
	e.c.clockErr = errors.New("boom")
	e.c.mu.Unlock()
	e.tick(t, 0)
	for i := 0; i < identityEvery-1; i++ {
		e.tick(t, time.Second)
	}
	if w, c := e.c.calls(); c != 1 || w != identityEvery {
		t.Fatalf("clock %d wan %d", c, w)
	}
	e.c.mu.Lock()
	e.c.clockErr = nil
	e.c.mu.Unlock()
	e.tick(t, time.Second)
	if _, c := e.c.calls(); c != 2 {
		t.Fatalf("clock %d", c)
	}
}

func TestWANRemovedNameDropsTrack(t *testing.T) {
	e := newEnv(t, wanUp("wan"), wanUp("lte"))
	e.st.SetSettings(SettingsInput{WAN: ptr("wan,lte")})
	e.tick(t, 0)
	if ws := e.st.Export().WANStatus; len(ws) != 2 {
		t.Fatalf("%+v", ws)
	}
	e.st.SetSettings(SettingsInput{WAN: ptr("wan")})
	e.tick(t, time.Second)
	if ws := e.st.Export().WANStatus; len(ws) != 1 || ws["wan"].Since.IsZero() {
		t.Fatalf("%+v", ws)
	}
	e.st.SetSettings(SettingsInput{WAN: ptr("")})
	e.tick(t, time.Second)
	if ws := e.st.Export().WANStatus; len(ws) != 0 {
		t.Fatalf("%+v", ws)
	}
}

func TestWANRouterReboot(t *testing.T) {
	e := newEnv(t, wanUp("wan"))
	e.st.SetSettings(SettingsInput{WAN: ptr("wan")})
	e.c.res = routeros.Resource{Uptime: time.Hour}
	e.tick(t, 0)
	e.c.res.Uptime = 30 * time.Second
	s := e.tick(t, time.Minute)
	v := wanStatus(t, s, "wan")
	if v.State != "online" || v.Outages != 1 || !v.LastDown.Equal(e.now.Add(-30*time.Second)) {
		t.Fatalf("%+v", v)
	}
}

func TestWANPersistAcrossRestart(t *testing.T) {
	e := newEnv(t, routeros.Interface{Name: "wan", Type: "ether", Running: true, LinkDowns: 2})
	e.st.SetSettings(SettingsInput{WAN: ptr("wan")})
	e.c.res = routeros.Resource{Uptime: time.Hour}
	e.c.setRoutes(routeros.Route{ID: "*1", ImmediateGW: "1.2.3.4%wan", Active: true})
	e.tick(t, 0)
	e.c.setRoutes(routeros.Route{ID: "*1", ImmediateGW: "1.2.3.4%wan", Inactive: true})
	e.c.res.Uptime += 10 * time.Second
	e.tick(t, 10*time.Second)
	e.c.setRoutes(routeros.Route{ID: "*1", ImmediateGW: "1.2.3.4%wan", Active: true})
	e.c.res.Uptime += 10 * time.Second
	s := e.tick(t, 10*time.Second)
	before := wanStatus(t, s, "wan")
	if before.Outages != 3 || before.State != "online" {
		t.Fatalf("%+v", before)
	}

	e2 := newEnv(t, routeros.Interface{Name: "wan", Type: "ether", Running: true, LinkDowns: 2})
	e2.st.Import(e.st.Export())
	e2.now = e.now
	e2.c.res = routeros.Resource{Uptime: e.c.res.Uptime + time.Minute}
	e2.c.setRoutes(routeros.Route{ID: "*1", ImmediateGW: "1.2.3.4%wan", Active: true})
	s = e2.tick(t, time.Minute)
	v := wanStatus(t, s, "wan")
	if v.State != "online" || v.Outages != 3 || !v.Since.Equal(before.Since) || !v.LastUp.Equal(before.LastUp) {
		t.Fatalf("after restart %+v, before %+v", v, before)
	}
	e2.c.setRoutes(routeros.Route{ID: "*1", ImmediateGW: "1.2.3.4%wan", Inactive: true})
	e2.c.res.Uptime += 10 * time.Second
	s = e2.tick(t, 10*time.Second)
	if v := wanStatus(t, s, "wan"); v.State != "offline" || v.Outages != 4 {
		t.Fatalf("%+v", v)
	}
}

func TestWANUsesRouterClock(t *testing.T) {
	e := newEnv(t, routeros.Interface{Name: "wan", Type: "ether", LinkDowns: 1, LastLinkDown: "2026-12-17 03:09:19"},
		routeros.Interface{Name: "lte", Type: "lte", Running: true, LastLinkUp: "2026-12-17 03:30:00"})
	e.c.loc = time.FixedZone("CET", 3600)
	e.now = time.Date(2026, 12, 17, 4, 0, 0, 0, time.UTC)
	e.st.SetSettings(SettingsInput{WAN: ptr("wan,lte")})
	s := e.tick(t, 0)
	v := wanStatus(t, s, "wan")
	want := time.Date(2026, 12, 17, 2, 9, 19, 0, time.UTC)
	if v.State != "offline" || v.Reason != ReasonLinkDown || !v.LastDown.Equal(want) {
		t.Fatalf("%+v want LastDown %v", v, want)
	}
	v = wanStatus(t, s, "lte")
	if want := time.Date(2026, 12, 17, 2, 30, 0, 0, time.UTC); v.State != "online" || !v.Since.Equal(want) {
		t.Fatalf("%+v want Since %v", v, want)
	}
}

func TestWANUnparsableLinkTime(t *testing.T) {
	e := newEnv(t, wanUp("wan"))
	e.st.SetSettings(SettingsInput{WAN: ptr("wan")})
	e.tick(t, 0)
	e.c.setIface("wan", func(i *routeros.Interface) {
		i.Running, i.LinkDowns, i.LastLinkDown = false, 1, "garbage"
	})
	s := e.tick(t, 10*time.Second)
	if v := wanStatus(t, s, "wan"); v.State != "offline" || v.Outages != 1 ||
		!v.LastDown.Equal(e.now) || !v.Since.Equal(e.now) {
		t.Fatalf("%+v", v)
	}
}

func TestWANOutageKeptAcrossFailedFetch(t *testing.T) {
	e := newEnv(t, wanUp("wan"))
	e.st.SetSettings(SettingsInput{WAN: ptr("wan")})
	e.c.setRoutes(routeros.Route{ID: "*1", ImmediateGW: "1.2.3.4%wan", Active: true})
	e.tick(t, 0)
	e.c.setRoutes(routeros.Route{ID: "*1", ImmediateGW: "1.2.3.4%wan", Inactive: true})
	down := wanStatus(t, e.tick(t, 10*time.Second), "wan")
	if down.State != "offline" || down.Reason != ReasonGateway || down.Outages != 1 {
		t.Fatalf("%+v", down)
	}
	same := func(v WANStatusView) bool {
		return v.State == "offline" && v.Reason == ReasonGateway && v.Outages == 1 &&
			v.Since.Equal(down.Since) && v.LastDown.Equal(down.LastDown) && v.LastUp.Equal(down.LastUp)
	}
	e.c.setWANErr(errors.New("boom"))
	if v := wanStatus(t, e.tick(t, 10*time.Second), "wan"); !same(v) {
		t.Fatalf("failed fetch: %+v", v)
	}
	if tr := e.st.Export().WANStatus["wan"]; tr.Online || tr.Reason != ReasonGateway {
		t.Fatalf("track %+v", tr)
	}
	e.c.setWANErr(nil)
	if v := wanStatus(t, e.tick(t, 10*time.Second), "wan"); !same(v) {
		t.Fatalf("still inactive: %+v", v)
	}
	e.c.setRoutes(routeros.Route{ID: "*1", ImmediateGW: "1.2.3.4%wan", Active: true})
	if v := wanStatus(t, e.tick(t, 10*time.Second), "wan"); v.State != "online" || v.Outages != 1 || !v.Since.Equal(e.now) {
		t.Fatalf("%+v", v)
	}
}

func TestWANLinkDownDuringFailedFetch(t *testing.T) {
	e := newEnv(t, wanUp("wan"))
	e.st.SetSettings(SettingsInput{WAN: ptr("wan")})
	e.c.setRoutes(routeros.Route{ID: "*1", ImmediateGW: "1.2.3.4%wan", Inactive: true})
	e.tick(t, 0) // offline: gateway
	e.c.setWANErr(errors.New("boom"))
	e.c.setIface("wan", func(i *routeros.Interface) { i.Running, i.LinkDowns = false, 1 })
	if v := wanStatus(t, e.tick(t, 10*time.Second), "wan"); v.State != "offline" || v.Reason != ReasonLinkDown {
		t.Fatalf("%+v", v)
	}
}

func TestCheckRetentionPersistsOnlyWhenRemoved(t *testing.T) {
	e := newEnv(t, eth(0, 0))
	var persists int
	e.col.persist = func(Persisted) error { persists++; return nil }
	old := e.now.AddDate(0, 0, -45).Format(dayFormat)
	imp := emptyPersisted()
	imp.Daily["ether1"] = map[string]Bytes{old: {Rx: 1}}
	e.st.Import(imp)
	e.c.err = errors.New("router down") // apply never runs, so it never prunes
	if err := e.col.Tick(context.Background()); err == nil {
		t.Fatal("tick should fail")
	}

	var before []time.Time
	files := 0
	e.col.SetRetention(time.Hour, func(b time.Time) (int, error) {
		before = append(before, b)
		return files, nil
	})
	if err := e.col.CheckRetention(); err != nil {
		t.Fatal(err)
	}
	if _, ok := e.st.Export().Daily["ether1"][old]; ok {
		t.Fatal("old day survived")
	}
	if persists != 1 {
		t.Fatalf("persists = %d; want 1", persists)
	}
	if want := e.now.Add(-keepDays * 24 * time.Hour); len(before) != 1 || !before[0].Equal(want) {
		t.Fatalf("cleanFiles before = %v; want [%v]", before, want)
	}

	files = 2 // files removed, but nothing left in state
	if err := e.col.CheckRetention(); err != nil {
		t.Fatal(err)
	}
	if persists != 1 {
		t.Fatalf("persists after no-op check = %d; want 1", persists)
	}
}

func TestCheckRetentionReturnsErrors(t *testing.T) {
	e := newEnv(t)
	ferr, perr := errors.New("files"), errors.New("disk")
	e.col.persist = func(Persisted) error { return perr }
	imp := emptyPersisted()
	imp.Daily["x"] = map[string]Bytes{e.now.AddDate(0, 0, -45).Format(dayFormat): {Rx: 1}}
	e.st.Import(imp)
	e.col.SetRetention(time.Hour, func(time.Time) (int, error) { return 0, ferr })
	err := e.col.CheckRetention()
	if !errors.Is(err, ferr) || !errors.Is(err, perr) {
		t.Fatalf("err = %v; want both errors", err)
	}
}

// runRetention runs a real-clock collector (1h poll and persist) for d with
// the given retention interval; it returns the cleanFiles call count and
// whether the first call came before the first poll.
func runRetention(t *testing.T, every, d time.Duration) (int32, bool) {
	t.Helper()
	e := newEnv(t, eth(0, 0))
	col := NewCollector(e.c, e.st, func(Persisted) error { return nil },
		time.Hour, time.Hour, time.Now, slog.New(slog.NewTextHandler(io.Discard, nil)))
	var n atomic.Int32
	var firstBeforePoll atomic.Bool
	col.SetRetention(every, func(time.Time) (int, error) {
		if n.Add(1) == 1 {
			firstBeforePoll.Store(e.st.Snapshot().UpdatedAt.IsZero())
		}
		return 0, nil
	})
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() { col.Run(ctx); close(done) }()
	time.Sleep(d)
	cancel()
	<-done
	return n.Load(), firstBeforePoll.Load()
}

func TestRunChecksRetentionAtStartAndOnInterval(t *testing.T) {
	n, atStart := runRetention(t, 20*time.Millisecond, 300*time.Millisecond)
	if n < 5 {
		t.Errorf("retention checks in 300ms with 20ms interval = %d; want >= 5", n)
	}
	if !atStart {
		t.Error("first retention check should run at start, before the first poll")
	}
}

func TestRunRetentionOnlyAtStartWithDailyInterval(t *testing.T) {
	n, atStart := runRetention(t, 24*time.Hour, 200*time.Millisecond)
	if n != 1 || !atStart {
		t.Errorf("checks = %d, atStart = %v; want exactly 1 at start", n, atStart)
	}
	e := newEnv(t) // no SetRetention: cleanFiles is nil
	if err := e.col.CheckRetention(); err != nil {
		t.Fatal(err)
	}
}

// After a clock jump, day buckets dated after tomorrow are dropped by a poll.
func TestTickDropsFutureDays(t *testing.T) {
	e := newEnv(t, eth(0, 0))
	d := func(off int) string { return e.now.AddDate(0, 0, off).Format(dayFormat) }
	p := futurePersisted(d)
	for _, mac := range []string{"AA:01", "JJ:01", "BB:01", "CC:01", "DD:01"} {
		p.ClientLastSeen[mac] = e.now.Unix() // recently seen: not forgotten as never seen
	}
	e.st.Import(p)
	e.tick(t, 0)
	checkNoFutureDays(t, e.st.Export(), d)
}

func TestSetRetentionIgnoresNonPositiveInterval(t *testing.T) {
	e := newEnv(t, eth(0, 0))
	for _, d := range []time.Duration{0, -time.Second} {
		e.col.SetRetention(d, nil)
		if e.col.retentionEvery != 24*time.Hour {
			t.Fatalf("SetRetention(%v) set interval %v; want 24h kept", d, e.col.retentionEvery)
		}
	}
}

// A poll while the router clock is not set (1970 until NTP syncs) keeps the
// day buckets recorded at real dates instead of treating them as future.
func TestTickKeepsDaysWhileClockUnset(t *testing.T) {
	e := newEnv(t, eth(0, 0))
	d := func(off int) string { return e.now.AddDate(0, 0, off).Format(dayFormat) }
	imp := futurePersisted(d)
	e.st.Import(futurePersisted(d)) // Import keeps the maps; imp stays as expected
	e.now = unsetClock
	e.tick(t, 0)
	p := e.st.Export()
	for k, days := range imp.Daily {
		for day := range days {
			if _, ok := p.Daily[k][day]; !ok {
				t.Errorf("Daily[%s] lost %s", k, day)
			}
		}
	}
	for k, days := range imp.ClientDaily {
		for day := range days {
			if _, ok := p.ClientDaily[k][day]; !ok {
				t.Errorf("ClientDaily[%s] lost %s", k, day)
			}
		}
	}
	for mac := range imp.ClientPorts {
		if _, ok := p.ClientPorts[mac]; !ok {
			t.Errorf("ClientPorts lost %s", mac)
		}
	}
}

// Polls while the router clock is not set keep the graph history and write
// no 1970 day buckets, ports or WAN times; live values are still shown, and
// once the clock is back the counters continue without double counting.
func TestTickKeepsHistoryWhileClockUnset(t *testing.T) {
	e := newEnv(t, ifc("ether1", "ether", 0, 0))
	e.c.rules = []routeros.GraphingRule{{Interface: "ether1"}}
	e.st.SetSettings(SettingsInput{WAN: ptr("ether1")})
	e.c.setClients(clientA(0, 0), nil)
	var rx uint64
	for i := 0; i < 4; i++ {
		rx += 1000
		e.c.setRx("ether1", rx, rx)
		e.c.setClients(clientA(rx, rx), nil)
		e.tick(t, 5*time.Second)
	}
	before := e.st.Export()
	if it := before.TrafficHistory.Ifaces["ether1"]; len(before.ResourceHistory.Daily.Points) == 0 || len(it.Daily.Points) == 0 || len(it.DailyPeak.Points) == 0 || it.Open == nil {
		t.Fatalf("no history recorded: %+v", before)
	}
	real := e.now

	e.now = unsetClock
	rx += 500
	e.c.setRx("ether1", rx, rx)
	e.c.setClients(clientA(rx, rx), nil)
	e.tick(t, 0)
	e.tick(t, 5*time.Second)
	if s := e.st.Snapshot(); len(s.Interfaces) != 1 || len(s.Clients) != 1 || s.WAN == nil {
		t.Fatalf("live snapshot missing: %+v", s)
	}
	after := e.st.Export()
	if !reflect.DeepEqual(after.ResourceHistory, before.ResourceHistory) {
		t.Errorf("ResourceHistory changed:\nbefore %+v\nafter  %+v", before.ResourceHistory, after.ResourceHistory)
	}
	if !reflect.DeepEqual(after.TrafficHistory, before.TrafficHistory) {
		t.Errorf("TrafficHistory changed")
	}
	if !reflect.DeepEqual(after.Daily, before.Daily) || !reflect.DeepEqual(after.ClientDaily, before.ClientDaily) {
		t.Errorf("day buckets changed:\nDaily %v\nClientDaily %v", after.Daily, after.ClientDaily)
	}
	if !reflect.DeepEqual(after.ClientPorts, before.ClientPorts) {
		t.Errorf("ClientPorts changed: %v", after.ClientPorts)
	}
	if !reflect.DeepEqual(after.WANStatus, before.WANStatus) || !after.CountersAt.Equal(before.CountersAt) {
		t.Errorf("WAN/CountersAt changed: %+v %v", after.WANStatus, after.CountersAt)
	}

	// clock back: the bytes of the unset polls are not counted again
	e.now = real
	rx += 2000
	e.c.setRx("ether1", rx, rx)
	e.c.setClients(clientA(rx, rx), nil)
	e.tick(t, 5*time.Second)
	e.tick(t, 5*time.Second)
	today := real.Format(dayFormat)
	p := e.st.Export()
	if got, want := p.Daily["ether1"][today], (Bytes{Rx: 5000, Tx: 5000}); got != want {
		t.Errorf("Daily = %v, want %v", got, want)
	}
	if got, want := p.ClientDaily["AA:01"][today], (Bytes{Rx: 5000, Tx: 5000}); got != want {
		t.Errorf("ClientDaily = %v, want %v", got, want)
	}
	if !p.CountersAt.Equal(e.now) {
		t.Errorf("CountersAt = %v, want %v", p.CountersAt, e.now)
	}
	if n := len(p.ResourceHistory.Daily.Points); n < len(before.ResourceHistory.Daily.Points) {
		t.Errorf("resource points %d < %d", n, len(before.ResourceHistory.Daily.Points))
	}
	var sum uint64
	for _, pt := range p.TrafficHistory.Ifaces["ether1"].Daily.Points {
		sum += pt.Rx
	}
	if sum < 3000 {
		t.Errorf("traffic history rx = %d, want >= 3000 (kept)", sum)
	}
}

// CheckRetention with the router clock not set removes nothing, does not
// persist and does not clean files (their mtimes cannot be compared to now).
func TestCheckRetentionSkippedWhileClockUnset(t *testing.T) {
	e := newEnv(t, eth(0, 0))
	var persists, cleans int
	e.col.persist = func(Persisted) error { persists++; return nil }
	e.col.SetRetention(time.Hour, func(time.Time) (int, error) { cleans++; return 0, nil })
	old := e.now.AddDate(0, 0, -45).Format(dayFormat)
	mk := func() Persisted {
		p := emptyPersisted()
		p.Daily["ether1"] = map[string]Bytes{old: {Rx: 1}, e.now.Format(dayFormat): {Rx: 1}}
		return p
	}
	imp := mk()
	e.st.Import(mk()) // Import keeps the maps; imp stays as expected
	e.now = unsetClock
	if err := e.col.CheckRetention(); err != nil {
		t.Fatal(err)
	}
	if persists != 0 || cleans != 0 {
		t.Fatalf("persists = %d, cleanFiles calls = %d; want 0, 0", persists, cleans)
	}
	if !reflect.DeepEqual(e.st.Export().Daily, imp.Daily) {
		t.Fatalf("Daily = %v; want unchanged %v", e.st.Export().Daily, imp.Daily)
	}
}
