package storage

import (
	"errors"
	"os"
	"path/filepath"
	"reflect"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"
)

type state struct {
	A int               `json:"a"`
	M map[string]uint64 `json:"m"`
}

func TestRoundTrip(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "sub", "data")
	in := state{A: 3, M: map[string]uint64{"x": 1 << 40}}
	if err := Save(dir, in); err != nil {
		t.Fatal(err)
	}
	var out state
	if err := Load(dir, &out); err != nil {
		t.Fatal(err)
	}
	if out.A != 3 || out.M["x"] != 1<<40 {
		t.Errorf("out = %+v", out)
	}
	if _, err := os.Stat(filepath.Join(dir, "state.json.tmp")); !os.IsNotExist(err) {
		t.Error("tmp file left behind")
	}
}

func TestLoadMissing(t *testing.T) {
	v := state{A: 7}
	if err := Load(t.TempDir(), &v); err != nil || v.A != 7 {
		t.Errorf("v=%+v err=%v", v, err)
	}
}

func TestLoadCorrupt(t *testing.T) {
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "state.json"), []byte("{nope"), 0o644); err != nil {
		t.Fatal(err)
	}
	var v state
	if err := Load(dir, &v); !errors.Is(err, ErrCorrupt) {
		t.Errorf("err = %v", err)
	}
}

func TestFailedSaveKeepsOriginal(t *testing.T) {
	if os.Geteuid() == 0 {
		t.Skip("root ignores permissions")
	}
	dir := t.TempDir()
	if err := Save(dir, state{A: 1}); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(dir, 0o555); err != nil {
		t.Fatal(err)
	}
	defer os.Chmod(dir, 0o755)
	if err := Save(dir, state{A: 2}); err == nil {
		t.Fatal("expected error")
	}
	var v state
	if err := Load(dir, &v); err != nil || v.A != 1 {
		t.Errorf("v=%+v err=%v", v, err)
	}
}

func TestConcurrentSave(t *testing.T) {
	dir := t.TempDir()
	var payloads []state
	for i := 0; i < 16; i++ {
		m := map[string]uint64{}
		for j := 0; j < 1+i*200; j++ {
			m["k"+strconv.Itoa(j)] = uint64(j)
		}
		payloads = append(payloads, state{A: i, M: m})
	}
	var wg sync.WaitGroup
	for r := 0; r < 4; r++ {
		for _, p := range payloads {
			wg.Add(1)
			go func(p state) {
				defer wg.Done()
				if err := Save(dir, p); err != nil {
					t.Error(err)
				}
			}(p)
		}
	}
	wg.Wait()
	var out state
	if err := Load(dir, &out); err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(out, payloads[out.A]) {
		t.Fatalf("loaded state matches no payload (A=%d)", out.A)
	}
	ents, _ := os.ReadDir(dir)
	if len(ents) != 1 {
		t.Errorf("leftover files: %v", ents)
	}
}

func TestQuarantine(t *testing.T) {
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "state.json"), []byte("{bad"), 0o644); err != nil {
		t.Fatal(err)
	}
	name, err := Quarantine(dir)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.HasPrefix(filepath.Base(name), "state.json.corrupt-") {
		t.Errorf("name %q", name)
	}
	if b, err := os.ReadFile(name); err != nil || string(b) != "{bad" {
		t.Errorf("quarantined content %q %v", b, err)
	}
	var s state
	if err := Load(dir, &s); err != nil {
		t.Errorf("load after quarantine: %v", err)
	}
}

func TestPruneOld(t *testing.T) {
	dir := t.TempDir()
	old := time.Now().Add(-40 * 24 * time.Hour)
	recent := time.Now().Add(-time.Hour)
	files := map[string]time.Time{
		"state.json":           old,
		"state.json.corrupt-1": old,
		"state.json.corrupt-2": recent,
		"state-abc.tmp":        old,
		"state-def.tmp":        recent,
		"tls/cert.pem":         old,
		"other.txt":            old,
	}
	if err := os.MkdirAll(filepath.Join(dir, "tls"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.Mkdir(filepath.Join(dir, "state-x.tmp"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.Chtimes(filepath.Join(dir, "state-x.tmp"), old, old); err != nil {
		t.Fatal(err)
	}
	for name, mt := range files {
		p := filepath.Join(dir, name)
		if err := os.WriteFile(p, []byte("x"), 0o644); err != nil {
			t.Fatal(err)
		}
		if err := os.Chtimes(p, mt, mt); err != nil {
			t.Fatal(err)
		}
	}
	n, err := PruneOld(dir, time.Now().Add(-30*24*time.Hour))
	if n != 2 || err != nil {
		t.Fatalf("PruneOld = %d, %v; want 2, nil", n, err)
	}
	for _, name := range []string{"state.json", "state.json.corrupt-2", "state-def.tmp", "tls/cert.pem", "other.txt", "state-x.tmp"} {
		if _, err := os.Stat(filepath.Join(dir, name)); err != nil {
			t.Errorf("%s: %v", name, err)
		}
	}
	for _, name := range []string{"state.json.corrupt-1", "state-abc.tmp"} {
		if _, err := os.Stat(filepath.Join(dir, name)); !os.IsNotExist(err) {
			t.Errorf("%s still present (err=%v)", name, err)
		}
	}
}

func TestPruneOldMissingDir(t *testing.T) {
	n, err := PruneOld(filepath.Join(t.TempDir(), "nope"), time.Now())
	if n != 0 || err != nil {
		t.Errorf("PruneOld = %d, %v; want 0, nil", n, err)
	}
}
