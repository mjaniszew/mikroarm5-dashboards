package storage

import (
	"errors"
	"os"
	"path/filepath"
	"testing"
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
