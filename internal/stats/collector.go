package stats

import (
	"context"
	"log/slog"
	"sort"
	"time"

	"github.com/mjaniszew/mikroarm5-dashboards/internal/routeros"
)

const (
	dayFormat = "2006-01-02"
	keepDays  = 30
	bitsPerB  = 8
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

	prevTick time.Time // in-memory only; zero until first successful tick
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
	return c.persist(c.st.Export())
}

// Tick performs one poll of the router.
func (c *Collector) Tick(ctx context.Context) error {
	res, err := c.client.Resource(ctx)
	if err == nil {
		var h routeros.Health
		var ifaces []routeros.Interface
		h, err = c.client.Health(ctx)
		if err == nil {
			ifaces, err = c.client.Interfaces(ctx)
		}
		if err == nil {
			identity, idErr := c.client.Identity(ctx)
			if idErr != nil {
				c.log.Warn("identity fetch failed", "err", idErr)
			}
			c.apply(res, h, ifaces, identity, idErr == nil)
			return nil
		}
	}
	c.st.mu.Lock()
	c.st.snap.Stale = true
	c.st.snap.LastError = err.Error()
	c.st.mu.Unlock()
	return err
}

func (c *Collector) apply(res routeros.Resource, h routeros.Health, ifaces []routeros.Interface, identity string, haveIdentity bool) {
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

	views := make([]IfaceView, 0, len(ifaces))
	seen := make([]string, 0, len(ifaces))
	for _, in := range ifaces {
		seen = append(seen, in.Name)
		v := IfaceView{Name: in.Name, Type: in.Type, Running: in.Running, Physical: in.Physical()}

		// Baseline rules: an interface with no previous counter is baseline only
		// (no rate, no bytes). When counters were imported from disk after a
		// restart, the first tick still reports rate 0 (no prevTick), but the
		// delta since the persisted counters is attributed to the day of this
		// tick (traffic during downtime lands on today). A counter below the
		// last one means reset/reboot, so the new value is the delta.
		if last, ok := st.p.LastCounters[in.Name]; ok {
			drx, dtx := delta(in.RxBytes, last.Rx), delta(in.TxBytes, last.Tx)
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

	// prune old buckets (history of vanished interfaces is kept until it ages out)
	for name, days := range st.p.Daily {
		for d := range days {
			if d < cutoff {
				delete(days, d)
			}
		}
		if len(days) == 0 {
			delete(st.p.Daily, name)
		}
	}

	var total float64
	for i := range views {
		for _, b := range st.p.Daily[views[i].Name] {
			views[i].Rx30d += b.Rx
			views[i].Tx30d += b.Tx
		}
		if views[i].Physical {
			total += views[i].RxBps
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
	st.snap = Snapshot{
		Identity:     identity,
		Resource:     res,
		TemperatureC: h.TemperatureC,
		TotalRxBps:   total,
		WAN:          wan,
		Interfaces:   views,
		UpdatedAt:    now,
	}
	c.prevTick = now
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
