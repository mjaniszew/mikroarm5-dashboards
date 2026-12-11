package stats

import (
	"reflect"
	"testing"

	"github.com/mjaniszew/mikroarm5-dashboards/internal/storage"
)

func TestSetSettingsNormalises(t *testing.T) {
	st := NewState()
	got, _ := st.SetSettings(" ether1, ,ether1,sfp1 ")
	want := []string{"ether1", "sfp1"}
	if !reflect.DeepEqual(got.WANInterfaces, want) {
		t.Fatalf("got %v want %v", got.WANInterfaces, want)
	}
	if !reflect.DeepEqual(st.Settings().WANInterfaces, want) {
		t.Fatalf("settings not stored: %v", st.Settings())
	}
	got, _ = st.SetSettings("  , ")
	if len(got.WANInterfaces) != 0 {
		t.Fatalf("expected empty, got %v", got.WANInterfaces)
	}
}

func TestSetSettingsUnknown(t *testing.T) {
	st := NewState()
	st.mu.Lock()
	st.seen = []string{"ether1", "lte1"}
	st.mu.Unlock()
	_, unknown := st.SetSettings("ether1,bogus")
	if !reflect.DeepEqual(unknown, []string{"bogus"}) {
		t.Fatalf("unknown = %v", unknown)
	}
}

func TestSettingsReturnsCopy(t *testing.T) {
	st := NewState()
	st.SetSettings("a,b")
	s := st.Settings()
	s.WANInterfaces[0] = "zzz"
	if st.Settings().WANInterfaces[0] != "a" {
		t.Fatal("settings aliased")
	}
}

func TestExportImportRoundTrip(t *testing.T) {
	st := NewState()
	st.SetSettings("ether1")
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
