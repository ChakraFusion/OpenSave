package delta

import (
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"testing"
	"time"
)

// A restart does not read a save again that has not changed, and does read
// what has.
func TestKeptHashes_SurviveARestart(t *testing.T) {
	root, kept := t.TempDir(), filepath.Join(t.TempDir(), "hashes")
	big := make([]byte, 3*defaultBlockSize+7) // several blocks
	for i := range big {
		big[i] = byte(i / 1000)
	}
	before := cachedSave(t, root, map[string]string{"a.bin": "AAAA", "b.bin": "AAAA", "big.bin": string(big), "empty.bin": ""})
	if err := SaveHashCache(kept); err != nil {
		t.Fatal(err)
	}
	if n := UnsavedHashes(); n != 0 {
		t.Errorf("%d hashes count as unsaved after saving", n)
	}

	ClearHashCache() // the restart
	stamp := time.Now().Add(-2 * time.Hour).Truncate(time.Second)
	writeAt(t, filepath.Join(root, "a.bin"), "BBBB", stamp)                  // same size and time: only the kept hash says AAAA
	writeAt(t, filepath.Join(root, "b.bin"), "BBBB", stamp.Add(time.Second)) // changed while closed
	if n, err := LoadHashCache(kept); err != nil || n != 4 {
		t.Fatalf("loaded %d entries, %v; want 4", n, err)
	}
	after, err := BuildManifest(root)
	if err != nil {
		t.Fatal(err)
	}
	for _, same := range []string{"a.bin", "big.bin", "empty.bin"} {
		if !reflect.DeepEqual(after.Files[same], before.Files[same]) {
			t.Errorf("%s came back as %+v, want %+v", same, after.Files[same], before.Files[same])
		}
	}
	if after.Files["b.bin"].Hash == before.Files["b.bin"].Hash {
		t.Error("b.bin changed while OpenSave was closed, and its old hash was served")
	}
}

func cachedSave(t *testing.T, root string, files map[string]string) Manifest {
	t.Helper()
	ClearHashCache()
	t.Cleanup(ClearHashCache)
	stamp := time.Now().Add(-2 * time.Hour).Truncate(time.Second)
	for rel, content := range files {
		writeAt(t, filepath.Join(root, rel), content, stamp)
	}
	m, err := BuildManifest(root)
	if err != nil {
		t.Fatal(err)
	}
	return m
}

// A damaged file is not used at all: one wrong hash would describe a save
// that does not exist.
func TestKeptHashes_DamagedFileIsNotUsed(t *testing.T) {
	kept := filepath.Join(t.TempDir(), "hashes")
	cachedSave(t, t.TempDir(), map[string]string{"a.bin": "AAAA", "b.bin": "BBBB"})
	if err := SaveHashCache(kept); err != nil {
		t.Fatal(err)
	}
	good, err := os.ReadFile(kept)
	if err != nil {
		t.Fatal(err)
	}
	try := func(what string, data []byte) {
		t.Helper()
		ClearHashCache()
		if err := os.WriteFile(kept, data, 0o666); err != nil {
			t.Fatal(err)
		}
		if n, err := LoadHashCache(kept); err == nil || n != 0 {
			t.Errorf("%s: loaded %d entries, %v; want an error and none", what, n, err)
		}
		if n, _ := hashCacheStats(); n != 0 {
			t.Errorf("%s: %d entries are in use", what, n)
		}
	}
	for i := range good { // any one byte
		bad := append([]byte(nil), good...)
		bad[i] ^= 0x10
		try(fmt.Sprintf("byte %d changed", i), bad)
	}
	for _, n := range []int{0, 5, len(good) / 2, len(good) - 1} {
		try(fmt.Sprintf("cut to %d bytes", n), good[:n])
	}
	if n, err := LoadHashCache(filepath.Join(t.TempDir(), "none")); n != 0 || err != nil {
		t.Errorf("no file: %d, %v; want nothing and no error", n, err)
	}
}

func TestKeptHashes_LeavesOutWhatNothingUses(t *testing.T) {
	root, kept := t.TempDir(), filepath.Join(t.TempDir(), "hashes")
	cachedSave(t, root, map[string]string{"a.bin": "AAAA", "gone.bin": "AAAA"})
	hashCache.Lock()
	k := splitKey(cacheKeyFor(filepath.Join(root, "gone.bin")))
	e := hashCache.entries[k]
	e.usedAt = momentOf(time.Now().Add(-keepUnusedFor - time.Hour))
	hashCache.entries[k] = e
	hashCache.Unlock()
	if err := SaveHashCache(kept); err != nil {
		t.Fatal(err)
	}
	ClearHashCache()
	if n, err := LoadHashCache(kept); n != 1 || err != nil {
		t.Errorf("loaded %d, %v; want only the file still in use", n, err)
	}
}

// Reading a file again and finding it as it was leaves nothing to save.
func TestRecheck_IsNothingNewToSave(t *testing.T) {
	root, kept := t.TempDir(), filepath.Join(t.TempDir(), "hashes")
	cachedSave(t, root, map[string]string{"a.bin": "AAAA"})
	if UnsavedHashes() != 1 {
		t.Fatalf("%d unsaved after the first read, want 1", UnsavedHashes())
	}
	if err := SaveHashCache(kept); err != nil {
		t.Fatal(err)
	}
	k := splitKey(cacheKeyFor(filepath.Join(root, "a.bin")))
	hashCache.Lock()
	e := hashCache.entries[k]
	e.storedAt = momentOf(time.Now().Add(-2 * cacheMaxAge))
	hashCache.entries[k] = e
	hashCache.Unlock()
	if _, err := BuildManifest(root); err != nil {
		t.Fatal(err)
	}
	if e, _ := lookup(k); time.Since(e.storedAt.time()) > cacheMaxAge {
		t.Error("the entry was due and was not read again")
	}
	if n := UnsavedHashes(); n != 0 {
		t.Errorf("%d unsaved after a re-read that found the same, want 0", n)
	}
}
