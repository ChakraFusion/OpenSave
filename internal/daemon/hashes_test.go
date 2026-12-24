package daemon

import (
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/opensave/opensave/internal/delta"
)

// Only a daemon that ran keeps the hashes: a CLI command opens one without
// starting it, and would replace a full cache with the little it looked at.
func TestHashes_KeptByADaemonThatRan(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("USERPROFILE", home)
	delta.ClearHashCache()
	t.Cleanup(delta.ClearHashCache)
	save := filepath.Join(home, "save")
	if err := os.MkdirAll(save, 0o777); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(save, "a.bin"), []byte("x"), 0o666); err != nil {
		t.Fatal(err)
	}
	old := agedFile(t, filepath.Join(save, "a.bin"))

	run := func(start bool) string {
		t.Helper()
		d, err := New(Options{DisableDiscovery: true})
		if err != nil {
			t.Fatal(err)
		}
		if start {
			if err := d.Start(); err != nil {
				t.Fatal(err)
			}
		}
		if _, err := delta.FileEntryFor(old); err != nil {
			t.Fatal(err)
		}
		d.Stop()
		return d.hashCachePath()
	}
	kept := run(false)
	if _, err := os.Stat(kept); !os.IsNotExist(err) {
		t.Fatalf("a daemon that never started wrote the hashes (%v)", err)
	}
	delta.ClearHashCache()
	run(true)
	if _, err := os.Stat(kept); err != nil {
		t.Fatalf("a daemon that ran kept no hashes: %v", err)
	}
	delta.ClearHashCache()
	if n, err := delta.LoadHashCache(kept); n != 1 || err != nil {
		t.Errorf("the kept file holds %d hashes, %v; want 1", n, err)
	}
}

// agedFile makes path old enough to be cached (delta's hotWindow).
func agedFile(t *testing.T, path string) string {
	t.Helper()
	at := time.Now().Add(-time.Hour)
	if err := os.Chtimes(path, at, at); err != nil {
		t.Fatal(err)
	}
	return path
}
