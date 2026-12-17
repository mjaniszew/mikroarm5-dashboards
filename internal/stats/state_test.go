package stats

import (
	"encoding/json"
	"reflect"
	"testing"
	"time"

	"github.com/mjaniszew/mikroarm5-dashboards/internal/routeros"
	"github.com/mjaniszew/mikroarm5-dashboards/internal/storage"
)

func TestSetSettingsNormalises(t *testing.T) {
	st := NewState()
	got, _, _ := st.SetSettings(SettingsInput{WAN: ptr(" ether1, ,ether1,sfp1 ")})
	want := []string{"ether1", "sfp1"}
	if !reflect.DeepEqual(got.WANInterfaces, want) {
		t.Fatalf("got %v want %v", got.WANInterfaces, want)
	}
	if !reflect.DeepEqual(st.Settings().WANInterfaces, want) {
		t.Fatalf("settings not stored: %v", st.Settings())
	}
	got, _, _ = st.SetSettings(SettingsInput{WAN: ptr("  , ")})
	if len(got.WANInterfaces) != 0 {
		t.Fatalf("expected empty, got %v", got.WANInterfaces)
	}
}

func TestSetSettingsUnknown(t *testing.T) {
	st := NewState()
	st.mu.Lock()
	st.seen = []string{"ether1", "lte1"}
	st.mu.Unlock()
	_, unknown, _ := st.SetSettings(SettingsInput{WAN: ptr("ether1,bogus")})
	if !reflect.DeepEqual(unknown, []string{"bogus"}) {
		t.Fatalf("unknown = %v", unknown)
	}
}

func TestSettingsReturnsCopy(t *testing.T) {
	st := NewState()
	st.SetSettings(SettingsInput{WAN: ptr("a,b")})
	s := st.Settings()
	s.WANInterfaces[0] = "zzz"
	if st.Settings().WANInterfaces[0] != "a" {
		t.Fatal("settings aliased")
	}
}

func TestExportImportRoundTrip(t *testing.T) {
	st := NewState()
	st.SetSettings(SettingsInput{WAN: ptr("ether1")})
	st.mu.Lock()
	st.p.Daily["ether1"] = map[string]Bytes{"2026-12-11": {Rx: 5, Tx: 6}}
	st.p.LastCounters["ether1"] = Bytes{Rx: 100, Tx: 200}
	st.mu.Unlock()

	exp := st.Export()
	exp.Daily["ether1"]["x"] = Bytes{} // must not alias
	if _, ok := st.Export().Daily["ether1"]["x"]; ok {
		t.Fatal("export aliases state")
	}

	dir := t.TempDir()
	if err := storage.Save(dir, st.Export()); err != nil {
		t.Fatal(err)
	}
	var loaded Persisted
	if err := storage.Load(dir, &loaded); err != nil {
		t.Fatal(err)
	}
	st2 := NewState()
	st2.Import(loaded)
	if !reflect.DeepEqual(st.Export(), st2.Export()) {
		t.Fatalf("round trip mismatch:\n%+v\n%+v", st.Export(), st2.Export())
	}
}

func TestImportNilMaps(t *testing.T) {
	st := NewState()
	st.Import(Persisted{})
	e := st.Export()
	if e.Daily == nil || e.LastCounters == nil || e.Version != 1 {
		t.Fatalf("bad import: %+v", e)
	}
}

func TestSnapshotIsCopy(t *testing.T) {
	st := NewState()
	temp := 40.0
	st.mu.Lock()
	st.snap = Snapshot{Interfaces: []IfaceView{{Name: "a"}}, TemperatureC: &temp, WAN: &WANView{Interfaces: []string{"a"}}}
	st.mu.Unlock()
	s := st.Snapshot()
	s.Interfaces[0].Name = "x"
	*s.TemperatureC = 1
	s.WAN.Interfaces[0] = "x"
	s2 := st.Snapshot()
	if s2.Interfaces[0].Name != "a" || *s2.TemperatureC != 40 || s2.WAN.Interfaces[0] != "a" {
		t.Fatal("snapshot aliased")
	}
}

func ptr(s string) *string { return &s }

func TestSetSettingsWireless(t *testing.T) {
	st := NewState()
	st.mu.Lock()
	st.seen = []string{"ether1", "ether3_ap"}
	st.mu.Unlock()
	st.SetSettings(SettingsInput{WAN: ptr("ether1")})
	set, unkWAN, unkWifi := st.SetSettings(SettingsInput{Wireless: ptr("ether3_ap, ether3_ap ,wifi1")})
	want := []string{"ether3_ap", "wifi1"}
	if !reflect.DeepEqual(set.WirelessInterfaces, want) || !reflect.DeepEqual(st.Settings().WirelessInterfaces, want) {
		t.Fatalf("wireless %v / %v", set, st.Settings())
	}
	if !reflect.DeepEqual(st.Settings().WANInterfaces, []string{"ether1"}) {
		t.Fatalf("WAN changed: %v", st.Settings())
	}
	if len(unkWAN) != 0 || !reflect.DeepEqual(unkWifi, []string{"wifi1"}) {
		t.Fatalf("unknown %v %v", unkWAN, unkWifi)
	}
	if !reflect.DeepEqual(st.UnknownWireless(), []string{"wifi1"}) {
		t.Fatalf("UnknownWireless %v", st.UnknownWireless())
	}
	// WAN-only update leaves wireless untouched
	st.SetSettings(SettingsInput{WAN: ptr("")})
	if !reflect.DeepEqual(st.Settings().WirelessInterfaces, want) || len(st.Settings().WANInterfaces) != 0 {
		t.Fatalf("%v", st.Settings())
	}
}

func TestSetSettingsEmptyInputNoChange(t *testing.T) {
	st := NewState()
	st.SetSettings(SettingsInput{WAN: ptr("a"), Wireless: ptr("b")})
	set, _, _ := st.SetSettings(SettingsInput{})
	want := Settings{WANInterfaces: []string{"a"}, WirelessInterfaces: []string{"b"}}
	if !reflect.DeepEqual(set, want) || !reflect.DeepEqual(st.Settings(), want) {
		t.Fatalf("%v %v", set, st.Settings())
	}
}

func TestSettingsWirelessReturnsCopy(t *testing.T) {
	st := NewState()
	st.SetSettings(SettingsInput{Wireless: ptr("a")})
	s := st.Settings()
	s.WirelessInterfaces[0] = "zzz"
	e := st.Export()
	e.Settings.WirelessInterfaces[0] = "zzz"
	if st.Settings().WirelessInterfaces[0] != "a" {
		t.Fatal("wireless settings aliased")
	}
}

func TestExportImportClientDaily(t *testing.T) {
	st := NewState()
	st.SetSettings(SettingsInput{Wireless: ptr("ether3_ap")})
	st.mu.Lock()
	st.p.ClientDaily["AA:01"] = map[string]Bytes{"2026-12-11": {Rx: 1, Tx: 2}}
	st.mu.Unlock()

	exp := st.Export()
	exp.ClientDaily["AA:01"]["x"] = Bytes{}
	exp.ClientDaily["BB"] = nil
	if p := st.Export(); len(p.ClientDaily) != 1 || len(p.ClientDaily["AA:01"]) != 1 {
		t.Fatalf("export aliases state: %v", p.ClientDaily)
	}

	dir := t.TempDir()
	if err := storage.Save(dir, st.Export()); err != nil {
		t.Fatal(err)
	}
	var loaded Persisted
	if err := storage.Load(dir, &loaded); err != nil {
		t.Fatal(err)
	}
	st2 := NewState()
	st2.Import(loaded)
	if !reflect.DeepEqual(st.Export(), st2.Export()) {
		t.Fatalf("round trip mismatch:\n%+v\n%+v", st.Export(), st2.Export())
	}
}

func TestImportOldJSONWithoutClientFields(t *testing.T) {
	dir := t.TempDir()
	old := map[string]any{
		"version":      1,
		"settings":     map[string]any{"wanInterfaces": []string{"ether1"}},
		"daily":        map[string]any{},
		"lastCounters": map[string]any{},
	}
	if err := storage.Save(dir, old); err != nil {
		t.Fatal(err)
	}
	var loaded Persisted
	if err := storage.Load(dir, &loaded); err != nil {
		t.Fatal(err)
	}
	st := NewState()
	st.Import(loaded)
	e := st.Export()
	if e.ClientDaily == nil || len(e.ClientDaily) != 0 || e.Settings.WirelessInterfaces != nil {
		t.Fatalf("%+v", e)
	}
	if e.ClientPorts == nil || len(e.ClientPorts) != 0 {
		t.Fatalf("client ports %+v", e.ClientPorts)
	}
	st.Import(Persisted{ClientDaily: map[string]map[string]Bytes{"AA": nil}})
	if st.Export().ClientDaily["AA"] == nil {
		t.Fatal("nil day map kept")
	}
}

func TestExportImportClientPorts(t *testing.T) {
	st := NewState()
	st.mu.Lock()
	st.p.ClientPorts["AA:01"] = PortSeen{Port: "ether3_ap", Day: "2026-12-11"}
	st.mu.Unlock()

	exp := st.Export()
	exp.ClientPorts["AA:01"] = PortSeen{Port: "x"}
	exp.ClientPorts["BB"] = PortSeen{}
	if p := st.Export().ClientPorts; len(p) != 1 || p["AA:01"].Port != "ether3_ap" {
		t.Fatalf("export aliases state: %v", p)
	}

	dir := t.TempDir()
	if err := storage.Save(dir, st.Export()); err != nil {
		t.Fatal(err)
	}
	var loaded Persisted
	if err := storage.Load(dir, &loaded); err != nil {
		t.Fatal(err)
	}
	st2 := NewState()
	st2.Import(loaded)
	if !reflect.DeepEqual(st.Export(), st2.Export()) {
		t.Fatalf("round trip mismatch:\n%+v\n%+v", st.Export(), st2.Export())
	}
	loaded.ClientPorts["CC"] = PortSeen{}
	if _, ok := st2.Export().ClientPorts["CC"]; ok {
		t.Fatal("import aliases input")
	}
}

func TestSnapshotClientsIsCopy(t *testing.T) {
	st := NewState()
	st.mu.Lock()
	st.snap = Snapshot{Clients: []ClientView{{MAC: "AA"}}}
	st.mu.Unlock()
	s := st.Snapshot()
	s.Clients[0].MAC = "x"
	if st.Snapshot().Clients[0].MAC != "AA" {
		t.Fatal("clients aliased")
	}
}

func sampleHistory() *History {
	h := NewHistory()
	h.Add(at("2026-12-13T10:00:00Z"), routeros.Resource{CPULoad: 5, FreeMem: 40, TotalMem: 100, FreeHDD: 10, TotalHDD: 50})
	h.Add(at("2026-12-13T10:05:00Z"), routeros.Resource{CPULoad: 7, FreeMem: 30, TotalMem: 100, FreeHDD: 10, TotalHDD: 50})
	return h
}

func TestExportImportResourceHistory(t *testing.T) {
	in := sampleHistory()
	st := NewState()
	st.Import(Persisted{ResourceHistory: in})
	in.Daily.Points[0].CPU = 999 // Import must not alias the caller
	exp := st.Export()
	if !reflect.DeepEqual(exp.ResourceHistory, sampleHistory()) {
		t.Fatalf("got %+v", exp.ResourceHistory)
	}
	exp.ResourceHistory.Daily.Points[0].CPU = 999
	exp.ResourceHistory.Monthly.Points = append(exp.ResourceHistory.Monthly.Points, Point{T: 1, N: 1})
	if !reflect.DeepEqual(st.Export().ResourceHistory, sampleHistory()) {
		t.Fatal("export aliases state")
	}
}

func TestImportOldJSONWithoutResourceHistory(t *testing.T) {
	dir := t.TempDir()
	old := map[string]any{
		"version":      1,
		"settings":     map[string]any{"wanInterfaces": []string{"ether1"}},
		"daily":        map[string]any{},
		"lastCounters": map[string]any{},
	}
	if err := storage.Save(dir, old); err != nil {
		t.Fatal(err)
	}
	var loaded Persisted
	if err := storage.Load(dir, &loaded); err != nil {
		t.Fatal(err)
	}
	st := NewState()
	st.Import(loaded)
	v := st.History(at("2026-12-13T10:00:00Z"))
	for i, s := range []SeriesView{v.Daily, v.Weekly, v.Monthly} {
		want := []int64{300, 1800, 7200}[i]
		if s.Step != want || s.Points == nil || len(s.Points) != 0 {
			t.Fatalf("series %d: %+v", i, s)
		}
	}
	if st.Export().ResourceHistory == nil {
		t.Fatal("nil history after import")
	}
}

func TestImportResetsSeriesWithWrongStep(t *testing.T) {
	h := sampleHistory()
	h.Daily.Step = 60
	h.Weekly.Points = []Point{
		{T: 1800, N: 1, CPU: 1},
		{T: 3600, N: 0},         // empty bucket: dropped
		{T: 3600, N: 1, CPU: 2}, // kept
		{T: 3600, N: 1, CPU: 3}, // duplicate T: dropped
		{T: 1800, N: 1, CPU: 4}, // going back: dropped
		{T: 5400, N: 1, CPU: 5},
	}
	st := NewState()
	st.Import(Persisted{ResourceHistory: h})
	got := st.Export().ResourceHistory
	if got.Daily.Step != 300 || got.Daily.Window != 86400 || len(got.Daily.Points) != 0 {
		t.Fatalf("daily not reset: %+v", got.Daily)
	}
	want := []Point{{T: 1800, N: 1, CPU: 1}, {T: 3600, N: 1, CPU: 2}, {T: 5400, N: 1, CPU: 5}}
	if !reflect.DeepEqual(got.Weekly.Points, want) {
		t.Fatalf("weekly %+v", got.Weekly.Points)
	}
	if !reflect.DeepEqual(got.Monthly, sampleHistory().Monthly) || got.MemTotal != 100 {
		t.Fatalf("monthly %+v", got.Monthly)
	}

	h = sampleHistory()
	h.Monthly.Window = 86400
	st.Import(Persisted{ResourceHistory: h})
	if got := st.Export().ResourceHistory; len(got.Monthly.Points) != 0 || got.Monthly.Window != 30*86400 {
		t.Fatalf("monthly not reset: %+v", got.Monthly)
	}
}

func TestImportDropsMisalignedPoints(t *testing.T) {
	h := NewHistory()
	h.Daily.Points = []Point{
		{T: 300, N: 1, CPU: 1},
		{T: 450, N: 1, CPU: 2}, // not on a 300 s boundary: dropped
		{T: 600, N: 1, CPU: 3},
		{T: 601, N: 1, CPU: 4}, // dropped
	}
	h.Weekly.Points = []Point{{T: 300, N: 1}} // 300 % 1800 != 0: dropped
	st := NewState()
	st.Import(Persisted{ResourceHistory: h})
	got := st.Export().ResourceHistory
	want := []Point{{T: 300, N: 1, CPU: 1}, {T: 600, N: 1, CPU: 3}}
	if !reflect.DeepEqual(got.Daily.Points, want) {
		t.Fatalf("daily %+v", got.Daily.Points)
	}
	if len(got.Weekly.Points) != 0 {
		t.Fatalf("weekly %+v", got.Weekly.Points)
	}
}

func TestStateHistoryView(t *testing.T) {
	st := NewState()
	st.Import(Persisted{ResourceHistory: sampleHistory()})
	v := st.History(at("2026-12-13T10:06:00Z"))
	if v.MemTotal != 100 || v.DiskTotal != 50 {
		t.Fatalf("%+v", v)
	}
	if v.Daily.Step != 300 || v.Daily.Window != 86400 || v.Weekly.Step != 1800 || v.Monthly.Window != 30*86400 {
		t.Fatalf("%+v", v)
	}
	want := []PointView{
		{T: at("2026-12-13T10:00:00Z").Unix(), CPU: 5, Mem: 60, Disk: 40},
		{T: at("2026-12-13T10:05:00Z").Unix(), CPU: 7, Mem: 70, Disk: 40},
	}
	if !reflect.DeepEqual(v.Daily.Points, want) {
		t.Fatalf("daily %+v", v.Daily.Points)
	}
	if len(v.Monthly.Points) != 1 || v.Monthly.Points[0].CPU != 6 || v.Monthly.Points[0].Mem != 65 {
		t.Fatalf("monthly %+v", v.Monthly.Points)
	}
	if v := st.History(at("2026-12-14T10:06:00Z")); len(v.Daily.Points) != 0 || len(v.Weekly.Points) != 1 {
		t.Fatalf("window filter %+v", v)
	}
}

func TestStateHistoryReportsStaleAndUpdatedAt(t *testing.T) {
	st := NewState()
	if v := st.History(at("2026-12-13T10:06:00Z")); v.Stale || !v.UpdatedAt.IsZero() {
		t.Fatalf("empty state: %+v", v)
	}
	up := at("2026-12-13T10:05:00Z")
	st.snap.Stale, st.snap.UpdatedAt = true, up
	v := st.History(at("2026-12-13T10:06:00Z"))
	if !v.Stale || !v.UpdatedAt.Equal(up) {
		t.Fatalf("stale=%v updatedAt=%v", v.Stale, v.UpdatedAt)
	}
}

func TestImportDropsStaleAndCapsOversizedSeries(t *testing.T) {
	h := NewHistory()
	// Daily: an old point far before the newest one's window is dropped.
	h.Daily.Points = []Point{
		{T: 300, N: 1, CPU: 1},       // older than newest - window: dropped
		{T: 86400, N: 1, CPU: 2},     // == newest - window: dropped
		{T: 86700, N: 1, CPU: 3},     // kept
		{T: 2 * 86400, N: 1, CPU: 4}, // newest
	}
	// Weekly: more than Window/Step contiguous points; keep the newest 336.
	for i := int64(1); i <= 400; i++ {
		h.Weekly.Points = append(h.Weekly.Points, Point{T: i * 1800, N: 1})
	}
	st := NewState()
	st.Import(Persisted{ResourceHistory: h})
	got := st.Export().ResourceHistory
	want := []Point{{T: 86700, N: 1, CPU: 3}, {T: 2 * 86400, N: 1, CPU: 4}}
	if !reflect.DeepEqual(got.Daily.Points, want) {
		t.Fatalf("daily %+v", got.Daily.Points)
	}
	limit := int(weeklyWindow / weeklyStep)
	if n := len(got.Weekly.Points); n != limit {
		t.Fatalf("weekly len %d, want %d", n, limit)
	}
	if first, last := got.Weekly.Points[0].T, got.Weekly.Points[limit-1].T; last != 400*1800 || first != (400-int64(limit)+1)*1800 {
		t.Fatalf("weekly kept %d..%d", first, last)
	}
}

func sampleTraffic() *TrafficHistory {
	h := NewTrafficHistory()
	h.SetGraphed([]string{"lan_bridge", "wan_eth1"})
	h.Add(at("2026-12-13T10:00:05Z"), "wan_eth1", 1000, 500, 5)
	h.Add(at("2026-12-13T10:05:05Z"), "wan_eth1", 2000, 700, 5)
	return h
}

func TestExportImportTrafficHistory(t *testing.T) {
	in := sampleTraffic()
	st := NewState()
	st.Import(Persisted{TrafficHistory: in})
	in.Ifaces["wan_eth1"].Daily.Points[0].Rx = 999
	in.Graphed[0] = "x"
	exp := st.Export()
	if !reflect.DeepEqual(exp.TrafficHistory, sampleTraffic()) {
		t.Fatalf("got %+v", exp.TrafficHistory)
	}
	exp.TrafficHistory.Ifaces["wan_eth1"].Monthly.Points[0].Rx = 999
	exp.TrafficHistory.Graphed[0] = "x"
	if !reflect.DeepEqual(st.Export().TrafficHistory, sampleTraffic()) {
		t.Fatal("export aliases state")
	}
}

func TestImportOldJSONWithoutTrafficHistory(t *testing.T) {
	st := NewState()
	st.Import(Persisted{Version: 1})
	if st.Export().TrafficHistory == nil {
		t.Fatal("nil traffic history")
	}
	v := st.Traffic(at("2026-12-13T10:00:00Z"))
	if v.Daily.Series == nil || len(v.Daily.Series) != 0 || v.Monthly.Step != 7200 {
		t.Fatalf("%+v", v)
	}
}

func TestImportSanitizesTraffic(t *testing.T) {
	h := &TrafficHistory{
		Graphed: []string{"b", "a", "a"},
		Ifaces: map[string]*IfaceTraffic{
			"a": {Daily: TrafficSeries{Step: 300, Window: 86400, Points: []TrafficPoint{
				{T: 300, Ms: 0, Rx: 1}, {T: 301, Ms: 1, Rx: 1}, {T: 600, Ms: 5000, Rx: 1}}},
				Monthly: TrafficSeries{Step: 60, Window: 60, Points: []TrafficPoint{{T: 60, Ms: 1}}}},
			"b":     nil,
			"other": newIfaceTraffic(),
		},
	}
	st := NewState()
	st.Import(Persisted{TrafficHistory: h})
	got := st.Export().TrafficHistory
	if !reflect.DeepEqual(got.Graphed, []string{"a", "b"}) {
		t.Fatalf("graphed %v", got.Graphed)
	}
	if len(got.Ifaces) != 1 || got.Ifaces["a"] == nil {
		t.Fatalf("ifaces %v", got.Ifaces)
	}
	a := got.Ifaces["a"]
	if len(a.Daily.Points) != 1 || a.Daily.Points[0].T != 600 {
		t.Fatalf("daily %+v", a.Daily.Points)
	}
	if a.Monthly.Step != 7200 || len(a.Monthly.Points) != 0 {
		t.Fatalf("monthly %+v", a.Monthly)
	}
}

func TestImportDropsTrafficPointsWithTooLongMs(t *testing.T) {
	h := &TrafficHistory{
		Graphed: []string{"a"},
		Ifaces: map[string]*IfaceTraffic{"a": {
			Daily: TrafficSeries{Step: 300, Window: 86400, Points: []TrafficPoint{
				{T: 300, Ms: (300 + 600) * 1000, Rx: 1}, {T: 600, Ms: (300+600)*1000 + 1, Rx: 1}}},
			Monthly: TrafficSeries{Step: 7200, Window: 2592000, Points: []TrafficPoint{
				{T: 7200, Ms: 4294967295, Rx: 1}, {T: 14400, Ms: 5000, Rx: 1}}},
		}},
	}
	st := NewState()
	st.Import(Persisted{TrafficHistory: h})
	a := st.Export().TrafficHistory.Ifaces["a"]
	if len(a.Daily.Points) != 1 || a.Daily.Points[0].T != 300 {
		t.Fatalf("daily %+v", a.Daily.Points)
	}
	if len(a.Monthly.Points) != 1 || a.Monthly.Points[0].T != 14400 {
		t.Fatalf("monthly %+v", a.Monthly.Points)
	}
}

func TestStateTrafficView(t *testing.T) {
	st := NewState()
	st.Import(Persisted{TrafficHistory: sampleTraffic()})
	st.snap.Interfaces = []IfaceView{{Name: "lan_bridge"}}
	st.snap.Stale = true
	v := st.Traffic(at("2026-12-13T10:06:00Z"))
	if len(v.Daily.Series) != 2 || v.Daily.Series[0].Name != "lan_bridge" || len(v.Daily.Series[1].Points) != 2 || !v.Stale {
		t.Fatalf("%+v", v)
	}
	st.snap.Interfaces = nil
	if v := st.Traffic(at("2026-12-13T10:06:00Z")); len(v.Daily.Series) != 1 {
		t.Fatalf("absent iface without data must be hidden: %+v", v.Daily.Series)
	}
}

func TestExportImportWANStatus(t *testing.T) {
	st := NewState()
	at := time.Date(2026, 12, 17, 3, 0, 0, 0, time.UTC)
	st.mu.Lock()
	st.p.WANStatus["wan"] = WANTrack{Online: true, Since: at, LastDown: at.Add(-time.Hour), Outages: 2, LinkDowns: 1}
	st.mu.Unlock()

	exp := st.Export()
	exp.WANStatus["x"] = WANTrack{} // must not alias
	if _, ok := st.Export().WANStatus["x"]; ok {
		t.Fatal("export aliases state")
	}

	dir := t.TempDir()
	if err := storage.Save(dir, st.Export()); err != nil {
		t.Fatal(err)
	}
	var loaded Persisted
	if err := storage.Load(dir, &loaded); err != nil {
		t.Fatal(err)
	}
	st2 := NewState()
	st2.Import(loaded)
	got := st2.Export().WANStatus["wan"]
	want := st.Export().WANStatus["wan"]
	if got.Online != want.Online || !got.Since.Equal(want.Since) || !got.LastDown.Equal(want.LastDown) ||
		got.Outages != 2 || got.LinkDowns != 1 {
		t.Fatalf("round trip: %+v vs %+v", got, want)
	}
	// Import copies the map
	in := emptyPersisted()
	in.WANStatus["a"] = WANTrack{Outages: 1}
	st3 := NewState()
	st3.Import(in)
	in.WANStatus["b"] = WANTrack{}
	if _, ok := st3.Export().WANStatus["b"]; ok {
		t.Fatal("import aliases caller map")
	}
	// nil -> empty map
	st4 := NewState()
	st4.Import(Persisted{})
	if st4.Export().WANStatus == nil {
		t.Fatal("nil WANStatus after import")
	}
}

func TestSnapshotWANStatusIsCopy(t *testing.T) {
	st := NewState()
	st.mu.Lock()
	st.snap = Snapshot{WAN: &WANView{Status: []WANStatusView{{Name: "a"}}}}
	st.mu.Unlock()
	s := st.Snapshot()
	s.WAN.Status[0].Name = "x"
	if st.Snapshot().WAN.Status[0].Name != "a" {
		t.Fatal("WAN status aliased")
	}
}

func TestSaveLoadPeakTraffic(t *testing.T) {
	st := NewState()
	st.Import(Persisted{TrafficHistory: sampleTraffic()})
	dir := t.TempDir()
	if err := storage.Save(dir, st.Export()); err != nil {
		t.Fatal(err)
	}
	var loaded Persisted
	if err := storage.Load(dir, &loaded); err != nil {
		t.Fatal(err)
	}
	st2 := NewState()
	st2.Import(loaded)
	got := st2.Export().TrafficHistory.Ifaces["wan_eth1"]
	want := sampleTraffic().Ifaces["wan_eth1"]
	if !reflect.DeepEqual(got.DailyPeak, want.DailyPeak) || !reflect.DeepEqual(got.MonthlyPeak, want.MonthlyPeak) || !reflect.DeepEqual(got.Open, want.Open) {
		t.Fatalf("got %+v %+v %+v", got.DailyPeak, got.MonthlyPeak, got.Open)
	}
	if got.Open == nil || got.Open.N != 1 {
		t.Fatalf("open %+v", got.Open)
	}
}

func TestImportOldTrafficWithoutPeaks(t *testing.T) {
	old := `{"version":1,"trafficHistory":{"graphed":["eth"],"ifaces":{"eth":{
		"daily":{"step":300,"window":86400,"points":[{"t":1797156000,"ms":5000,"r":1000,"x":500}]},
		"monthly":{"step":7200,"window":2592000,"points":[{"t":1797156000,"ms":5000,"r":1000,"x":500}]}}}}}`
	var p Persisted
	if err := json.Unmarshal([]byte(old), &p); err != nil {
		t.Fatal(err)
	}
	st := NewState()
	st.Import(p)
	it := st.Export().TrafficHistory.Ifaces["eth"]
	if len(it.Daily.Points) != 1 || len(it.Monthly.Points) != 1 {
		t.Fatalf("average data must be kept: %+v", it)
	}
	if it.DailyPeak.Step != 300 || it.DailyPeak.Window != 86400 || len(it.DailyPeak.Points) != 0 ||
		it.MonthlyPeak.Step != 7200 || it.MonthlyPeak.Window != 2592000 || len(it.MonthlyPeak.Points) != 0 || it.Open != nil {
		t.Fatalf("peaks must start empty: %+v %+v %+v", it.DailyPeak, it.MonthlyPeak, it.Open)
	}
	// recording works after the import
	st.mu.Lock()
	st.p.TrafficHistory.Add(time.Unix(1797156005, 0), "eth", 1000, 1000, 5)
	st.mu.Unlock()
	if it := st.Export().TrafficHistory.Ifaces["eth"]; len(it.DailyPeak.Points) != 1 || len(it.MonthlyPeak.Points) != 1 {
		t.Fatalf("%+v", it)
	}
}

func TestImportSanitizesPeaks(t *testing.T) {
	top := func(n int) []uint64 {
		s := make([]uint64, n)
		for i := range s {
			s[i] = uint64(100 - i)
		}
		return s
	}
	mk := func(open *PeakOpen) *IfaceTraffic {
		it := newIfaceTraffic()
		it.Daily.Points = []TrafficPoint{{T: 600, Ms: 5000, Rx: 1}}
		it.DailyPeak.Points = []PeakPoint{{T: 300, In: 1}, {T: 301, In: 1}, {T: 300, In: 2}, {T: 600, In: 3, Out: 4}}
		it.MonthlyPeak.Points = []PeakPoint{{T: 0, In: 3}, {T: 7201, In: 3}}
		it.Open = open
		return it
	}
	cases := map[string]struct {
		open *PeakOpen
		keep bool
	}{
		"ok":          {&PeakOpen{T: 600, N: 20, In: top(16), Out: top(1)}, true},
		"misaligned":  {&PeakOpen{T: 601, N: 1, In: top(1), Out: top(1)}, false},
		"not last":    {&PeakOpen{T: 300, N: 1, In: top(1), Out: top(1)}, false},
		"too many":    {&PeakOpen{T: 600, N: 20, In: top(17), Out: top(1)}, false},
		"unsorted":    {&PeakOpen{T: 600, N: 2, In: []uint64{1, 2}, Out: top(2)}, false},
		"n too small": {&PeakOpen{T: 600, N: 1, In: top(2), Out: top(2)}, false},
		"empty":       {&PeakOpen{T: 600, N: 0}, false},
	}
	for name, c := range cases {
		st := NewState()
		st.Import(Persisted{TrafficHistory: &TrafficHistory{Graphed: []string{"a"}, Ifaces: map[string]*IfaceTraffic{"a": mk(c.open)}}})
		a := st.Export().TrafficHistory.Ifaces["a"]
		if !reflect.DeepEqual(a.DailyPeak.Points, []PeakPoint{{T: 300, In: 1}, {T: 600, In: 3, Out: 4}}) {
			t.Fatalf("%s: daily %+v", name, a.DailyPeak.Points)
		}
		if !reflect.DeepEqual(a.MonthlyPeak.Points, []PeakPoint{{T: 0, In: 3}}) {
			t.Fatalf("%s: monthly %+v", name, a.MonthlyPeak.Points)
		}
		if (a.Open != nil) != c.keep {
			t.Fatalf("%s: open %+v", name, a.Open)
		}
	}
	// wrong step/window resets the peak series only
	it := mk(nil)
	it.DailyPeak.Step, it.MonthlyPeak.Window = 60, 60
	st := NewState()
	st.Import(Persisted{TrafficHistory: &TrafficHistory{Graphed: []string{"a"}, Ifaces: map[string]*IfaceTraffic{"a": it}}})
	a := st.Export().TrafficHistory.Ifaces["a"]
	if a.DailyPeak.Step != 300 || len(a.DailyPeak.Points) != 0 || a.MonthlyPeak.Window != 2592000 || len(a.MonthlyPeak.Points) != 0 || len(a.Daily.Points) != 1 {
		t.Fatalf("%+v", a)
	}
}
