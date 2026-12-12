package stats

import (
	"context"
	"errors"
	"io"
	"log/slog"
	"reflect"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/mjaniszew/mikroarm5-dashboards/internal/routeros"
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
}

func (c *stubClient) Resource(context.Context) (routeros.Resource, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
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
func (c *stubClient) Identity(context.Context) (string, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.idCalls++
	return c.identity, c.idErr
}
func (c *stubClient) Clients(context.Context) (routeros.ClientData, error) {
	return routeros.ClientData{}, nil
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
