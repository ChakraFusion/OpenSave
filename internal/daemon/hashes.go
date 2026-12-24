package daemon

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"time"

	"github.com/opensave/opensave/internal/delta"
)

// hashCacheFile is where the hashes of the tracked saves are kept between
// runs (delta/hashcache_keep.go). Deleting it costs one slow start.
const hashCacheFile = "hash-cache.bin"

// How often the hashes are written while OpenSave runs, when there are new
// ones: the app is often ended with the session rather than closed, and then
// nothing is written at the end.
const (
	hashesFirstSave = 3 * time.Minute
	hashesSaveEvery = 15 * time.Minute
)

func (d *Daemon) hashCachePath() string { return filepath.Join(d.Paths.HomeDir, hashCacheFile) }

// loadHashes reads the kept hashes, before anything looks at a save.
func (d *Daemon) loadHashes() {
	d.hashesKept = true
	// Left by a save that was cut off.
	if left, err := filepath.Glob(d.hashCachePath() + ".*.tmp"); err == nil {
		for _, p := range left {
			_ = os.Remove(p)
		}
	}
	if _, err := delta.LoadHashCache(d.hashCachePath()); err != nil {
		d.Log.Log("info", fmt.Sprintf("the kept file hashes could not be used (%v); the saves are read again", err))
	}
}

// saveHashes writes the hashes for the next start, if there are new ones.
func (d *Daemon) saveHashes() {
	if !d.hashesKept || delta.UnsavedHashes() == 0 {
		return
	}
	if err := delta.SaveHashCache(d.hashCachePath()); err != nil {
		d.Log.Log("warn", fmt.Sprintf("could not keep the file hashes for the next start: %v", err))
	}
}

func (d *Daemon) keepHashes(ctx context.Context) {
	next := time.NewTimer(hashesFirstSave)
	defer next.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-next.C:
			d.saveHashes()
			next.Reset(hashesSaveEvery)
		}
	}
}
