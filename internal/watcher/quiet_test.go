package watcher

import (
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/opensave/opensave/internal/delta"
)

// While a folder is watched its hash is answered from memory, and every kind
// of change to it is seen at once: far sooner than the memory would age.
func TestQuiet_AWatchedSaveIsNeverAnsweredStale(t *testing.T) {
	dir := t.TempDir()
	sub := filepath.Join(dir, "slot1")
	if err := os.Mkdir(sub, 0o777); err != nil {
		t.Fatal(err)
	}
	put := func(path, content string) {
		t.Helper()
		if err := os.WriteFile(path, []byte(content), 0o666); err != nil {
			t.Fatal(err)
		}
	}
	put(filepath.Join(dir, "a.sav"), "a")
	put(filepath.Join(sub, "b.sav"), "b")

	eng := New(newCollector().callbacks())
	t.Cleanup(eng.Stop)
	if err := eng.Watch("quiet", dir); err != nil {
		t.Fatal(err)
	}
	fresh := func() string {
		m, err := delta.BuildManifest(dir)
		if err != nil {
			t.Fatal(err)
		}
		return m.ManifestHash()
	}
	for name, change := range map[string]func(){
		"written":        func() { put(filepath.Join(dir, "a.sav"), "changed") },
		"in a subfolder": func() { put(filepath.Join(sub, "b.sav"), "changed too") },
		"made":           func() { put(filepath.Join(sub, "c.sav"), "c") },
		"renamed":        func() { os.Rename(filepath.Join(sub, "c.sav"), filepath.Join(sub, "d.sav")) },
		"new folder":     func() { os.Mkdir(filepath.Join(dir, "slot2"), 0o777) },
		"deleted":        func() { os.Remove(filepath.Join(dir, "a.sav")) },
	} {
		if _, _, err := delta.CurrentHash(dir); err != nil {
			t.Fatal(err)
		}
		change()
		want := fresh()
		if !waitUntil(5*time.Second, func() bool {
			got, _, err := delta.CurrentHash(dir)
			return err == nil && got == want
		}) {
			t.Errorf("%s: the hash from before was still given", name)
		}
	}
}
