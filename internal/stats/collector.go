package stats

import (
	"context"
	"log/slog"
	"sort"
	"sync"
	"time"

	"github.com/mjaniszew/mikroarm5-dashboards/internal/routeros"
)

const (
	dayFormat = "2006-01-02"
	keepDays  = 30
	bitsPerB  = 8

	identityEvery   = 12              // fetch identity every Nth tick
	rebootTolerance = 5 * time.Second // slack for uptime second-truncation
)

// Collector polls the router and updates State.
type Collector struct {
	client       routeros.Client
	st           *State
	persist      func(Persisted) error
	poll         time.Duration
	persistEvery time.Duration
	now          func() time.Time
	log          *slog.Logger

	prevTick   time.Time     // in-memory only; zero until first successful tick
	prevUptime time.Duration // router uptime at prevTick
	identAge   int           // ticks since identity was last fetched

	// connection-tracking state for client traffic, in memory only
	lastConns       map[string]Bytes // raw counters per connKey at prevClientsTick
	prevClientsTick time.Time        // zero until the first successful clients fetch
	clientsReboot   bool             // router rebooted since prevClientsTick

	persistMu sync.Mutex // serialises persist calls (collector vs HTTP handler)
}

// NewCollector builds a collector. now and logger may be nil.
func NewCollector(client routeros.Client, st *State, persist func(Persisted) error,
	poll, persistEvery time.Duration, now func() time.Time, logger *slog.Logger) *Collector {
	if now == nil {
		now = time.Now
	}
	if logger == nil {
		logger = slog.Default()
	}
	return &Collector{client: client, st: st, persist: persist, poll: poll,
		persistEvery: persistEvery, now: now, log: logger}
}

// PersistNow saves the current persisted state immediately.
func (c *Collector) PersistNow() error {
	c.persistMu.Lock()
	defer c.persistMu.Unlock()
	return c.persist(c.st.Export())
}

// Tick performs one poll of the router. Identity and health are non-fatal.
func (c *Collector) Tick(ctx context.Context) error {
	res, err := c.client.Resource(ctx)
	if err == nil {
		var ifaces []routeros.Interface
		ifaces, err = c.client.Interfaces(ctx)
		if err == nil {
			h, hErr := c.client.Health(ctx)
			if hErr != nil {
				c.log.Warn("health fetch failed", "err", hErr)
				h = routeros.Health{}
			}
			var identity string
			haveIdentity := false
			c.identAge++
			if c.identAge >= identityEvery || c.st.Snapshot().Identity == "" {
				var idErr error
				if identity, idErr = c.client.Identity(ctx); idErr != nil {
					c.log.Warn("identity fetch failed", "err", idErr)
				} else {
					haveIdentity = true
					c.identAge = 0
				}
			}
			cd, cErr := c.client.Clients(ctx)
			if cErr != nil {
				c.log.Warn("clients fetch failed", "err", cErr)
			}
			c.apply(res, h, ifaces, identity, haveIdentity, cd, cErr)
			return nil
		}
	}
	c.st.mu.Lock()
	c.st.snap.Stale = true
	c.st.snap.LastError = err.Error()
	c.st.mu.Unlock()
	return err
}

func (c *Collector) apply(res routeros.Resource, h routeros.Health, ifaces []routeros.Interface,
	identity string, haveIdentity bool, cd routeros.ClientData, cErr error) {
	now := c.now().Local()
	today := now.Format(dayFormat)
	cutoff := now.AddDate(0, 0, -(keepDays - 1)).Format(dayFormat)

	var elapsed float64
	if !c.prevTick.IsZero() {
		elapsed = now.Sub(c.prevTick).Seconds()
	}

	st := c.st
	st.mu.Lock()
	defer st.mu.Unlock()

	st.p.ResourceHistory.Add(now, res)

	// Router reboot: counters restarted from zero, so deltas are the raw
	// values. In-process we compare uptimes; after a restart of this process
	// the router rebooted if its uptime is shorter than the time since the
	// persisted counters were recorded.
	rebooted := false
	if !c.prevTick.IsZero() {
		rebooted = res.Uptime < c.prevUptime
	} else if !st.p.CountersAt.IsZero() {
		rebooted = res.Uptime+rebootTolerance < now.Sub(st.p.CountersAt)
	}

	views := make([]IfaceView, 0, len(ifaces))
	seen := make([]string, 0, len(ifaces))
	var bridges []string
	for _, in := range ifaces {
		seen = append(seen, in.Name)
		if in.Type == "bridge" {
			bridges = append(bridges, in.Name)
		}
		v := IfaceView{Name: in.Name, Type: in.Type, Running: in.Running, Physical: in.Physical()}

		// Baseline rules: an interface with no previous counter is baseline only
		// (no rate, no bytes). When counters were imported from disk after a
		// restart, the first tick still reports rate 0 (no prevTick), but the
		// delta since the persisted counters is attributed to the day of this
		// tick (traffic during downtime lands on today). A counter below the
		// last one means reset/reboot, so the new value is the delta.
		if last, ok := st.p.LastCounters[in.Name]; ok {
			drx, dtx := delta(in.RxBytes, last.Rx), delta(in.TxBytes, last.Tx)
			if rebooted {
				drx, dtx = in.RxBytes, in.TxBytes
			}
			if elapsed > 0 {
				v.RxBps = float64(drx) * bitsPerB / elapsed
				v.TxBps = float64(dtx) * bitsPerB / elapsed
			}
			if drx > 0 || dtx > 0 {
				days := st.p.Daily[in.Name]
				if days == nil {
					days = map[string]Bytes{}
					st.p.Daily[in.Name] = days
				}
				b := days[today]
				b.Rx += drx
				b.Tx += dtx
				days[today] = b
			}
		}
		st.p.LastCounters[in.Name] = Bytes{Rx: in.RxBytes, Tx: in.TxBytes}
		views = append(views, v)
	}

	// drop counters of interfaces that vanished: if they come back they are
	// baseline-only again.
	inPoll := make(map[string]bool, len(seen))
	for _, n := range seen {
		inPoll[n] = true
	}
	for name := range st.p.LastCounters {
		if !inPoll[name] {
			delete(st.p.LastCounters, name)
		}
	}
	st.p.LastUptimeSeconds = int64(res.Uptime / time.Second)
	st.p.CountersAt = now

	// prune old buckets (history of vanished interfaces is kept until it ages out)
	pruneDaily(st.p.Daily, cutoff)

	var totalRx, totalTx float64
	for i := range views {
		for _, b := range st.p.Daily[views[i].Name] {
			views[i].Rx30d += b.Rx
			views[i].Tx30d += b.Tx
		}
		if views[i].Physical {
			totalRx += views[i].RxBps
			totalTx += views[i].TxBps
		}
	}
	sort.Slice(views, func(i, j int) bool { return views[i].Name < views[j].Name })

	var wan *WANView
	if names := st.p.Settings.WANInterfaces; len(names) > 0 {
		wan = &WANView{}
		byName := make(map[string]IfaceView, len(views))
		for _, v := range views {
			byName[v.Name] = v
		}
		for _, n := range names {
			if v, ok := byName[n]; ok {
				wan.RxBps += v.RxBps
				wan.TxBps += v.TxBps
				wan.Interfaces = append(wan.Interfaces, n)
			} else {
				wan.Unknown = append(wan.Unknown, n)
			}
		}
	}

	if !haveIdentity {
		identity = st.snap.Identity
	}
	st.seen = seen
	prev := st.snap
	st.snap = Snapshot{
		Identity:     identity,
		Resource:     res,
		TemperatureC: h.TemperatureC,
		TotalRxBps:   totalRx,
		TotalTxBps:   totalTx,
		WAN:          wan,
		Interfaces:   views,
		UpdatedAt:    now,
	}
	c.clientsReboot = c.clientsReboot || rebooted
	if cErr != nil {
		st.snap.Clients, st.snap.ClientsAt = prev.Clients, prev.ClientsAt
		st.snap.ClientsError = cErr.Error()
	} else {
		c.applyClients(now, cutoff, cd, bridges)
	}
	c.prevTick = now
	c.prevUptime = res.Uptime
}

// pruneDaily deletes days before cutoff and keys left without days.
func pruneDaily(m map[string]map[string]Bytes, cutoff string) {
	for k, days := range m {
		for d := range days {
			if d < cutoff {
				delete(days, d)
			}
		}
		if len(days) == 0 {
			delete(m, k)
		}
	}
}

func delta(cur, last uint64) uint64 {
	if cur < last {
		return cur
	}
	return cur - last
}

// Run polls until ctx is done, persisting periodically and once on exit.
func (c *Collector) Run(ctx context.Context) {
	pollT := time.NewTicker(c.poll)
	persistT := time.NewTicker(c.persistEvery)
	defer pollT.Stop()
	defer persistT.Stop()

	tick := func() {
		if err := c.Tick(ctx); err != nil && ctx.Err() == nil {
			c.log.Error("poll failed", "err", err)
		}
	}
	tick()
	for {
		select {
		case <-ctx.Done():
			if err := c.PersistNow(); err != nil {
				c.log.Error("final persist failed", "err", err)
			}
			return
		case <-pollT.C:
			tick()
		case <-persistT.C:
			if err := c.PersistNow(); err != nil {
				c.log.Error("persist failed", "err", err)
			}
		}
	}
}
