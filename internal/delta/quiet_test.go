package delta

import (
	"os"
	"path/filepath"
	"testing"
	"time"
)

func quietSaveAt(t *testing.T) (root string, healthy *bool) {
	t.Helper()
	root = t.TempDir()
	if err := os.WriteFile(filepath.Join(root, "a.sav"), []byte("one"), 0o644); err != nil {
		t.Fatal(err)
	}
	ok := true
	WatchBegan(root, func() bool { return ok })
	t.Cleanup(func() { WatchEnded(root) })
	return root, &ok
}

func mustCurrent(t *testing.T, root string) string {
	t.Helper()
	h, _, err := CurrentHash(root)
	if err != nil {
		t.Fatal(err)
	}
	return h
}

func TestCurrentHash_IsTheManifestHash(t *testing.T) {
	root, _ := quietSaveAt(t)
	if err := os.WriteFile(filepath.Join(root, "remotecache.vdf"), []byte("x"), 0o644); err != nil {
		t.Fatal(err)
	}
	m, err := BuildManifest(root)
	if err != nil {
		t.Fatal(err)
	}
	for range 2 { // walked, then remembered
		h, files, err := CurrentHash(root)
		if err != nil || h != m.ManifestHash() || files != 1 {
			t.Fatalf("got %s, %d files, %v; want %s and the one save file", h, files, err, m.ManifestHash())
		}
	}
	if _, _, ok := quietHash(root); !ok {
		t.Error("a quiet watched save was not remembered")
	}
}

// Everything that may have changed the save, or may have gone unseen, ends it.
func TestCurrentHash_IsForgotten(t *testing.T) {
	for name, end := range map[string]func(root string, healthy *bool){
		"event":             func(root string, _ *bool) { Disturbed(root) },
		"write here":        func(root string, _ *bool) { InvalidateFiles(root, []string{filepath.Join(root, "a.sav")}) },
		"write, none named": func(root string, _ *bool) { InvalidateFiles(root, nil) },
		"folder dropped":    func(root string, _ *bool) { InvalidateRoot(root) },
		"parent dropped":    func(root string, _ *bool) { InvalidateRoot(filepath.Dir(root)) },
		"subfolder dropped": func(root string, _ *bool) { InvalidateRoot(filepath.Join(root, "sub")) },
		"watch unwell":      func(_ string, healthy *bool) { *healthy = false },
		"folder gone":       func(root string, _ *bool) { os.RemoveAll(root) },
		"aged": func(root string, _ *bool) {
			quiet.Lock()
			quiet.saves[quietKey(root)].until = time.Now().Add(-time.Second)
			quiet.Unlock()
		},
	} {
		t.Run(name, func(t *testing.T) {
			root, healthy := quietSaveAt(t)
			mustCurrent(t, root)
			if _, _, ok := quietHash(root); !ok {
				t.Fatal("setup: not remembered")
			}
			end(root, healthy)
			if _, _, ok := quietHash(root); ok {
				t.Error("still answered from memory")
			}
		})
	}
}

func TestCurrentHash_NothingKeptWithoutAWatchOrAcrossAChange(t *testing.T) {
	root := t.TempDir()
	mustCurrent(t, root)
	if _, _, ok := quietHash(root); ok {
		t.Error("kept for a folder nobody watches")
	}
	root, _ = quietSaveAt(t)
	mark := markQuiet(root)
	Disturbed(root) // while the walk ran
	mark.keep("stale", 1)
	if _, _, ok := quietHash(root); ok {
		t.Error("kept a walk the save changed under")
	}
}

func TestQuietFor_IsBounded(t *testing.T) {
	if quietFor(0) != quietMin || quietFor(time.Hour) != quietMax || quietFor(time.Second) != 5*time.Minute {
		t.Errorf("got %v, %v, %v", quietFor(0), quietFor(time.Hour), quietFor(time.Second))
	}
}
