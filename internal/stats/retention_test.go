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
	th.Ifaces["a"], th.Ifaces["b"] = a, b

	// Set the state directly: data piled up in memory (router unreachable)
	// is not sanitized, so every stale point is present.
	st := NewState()
	st.p.ResourceHistory, st.p.TrafficHistory = h, th
	n := st.EnforceRetention(retentionNow)

	// Resource: daily 2, weekly 2, monthly 1. Traffic a: daily 2, monthly 1;
	// b: daily 1, monthly 1, plus the iface itself.
	if n != 11 {
		t.Errorf("removed = %d, want 11", n)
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
