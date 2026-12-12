package stats

import (
	"reflect"
	"testing"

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
