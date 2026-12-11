// Package storage persists application state as JSON on disk.
package storage

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"sync"
	"time"
)

const fileName = "state.json"

// ErrCorrupt is returned by Load when the state file is not valid JSON.
var ErrCorrupt = errors.New("storage: corrupt state file")

// saveMu serialises saves within the process.
var saveMu sync.Mutex

// Save atomically writes v as JSON to dir/state.json.
func Save(dir string, v any) error {
	data, err := json.Marshal(v)
	if err != nil {
		return fmt.Errorf("storage: marshal: %w", err)
	}
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return fmt.Errorf("storage: mkdir: %w", err)
	}
	final := filepath.Join(dir, fileName)
	saveMu.Lock()
	defer saveMu.Unlock()
	f, err := os.CreateTemp(dir, "state-*.tmp")
	if err != nil {
		return fmt.Errorf("storage: create tmp: %w", err)
	}
	tmp := f.Name()
	if _, err := f.Write(data); err != nil {
		f.Close()
		os.Remove(tmp)
		return fmt.Errorf("storage: write: %w", err)
	}
	if err := f.Sync(); err != nil {
		f.Close()
		os.Remove(tmp)
		return fmt.Errorf("storage: sync: %w", err)
	}
	if err := f.Close(); err != nil {
		os.Remove(tmp)
		return fmt.Errorf("storage: close: %w", err)
	}
	if err := os.Chmod(tmp, 0o644); err != nil {
		os.Remove(tmp)
		return fmt.Errorf("storage: chmod: %w", err)
	}
	if err := os.Rename(tmp, final); err != nil {
		os.Remove(tmp)
		return fmt.Errorf("storage: rename: %w", err)
	}
	// Make the rename durable. Failing to open the directory is an error;
	// a failing Sync is ignored (unsupported on some platforms/filesystems).
	d, err := os.Open(dir)
	if err != nil {
		return fmt.Errorf("storage: open dir: %w", err)
	}
	_ = d.Sync()
	d.Close()
	return nil
}

// Load reads dir/state.json into v. A missing file is not an error and leaves
// v untouched. Invalid JSON yields an error wrapping ErrCorrupt.
func Load(dir string, v any) error {
	data, err := os.ReadFile(filepath.Join(dir, fileName))
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	if err != nil {
		return fmt.Errorf("storage: read: %w", err)
	}
	if err := json.Unmarshal(data, v); err != nil {
		return fmt.Errorf("%w: %v", ErrCorrupt, err)
	}
	return nil
}

// Quarantine renames dir/state.json to state.json.corrupt-<unix> so a fresh
// state can be started without destroying the damaged file. It returns the
// new path.
func Quarantine(dir string) (string, error) {
	src := filepath.Join(dir, fileName)
	dst := fmt.Sprintf("%s.corrupt-%d", src, time.Now().Unix())
	if err := os.Rename(src, dst); err != nil {
		return "", fmt.Errorf("storage: quarantine: %w", err)
	}
	return dst, nil
}
