package stats

import (
	"context"
	"errors"
	"log/slog"
	"maps"
	"slices"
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
	// retention check cadence and the hook that deletes leftover files
	// older than a cutoff; cleanFiles may be nil
	retentionEvery time.Duration
	cleanFiles     func(before time.Time) (int, error)
	now            func() time.Time
	log            *slog.Logger

	prevTick   time.Time     // in-memory only; zero until first successful tick
	prevUptime time.Duration // router uptime at prevTick
	identAge   int           // ticks since identity was last fetched

	// connection-tracking state for client traffic, in memory only
	lastConns       map[string]Bytes // raw counters per connKey at prevClientsTick
	prevClientsTick time.Time        // zero until the first successful clients fetch
	clientsReboot   bool             // router rebooted since prevClientsTick

	// RouterOS Graphing rules, in memory only; see graphedNames
	rules        []routeros.GraphingRule
	rulesKnown   bool // rules fetched successfully at least once
	rulesAge     int  // ticks since rules were last fetched or tried
	rulesFailing bool // last rules fetch failed
	selInit      bool // keepLoaded decided (first apply)
	keepLoaded   bool // selection loaded from disk; kept until rules are known

	// WAN status inputs, in memory only
	routes       routeMemory    // default route ID -> interface
	wanFailing   bool           // last WAN data fetch failed
	loc          *time.Location // router time zone; last good Clock result
	clockTried   bool           // Clock fetched or tried at least once
	clockAge     int            // ticks since Clock was last fetched or tried
	clockFailing bool           // last Clock fetch failed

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
		persistEvery: persistEvery, retentionEvery: 24 * time.Hour, now: now, log: logger,
		routes: routeMemory{}, loc: time.Local}
}

// SetRetention sets how often Run checks retention and the hook that deletes
// leftover data outside the state (files older than before) and returns the
// number of files removed. every <= 0 keeps the current interval. Call it
// before Run.
func (c *Collector) SetRetention(every time.Duration, cleanFiles func(before time.Time) (int, error)) {
	if every > 0 {
		c.retentionEvery = every
	}
	c.cleanFiles = cleanFiles
}

// CheckRetention deletes data older than keepDays against now, independent of
// polling, then leftover files via the cleanFiles hook. The state is saved
// only when something was removed from it. While the router clock is not set
// it does nothing: neither the state nor file times can be judged against it.
func (c *Collector) CheckRetention() error {
	now := c.now()
	if !clockPlausible(now) {
		c.log.Warn("retention check skipped: clock not set", "now", now)
		return nil
	}
	n := c.st.EnforceRetention(now)
	var files int
	var ferr error
	if c.cleanFiles != nil {
		files, ferr = c.cleanFiles(now.Add(-keepDays * 24 * time.Hour))
	}
	c.log.Info("retention check", "removed", n, "files", files)
	if n > 0 {
		return errors.Join(ferr, c.PersistNow())
	}
	return ferr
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
			// Rules are read on the first tick, then every identityEvery
			// ticks, also after a failure (backoff); a failure streak logs once.
			c.rulesAge++
			if c.prevTick.IsZero() || c.rulesAge >= identityEvery {
				c.rulesAge = 0
				if rules, gErr := c.client.GraphingInterfaces(ctx); gErr != nil {
					if !c.rulesFailing {
						c.log.Warn("graphing rules fetch failed", "err", gErr)
					}
					c.rulesFailing = true
				} else {
					if c.rulesFailing {
						c.log.Info("graphing rules readable again")
					}
					c.rules, c.rulesKnown, c.rulesFailing = rules, true, false
				}
			}
			wd, wanOK := c.fetchWAN(ctx)
			c.apply(res, h, ifaces, identity, haveIdentity, cd, cErr, wd, wanOK)
			return nil
		}
	}
	c.st.mu.Lock()
	c.st.snap.Stale = true
	c.st.snap.LastError = err.Error()
	c.st.mu.Unlock()
	return err
}

// fetchWAN reads routes/DHCP clients and, on the identity cadence, the
// router clock. Nothing is fetched while the WAN list is empty. ok is false
// when the WAN data is unavailable; a failure streak logs once.
func (c *Collector) fetchWAN(ctx context.Context) (wd routeros.WANData, ok bool) {
	// Settings are read again (locked) in apply; a name added in between
	// is evaluated link-only for that one tick.
	if len(c.st.Settings().WANInterfaces) == 0 {
		return wd, false
	}
	c.clockAge++
	if !c.clockTried || c.clockAge >= identityEvery {
		c.clockTried, c.clockAge = true, 0
		if loc, err := c.client.Clock(ctx); err != nil {
			if !c.clockFailing {
				c.log.Warn("router clock fetch failed", "err", err)
			}
			c.clockFailing = true
		} else {
			if c.clockFailing {
				c.log.Info("router clock readable again")
			}
			c.clockFailing = false
			if loc != nil {
				c.loc = loc
			}
		}
	}
	wd, err := c.client.WAN(ctx)
	if err != nil {
		if !c.wanFailing {
			c.log.Warn("WAN fetch failed", "err", err)
		}
		c.wanFailing = true
		return routeros.WANData{}, false
	}
	if c.wanFailing {
		c.log.Info("WAN data readable again")
	}
	c.wanFailing = false
	return wd, true
}

func (c *Collector) apply(res routeros.Resource, h routeros.Health, ifaces []routeros.Interface,
	identity string, haveIdentity bool, cd routeros.ClientData, cErr error,
	wd routeros.WANData, wanOK bool) {
	now := c.now().Local()
	today := now.Format(dayFormat)
	cutoff := now.AddDate(0, 0, -(keepDays - 1)).Format(dayFormat)
	latest := now.AddDate(0, 0, 1).Format(dayFormat) // allows a TZ or day-boundary skew
	// While the router clock is not set (1970 until NTP syncs) live values
	// are shown, but nothing is recorded at that time: no history buckets
	// (a 1970 sample would drop every later bucket as "future"), no day
	// bytes, ports or WAN times, and CountersAt keeps the last set time.
	// LastCounters still advance, so those bytes are not counted later.
	record := clockPlausible(now)
	if !record {
		latest = "9999-12-31" // clock not set yet: real days are not future-dated
	}

	var elapsed float64
	if !c.prevTick.IsZero() {
		elapsed = now.Sub(c.prevTick).Seconds()
	}

	st := c.st
	st.mu.Lock()
	defer st.mu.Unlock()

	if record {
		st.p.ResourceHistory.Add(now, res)
	}

	// Network graphs follow RouterOS Graphing rules. A selection loaded from
	// disk is kept until the rules were read once, so a startup API error does
	// not wipe it; in fallback mode stored names stay until they expire, but
	// polled interfaces win the trafficMaxIfaces cap.
	th := st.p.TrafficHistory
	if !c.selInit {
		c.selInit, c.keepLoaded = true, len(th.Graphed) > 0
	}
	if record {
		th.expire(now)
	}
	if c.rulesKnown || !c.keepLoaded {
		names, fallback := graphedNames(c.rules, ifaces)
		if fallback {
			names = slices.Compact(slices.Sorted(slices.Values(names)))
			for _, n := range slices.Sorted(maps.Keys(th.Ifaces)) {
				if len(names) >= trafficMaxIfaces {
					break
				}
				if !slices.Contains(names, n) {
					names = append(names, n)
				}
			}
		}
		th.SetGraphed(names)
	}
	graphed := make(map[string]bool, len(th.Graphed))
	for _, n := range th.Graphed {
		graphed[n] = true
	}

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
			if record && graphed[in.Name] {
				th.Add(now, in.Name, drx, dtx, elapsed) // skips elapsed 0 (first tick) and long gaps
			}
			if elapsed > 0 {
				v.RxBps = float64(drx) * bitsPerB / elapsed
				v.TxBps = float64(dtx) * bitsPerB / elapsed
			}
			if record && (drx > 0 || dtx > 0) {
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
	prevPoll := st.p.CountersAt // previous successful poll, survives restarts
	var rebootAt time.Time
	if rebooted {
		rebootAt = now.Add(-res.Uptime)
	}
	status := c.wanStatus(now, prevPoll, rebootAt, ifaces, wd, wanOK, record)
	st.p.LastUptimeSeconds = int64(res.Uptime / time.Second)
	if record {
		st.p.CountersAt = now
	}

	// prune old buckets (history of vanished interfaces is kept until it ages out)
	pruneDaily(st.p.Daily, cutoff, latest)
	capDaily(st.p.Daily, maxDailyIfaces, func(name string) bool { return inPoll[name] })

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
		wan = &WANView{Status: status}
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
		c.applyClients(now, cutoff, latest, cd, bridges, record)
	}
	c.prevTick = now
	c.prevUptime = res.Uptime
}

// wanStatus advances the persisted WAN tracks of the configured names and
// returns their views in setting order. Tracks of names no longer configured
// are dropped. With record false (router clock not set) the tracks are not
// advanced; the views still show the current state. Must be called with
// st.mu held.
func (c *Collector) wanStatus(now, prevPoll, rebootAt time.Time, ifaces []routeros.Interface,
	wd routeros.WANData, wanOK, record bool) []WANStatusView {
	p := &c.st.p
	names := p.Settings.WANInterfaces
	configured := make(map[string]bool, len(names))
	for _, n := range names {
		configured[n] = true
	}
	for n := range p.WANStatus {
		if !configured[n] {
			delete(p.WANStatus, n)
		}
	}
	if len(names) == 0 {
		return nil
	}
	byName := make(map[string]routeros.Interface, len(ifaces))
	all := make(map[string]bool, len(ifaces))
	for _, in := range ifaces {
		byName[in.Name], all[in.Name] = in, true
	}
	var routes map[string][]routeros.Route
	if wanOK {
		routes = c.routes.resolve(wd.Routes, all)
	}
	parse := func(s string) time.Time {
		t, _ := routeros.ParseTime(s, c.loc)
		return t
	}
	out := make([]WANStatusView, 0, len(names))
	for _, n := range names {
		in, ok := byName[n]
		if !ok {
			out = append(out, WANStatusView{Name: n, State: WANUnknown, Reason: ReasonNotFound})
			continue
		}
		online, reason := evalWAN(in, wd.DHCPClients, routes[n], wanOK)
		obs := wanObs{Online: online, Reason: reason, LinkDowns: in.LinkDowns,
			LinkUp: parse(in.LastLinkUp), LinkDown: parse(in.LastLinkDown)}
		var prev *WANTrack
		if t, ok := p.WANStatus[n]; ok {
			prev = &t
		}
		var t WANTrack
		if !wanOK && online && prev != nil && !prev.Online &&
			(prev.Reason == ReasonGateway || prev.Reason == ReasonNoLease) {
			// Route/DHCP data unavailable: a link-only "online" cannot
			// clear a route/DHCP outage, so keep the previous track.
			t = *prev
		} else {
			t = trackWAN(prev, obs, now, prevPoll, rebootAt)
		}
		if record {
			p.WANStatus[n] = t
		}
		state := WANOffline
		if t.Online {
			state = WANOnline
		}
		out = append(out, WANStatusView{Name: n, State: state, Reason: t.Reason,
			Since: t.Since, LastDown: t.LastDown, LastUp: t.LastUp, Outages: t.Outages})
	}
	return out
}

// pruneDaily deletes days before cutoff or after latest (future-dated after a
// clock jump) and keys left without days. It returns the number of days
// deleted.
func pruneDaily(m map[string]map[string]Bytes, cutoff, latest string) int {
	n := 0
	for k, days := range m {
		for d := range days {
			if d < cutoff || d > latest {
				delete(days, d)
				n++
			}
		}
		if len(days) == 0 {
			delete(m, k)
		}
	}
	return n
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
	retT := time.NewTicker(c.retentionEvery)
	defer pollT.Stop()
	defer persistT.Stop()
	defer retT.Stop()

	tick := func() {
		if err := c.Tick(ctx); err != nil && ctx.Err() == nil {
			c.log.Error("poll failed", "err", err)
		}
	}
	checkRetention := func() {
		if err := c.CheckRetention(); err != nil {
			c.log.Error("retention check failed", "err", err)
		}
	}
	checkRetention()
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
		case <-retT.C:
			checkRetention()
		}
	}
}
