package stats

import (
	"reflect"
	"testing"
	"time"
)

var retentionNow = time.Date(2026, 12, 17, 12, 0, 0, 0, time.Local)

func dayAt(offset int) string { return retentionNow.AddDate(0, 0, offset).Format(dayFormat) }

func TestRetentionDayBuckets(t *testing.T) {
	days := func(offsets ...int) map[string]Bytes {
		m := map[string]Bytes{}
		for _, o := range offsets {
			m[dayAt(o)] = Bytes{Rx: 1, Tx: 1}
		}
		return m
	}
	imp := emptyPersisted()
	imp.Daily["ether1"] = days(0, -29, -30, -45)
	imp.Daily["gone"] = days(-40)
	imp.ClientDaily["aa:aa"] = days(0, -29, -30, -45)
	imp.ClientDaily["bb:bb"] = days(-40)
	imp.ClientPorts["aa:aa"] = PortSeen{Port: "ether2", Day: dayAt(-29)}
	imp.ClientPorts["bb:bb"] = PortSeen{Port: "ether3", Day: dayAt(-31)}

	st := NewState()
	st.Import(imp)
	n := st.EnforceRetention(retentionNow)

	// 2+1 days in Daily, 2+1 in ClientDaily, 1 port.
	if n != 7 {
		t.Errorf("removed = %d, want 7", n)
	}
	p := st.Export()
	want := map[string]map[string]Bytes{"ether1": days(0, -29)}
	if !reflect.DeepEqual(p.Daily, want) {
		t.Errorf("Daily = %v, want %v", p.Daily, want)
	}
	if !reflect.DeepEqual(p.ClientDaily, map[string]map[string]Bytes{"aa:aa": days(0, -29)}) {
		t.Errorf("ClientDaily = %v", p.ClientDaily)
	}
	if _, ok := p.ClientPorts["bb:bb"]; ok || len(p.ClientPorts) != 1 {
		t.Errorf("ClientPorts = %v", p.ClientPorts)
	}
}

// aligned returns the bucket start of now+d for step.
func aligned(d time.Duration, step int64) int64 {
	u := retentionNow.Add(d).Unix()
	return u - u%step
}

const oneDay = 24 * time.Hour

var graphOffsets = []time.Duration{-40 * oneDay, -29 * oneDay, -time.Hour}

func resPoints(step int64) []Point {
	var out []Point
	for _, d := range graphOffsets {
		out = append(out, Point{T: aligned(d, step), N: 1, CPU: 1})
	}
	return out
}

func trafficPoints(step int64, offsets ...time.Duration) []TrafficPoint {
	var out []TrafficPoint
	for _, d := range offsets {
		out = append(out, TrafficPoint{T: aligned(d, step), Ms: 1000, Rx: 1, Tx: 1})
	}
	return out
}

func peakPoints(step int64, offsets ...time.Duration) []PeakPoint {
	var out []PeakPoint
	for _, d := range offsets {
		out = append(out, PeakPoint{T: aligned(d, step), In: 1, Out: 1})
	}
	return out
}

func pointTimes[P bucketed](pts []P) []int64 {
	out := []int64{}
	for _, p := range pts {
		out = append(out, p.start())
	}
	return out
}

func TestRetentionGraphSeries(t *testing.T) {
	h := NewHistory()
	h.Daily.Points = resPoints(dailyStep)
	h.Weekly.Points = resPoints(weeklyStep)
	h.Monthly.Points = resPoints(monthlyStep)
	th := NewTrafficHistory()
	th.Graphed = []string{"a", "b"}
	a, b := newIfaceTraffic(), newIfaceTraffic()
	a.Daily.Points = trafficPoints(dailyStep, graphOffsets...)
	a.Monthly.Points = trafficPoints(monthlyStep, graphOffsets...)
	b.Daily.Points = trafficPoints(dailyStep, -40*oneDay)
	b.Monthly.Points = trafficPoints(monthlyStep, -40*oneDay)
	a.DailyPeak.Points = peakPoints(dailyStep, graphOffsets...)
	a.MonthlyPeak.Points = peakPoints(monthlyStep, graphOffsets...)
	b.DailyPeak.Points = peakPoints(dailyStep, -40*oneDay)
	b.MonthlyPeak.Points = peakPoints(monthlyStep, -40*oneDay)
	th.Ifaces["a"], th.Ifaces["b"] = a, b

	// Set the state directly: data piled up in memory (router unreachable)
	// is not sanitized, so every stale point is present.
	st := NewState()
	st.p.ResourceHistory, st.p.TrafficHistory = h, th
	n := st.EnforceRetention(retentionNow)

	// Resource: daily 2, weekly 2, monthly 1. Traffic a: daily 2, monthly 1,
	// daily peak 2, monthly peak 1; b: one point in each of its 4 series,
	// plus the iface itself.
	if n != 16 {
		t.Errorf("removed = %d, want 16", n)
	}
	p := st.Export()
	rh := p.ResourceHistory
	if got, want := pointTimes(rh.Daily.Points), []int64{aligned(-time.Hour, dailyStep)}; !reflect.DeepEqual(got, want) {
		t.Errorf("daily = %v, want %v", got, want)
	}
	if got, want := pointTimes(rh.Weekly.Points), []int64{aligned(-time.Hour, weeklyStep)}; !reflect.DeepEqual(got, want) {
		t.Errorf("weekly = %v, want %v", got, want)
	}
	wantMonthly := []int64{aligned(-29*oneDay, monthlyStep), aligned(-time.Hour, monthlyStep)}
	if got := pointTimes(rh.Monthly.Points); !reflect.DeepEqual(got, wantMonthly) {
		t.Errorf("monthly = %v, want %v", got, wantMonthly)
	}
	tr := p.TrafficHistory
	if _, ok := tr.Ifaces["b"]; ok || len(tr.Ifaces) != 1 {
		t.Fatalf("ifaces = %v, want only a", tr.Ifaces)
	}
	if !reflect.DeepEqual(tr.Graphed, []string{"a", "b"}) {
		t.Errorf("graphed = %v", tr.Graphed)
	}
	if got, want := pointTimes(tr.Ifaces["a"].Daily.Points), []int64{aligned(-time.Hour, dailyStep)}; !reflect.DeepEqual(got, want) {
		t.Errorf("a daily = %v, want %v", got, want)
	}
	if got := pointTimes(tr.Ifaces["a"].Monthly.Points); !reflect.DeepEqual(got, wantMonthly) {
		t.Errorf("a monthly = %v, want %v", got, wantMonthly)
	}
	if got, want := pointTimes(tr.Ifaces["a"].DailyPeak.Points), []int64{aligned(-time.Hour, dailyStep)}; !reflect.DeepEqual(got, want) {
		t.Errorf("a daily peak = %v, want %v", got, want)
	}
	if got := pointTimes(tr.Ifaces["a"].MonthlyPeak.Points); !reflect.DeepEqual(got, wantMonthly) {
		t.Errorf("a monthly peak = %v, want %v", got, wantMonthly)
	}

	// Boundary: a bucket starting exactly at now-Window is dropped, the next
	// one (now-Window+Step) is kept. now is aligned to every step.
	now := time.Unix(aligned(0, monthlyStep), 0)
	u := now.Unix()
	edge := func(sr Series) []int64 { return []int64{u - sr.Window, u - sr.Window + sr.Step} }
	h = NewHistory()
	for _, sr := range []*Series{&h.Daily, &h.Weekly, &h.Monthly} {
		for _, ts := range edge(*sr) {
			sr.Points = append(sr.Points, Point{T: ts, N: 1, CPU: 1})
		}
	}
	it := newIfaceTraffic()
	for _, sr := range []*TrafficSeries{&it.Daily, &it.Monthly} {
		for _, ts := range []int64{u - sr.Window, u - sr.Window + sr.Step} {
			sr.Points = append(sr.Points, TrafficPoint{T: ts, Ms: 1000, Rx: 1})
		}
	}
	th = NewTrafficHistory()
	th.Ifaces["a"] = it
	st = NewState()
	st.p.ResourceHistory, st.p.TrafficHistory = h, th
	if n := st.EnforceRetention(now); n != 5 {
		t.Errorf("boundary: removed = %d, want 5", n)
	}
	for name, sr := range map[string]Series{"daily": h.Daily, "weekly": h.Weekly, "monthly": h.Monthly} {
		if got, want := pointTimes(sr.Points), edge(sr)[1:]; !reflect.DeepEqual(got, want) {
			t.Errorf("boundary %s = %v, want %v", name, got, want)
		}
	}
	for name, sr := range map[string]TrafficSeries{"daily": it.Daily, "monthly": it.Monthly} {
		if got, want := pointTimes(sr.Points), []int64{u - sr.Window + sr.Step}; !reflect.DeepEqual(got, want) {
			t.Errorf("boundary traffic %s = %v, want %v", name, got, want)
		}
	}
}

// Import sanitizes relative to the newest point, so a file holding only old
// data survives loading; EnforceRetention removes it relative to now.
func TestRetentionAfterImportOfOldFile(t *testing.T) {
	h := NewHistory()
	h.Monthly.Points = []Point{{T: aligned(-40*oneDay, monthlyStep), N: 1}}
	th := NewTrafficHistory()
	b := newIfaceTraffic()
	b.Monthly.Points = trafficPoints(monthlyStep, -40*oneDay)
	th.Graphed = []string{"b"}
	th.Ifaces["b"] = b
	imp := emptyPersisted()
	imp.ResourceHistory, imp.TrafficHistory = h, th

	st := NewState()
	st.Import(imp)
	if p := st.Export(); len(p.ResourceHistory.Monthly.Points) != 1 || len(p.TrafficHistory.Ifaces) != 1 {
		t.Fatalf("Import dropped old data already: %+v", p)
	}
	if n := st.EnforceRetention(retentionNow); n != 3 {
		t.Errorf("removed = %d, want 3", n)
	}
	p := st.Export()
	if len(p.ResourceHistory.Monthly.Points) != 0 || len(p.TrafficHistory.Ifaces) != 0 {
		t.Errorf("old data kept: monthly=%v ifaces=%v", p.ResourceHistory.Monthly.Points, p.TrafficHistory.Ifaces)
	}
}

func TestRetentionNoopReturnsZero(t *testing.T) {
	imp := emptyPersisted()
	imp.Daily["ether1"] = map[string]Bytes{dayAt(0): {Rx: 1}, dayAt(-29): {Tx: 1}}
	imp.ClientDaily["aa:aa"] = map[string]Bytes{dayAt(-1): {Rx: 1}}
	imp.ClientPorts["aa:aa"] = PortSeen{Port: "ether2", Day: dayAt(-29)}
	imp.ResourceHistory.Daily.Points = []Point{{T: aligned(-time.Hour, dailyStep), N: 1}}
	imp.ResourceHistory.Monthly.Points = []Point{{T: aligned(-29*oneDay, monthlyStep), N: 1}}
	a := newIfaceTraffic()
	a.Monthly.Points = trafficPoints(monthlyStep, -29*oneDay)
	imp.TrafficHistory.Graphed = []string{"a"}
	imp.TrafficHistory.Ifaces["a"] = a
	imp.WANStatus["ether1"] = WANTrack{Online: true, Since: retentionNow.Add(-time.Hour),
		LastDown: retentionNow.Add(-2 * oneDay), LastUp: retentionNow.Add(-time.Minute), Outages: 2}

	st := NewState()
	st.Import(imp)
	before := st.Export()
	if n := st.EnforceRetention(retentionNow); n != 0 {
		t.Errorf("removed = %d, want 0", n)
	}
	if after := st.Export(); !reflect.DeepEqual(before, after) {
		t.Errorf("state changed:\nbefore %+v\nafter  %+v", before, after)
	}
}

func TestRetentionWAN(t *testing.T) {
	ago := func(d time.Duration) time.Time { return retentionNow.Add(-d) }
	cases := []struct {
		name    string
		in      WANTrack
		want    WANTrack
		changed bool
	}{
		{"online, old outage",
			WANTrack{Online: true, Since: ago(oneDay), LastDown: ago(40 * oneDay), LastUp: ago(time.Minute), Outages: 5, LinkDowns: 7},
			WANTrack{Online: true, Since: ago(oneDay), LastUp: ago(time.Minute), Outages: 0, LinkDowns: 7},
			true},
		{"online, recent outage",
			WANTrack{Online: true, Since: ago(oneDay), LastDown: ago(10 * oneDay), LastUp: ago(time.Minute), Outages: 5},
			WANTrack{Online: true, Since: ago(oneDay), LastDown: ago(10 * oneDay), LastUp: ago(time.Minute), Outages: 5},
			false},
		{"offline for 40 days",
			WANTrack{Reason: ReasonLinkDown, Since: ago(40 * oneDay), LastDown: ago(40 * oneDay), LastUp: ago(40 * oneDay), Outages: 3, LinkDowns: 2},
			WANTrack{Reason: ReasonLinkDown, Since: ago(40 * oneDay), LastDown: ago(40 * oneDay), Outages: 1, LinkDowns: 2},
			true},
		{"offline for 2 days",
			WANTrack{Reason: ReasonGateway, Since: ago(2 * oneDay), LastDown: ago(2 * oneDay), LastUp: ago(2 * oneDay), Outages: 3},
			WANTrack{Reason: ReasonGateway, Since: ago(2 * oneDay), LastDown: ago(2 * oneDay), LastUp: ago(2 * oneDay), Outages: 3},
			false},
		{"online, never down",
			WANTrack{Online: true, Since: ago(50 * oneDay), LastUp: ago(time.Minute)},
			WANTrack{Online: true, Since: ago(50 * oneDay), LastUp: ago(time.Minute)},
			false},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			imp := emptyPersisted()
			imp.WANStatus["wan"] = c.in
			st := NewState()
			st.Import(imp)
			want := 0
			if c.changed {
				want = 1
			}
			if n := st.EnforceRetention(retentionNow); n != want {
				t.Errorf("removed = %d, want %d", n, want)
			}
			if got := st.Export().WANStatus["wan"]; got != c.want {
				t.Errorf("got  %+v\nwant %+v", got, c.want)
			}
		})
	}
}

// futurePersisted has day keys at today, +1 (kept: TZ or day-boundary
// slack), +2 and +40 (a clock jump) in all three day-keyed maps, relative to
// d(0).
func futurePersisted(d func(int) string) Persisted {
	p := emptyPersisted()
	p.Daily["ether1"] = map[string]Bytes{d(0): {Rx: 1}, d(1): {Rx: 1}, d(2): {Rx: 1}, d(40): {Rx: 1}}
	p.Daily["jump"] = map[string]Bytes{d(40): {Rx: 1}}
	p.ClientDaily["AA:01"] = map[string]Bytes{d(0): {Rx: 1}, d(1): {Rx: 1}, d(2): {Rx: 1}, d(40): {Rx: 1}}
	p.ClientDaily["JJ:01"] = map[string]Bytes{d(40): {Rx: 1}}
	p.ClientPorts["BB:01"] = PortSeen{Port: "ether2", Day: d(1)}
	p.ClientPorts["CC:01"] = PortSeen{Port: "ether2", Day: d(2)}
	p.ClientPorts["DD:01"] = PortSeen{Port: "ether2", Day: d(40)}
	return p
}

// checkNoFutureDays asserts what futurePersisted leaves after pruning.
func checkNoFutureDays(t *testing.T, p Persisted, d func(int) string) {
	t.Helper()
	want := map[string]Bytes{d(0): {Rx: 1}, d(1): {Rx: 1}}
	if got := p.Daily["ether1"]; !reflect.DeepEqual(got, want) {
		t.Errorf("Daily[ether1] = %v, want %v", got, want)
	}
	if _, ok := p.Daily["jump"]; ok {
		t.Error("Daily kept an interface with only future days")
	}
	if got := p.ClientDaily["AA:01"]; !reflect.DeepEqual(got, want) {
		t.Errorf("ClientDaily[AA:01] = %v, want %v", got, want)
	}
	if _, ok := p.ClientDaily["JJ:01"]; ok {
		t.Error("ClientDaily kept a MAC with only future days")
	}
	if _, ok := p.ClientPorts["BB:01"]; !ok {
		t.Error("ClientPorts dropped a port seen tomorrow")
	}
	for _, mac := range []string{"CC:01", "DD:01"} {
		if _, ok := p.ClientPorts[mac]; ok {
			t.Errorf("ClientPorts kept future-dated %s", mac)
		}
	}
}

func TestRetentionDropsFutureDays(t *testing.T) {
	st := NewState()
	st.Import(futurePersisted(dayAt))
	// 2+1 days in Daily, 2+1 in ClientDaily, 2 ports.
	if n := st.EnforceRetention(retentionNow); n != 8 {
		t.Errorf("removed = %d, want 8", n)
	}
	checkNoFutureDays(t, st.Export(), dayAt)
}

// A loaded oversized file is trimmed to the caps at start, oldest last-seen
// first.
func TestRetentionCapsOversizedMaps(t *testing.T) {
	lowerCap(t, &maxClientMACs, 3)
	lowerCap(t, &maxClientPorts, 2)
	lowerCap(t, &maxDailyIfaces, 1)
	imp := emptyPersisted()
	for i, k := range []string{"m1", "m2", "m3", "m4", "m5"} {
		imp.ClientDaily[k] = map[string]Bytes{dayAt(-i): {Rx: 1}}
		imp.ClientPorts[k] = PortSeen{Port: "ether2", Day: dayAt(-i)}
	}
	imp.Daily["ether1"] = map[string]Bytes{dayAt(0): {Rx: 1}}
	imp.Daily["ppp1"] = map[string]Bytes{dayAt(-3): {Rx: 1}}
	st := NewState()
	st.Import(imp)
	// 2 MACs, 3 ports, 1 interface
	if n := st.EnforceRetention(retentionNow); n != 6 {
		t.Errorf("removed = %d, want 6", n)
	}
	p := st.Export()
	if got := keysOf(p.ClientDaily); !reflect.DeepEqual(got, []string{"m1", "m2", "m3"}) {
		t.Errorf("ClientDaily keys = %v", got)
	}
	if got := keysOf(p.ClientPorts); !reflect.DeepEqual(got, []string{"m1", "m2"}) {
		t.Errorf("ClientPorts keys = %v", got)
	}
	if got := keysOf(p.Daily); !reflect.DeepEqual(got, []string{"ether1"}) {
		t.Errorf("Daily keys = %v", got)
	}
}

// unsetClock is a router clock before NTP sync: the board booted at 1970.
var unsetClock = time.Unix(86400, 0)

// While the router clock is not set every stored day would look future-dated
// and every point old-or-new at random; EnforceRetention must not touch
// anything.
func TestRetentionSkippedWhileClockUnset(t *testing.T) {
	imp := futurePersisted(dayAt)
	imp.Daily["old"] = map[string]Bytes{dayAt(-45): {Rx: 1}}
	imp.ResourceHistory.Daily.Points = []Point{{T: aligned(-time.Hour, dailyStep), N: 1}}
	imp.ResourceHistory.Monthly.Points = []Point{{T: aligned(-29*oneDay, monthlyStep), N: 1}}
	a := newIfaceTraffic()
	a.Daily.Points = trafficPoints(dailyStep, -time.Hour)
	a.Monthly.Points = trafficPoints(monthlyStep, -29*oneDay)
	imp.TrafficHistory.Graphed = []string{"a"}
	imp.TrafficHistory.Ifaces["a"] = a
	imp.WANStatus["ether1"] = WANTrack{Online: true, Since: retentionNow.Add(-time.Hour),
		LastDown: retentionNow.Add(-40 * oneDay), LastUp: retentionNow.Add(-time.Minute), Outages: 2}
	lowerCap(t, &maxClientMACs, 1)
	lowerCap(t, &maxDailyIfaces, 1)

	st := NewState()
	st.Import(imp)
	before := st.Export()
	if n := st.EnforceRetention(unsetClock); n != 0 {
		t.Errorf("removed = %d, want 0", n)
	}
	if after := st.Export(); !reflect.DeepEqual(before, after) {
		t.Errorf("state changed:\nbefore %+v\nafter  %+v", before, after)
	}
}

// The daily check never evicts what the router reports right now: clients
// and interfaces in the current snapshot are kept above the caps.
func TestRetentionCapsKeepCurrentSnapshot(t *testing.T) {
	lowerCap(t, &maxClientMACs, 3)
	lowerCap(t, &maxClientPorts, 2)
	lowerCap(t, &maxDailyIfaces, 1)
	imp := emptyPersisted()
	for i, k := range []string{"m1", "m2", "m3", "m4", "m5"} {
		imp.ClientDaily[k] = map[string]Bytes{dayAt(-i): {Rx: 1}}
		imp.ClientPorts[k] = PortSeen{Port: "ether2", Day: dayAt(-i)}
	}
	imp.Daily["ether1"] = map[string]Bytes{dayAt(0): {Rx: 1}}
	imp.Daily["ppp1"] = map[string]Bytes{dayAt(-3): {Rx: 1}}
	st := NewState()
	st.Import(imp)
	st.snap.Clients = []ClientView{{MAC: "m5"}}
	st.snap.Interfaces = []IfaceView{{Name: "ppp1"}}
	// 2 MACs, 3 ports, 1 interface
	if n := st.EnforceRetention(retentionNow); n != 6 {
		t.Errorf("removed = %d, want 6", n)
	}
	p := st.Export()
	if got := keysOf(p.ClientDaily); !reflect.DeepEqual(got, []string{"m1", "m2", "m5"}) {
		t.Errorf("ClientDaily keys = %v", got)
	}
	if got := keysOf(p.ClientPorts); !reflect.DeepEqual(got, []string{"m1", "m5"}) {
		t.Errorf("ClientPorts keys = %v", got)
	}
	if got := keysOf(p.Daily); !reflect.DeepEqual(got, []string{"ppp1"}) {
		t.Errorf("Daily keys = %v", got)
	}
}

// The old buckets sit at the 30-day boundary (now-30 d, pruned as "at or
// before now-window") so Import's sanitize, which measures the window from
// the newest bucket (now-1 d), keeps them for EnforceRetention to remove.
func TestRetentionClientHistory(t *testing.T) {
	old, recent := aligned(-30*oneDay, monthlyStep), aligned(-oneDay, monthlyStep)
	imp := emptyPersisted()
	imp.ClientHistory = &ClientHistory{
		Polled: []PolledPoint{{T: old, Ms: 5000}, {T: recent, Ms: 5000}},
		MACs: map[string][]ClientPoint{
			"A": {{T: old, Rx: 1}},
			"B": {{T: old, Rx: 1}, {T: recent, Tx: 1}},
		},
	}
	st := NewState()
	st.Import(imp)
	// old polled bucket, B's old bucket, A's old bucket, A deleted
	if n := st.EnforceRetention(retentionNow); n != 4 {
		t.Errorf("removed = %d, want 4", n)
	}
	h := st.Export().ClientHistory
	if _, ok := h.MACs["A"]; ok {
		t.Errorf("A kept: %v", h.MACs)
	}
	if b := h.MACs["B"]; len(b) != 1 || b[0].T != recent {
		t.Errorf("B = %v", b)
	}
	if len(h.Polled) != 1 || h.Polled[0].T != recent {
		t.Errorf("Polled = %v", h.Polled)
	}
}

func TestRetentionClientHistoryCap(t *testing.T) {
	lowerCap(t, &maxClientHistMACs, 2)
	imp := emptyPersisted()
	for i, mac := range []string{"A", "B", "C"} {
		imp.ClientHistory.MACs[mac] = []ClientPoint{{T: aligned(-time.Duration(i+1)*time.Hour*2, monthlyStep), Rx: 1}}
	}
	st := NewState()
	st.Import(imp)
	if n := st.EnforceRetention(retentionNow); n != 1 {
		t.Errorf("removed = %d, want 1", n)
	}
	if h := st.Export().ClientHistory; len(h.MACs) != 2 {
		t.Errorf("MACs = %v", h.MACs)
	}
}

func TestRetentionClientHistoryClockNotSet(t *testing.T) {
	imp := emptyPersisted()
	old := aligned(-30*oneDay, monthlyStep)
	imp.ClientHistory = &ClientHistory{Polled: []PolledPoint{{T: old, Ms: 5000}},
		MACs: map[string][]ClientPoint{"A": {{T: old, Rx: 1}}, "B": {{T: old, Rx: 1}}}}
	lowerCap(t, &maxClientHistMACs, 1)
	st := NewState()
	st.Import(imp)
	before := st.Export()
	if n := st.EnforceRetention(unsetClock); n != 0 {
		t.Errorf("removed = %d, want 0", n)
	}
	if after := st.Export(); !reflect.DeepEqual(before, after) {
		t.Errorf("state changed:\nbefore %+v\nafter  %+v", before, after)
	}
}
