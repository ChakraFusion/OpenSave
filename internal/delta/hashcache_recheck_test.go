package delta

import (
	"fmt"
	"testing"
	"time"
)

// Entries that come of age together are read again a share at a time, every
// one of them in the end, and none twice before the rest have had their turn.
func TestRecheck_IsSpreadOut(t *testing.T) {
	ClearHashCache()
	t.Cleanup(ClearHashCache)
	const files = 20_000
	start := time.Now()
	due := start.Add(-2 * cacheMaxAge)
	keys := make([]cacheKey, files)
	hashCache.Lock()
	defer hashCache.Unlock()
	for i := range keys {
		keys[i] = splitKey(fmt.Sprint("save/", i))
		hashCache.entries[keys[i]] = cacheEntry{stamp: cacheStamp{size: 200 << 10}, storedAt: momentOf(due)}
	}
	read, most, minutes := 0, 0, 0
	for ; read < files && minutes < 600; minutes++ {
		now := start.Add(time.Duration(minutes) * time.Minute)
		n := 0
		for pass := 0; pass < 2; pass++ { // more passes do not mean more reading
			for _, k := range keys {
				e := hashCache.entries[k]
				if now.Sub(e.storedAt.time()) < cacheMaxAge || !recheckLocked(e, now) {
					continue
				}
				e.storedAt = momentOf(now)
				hashCache.entries[k] = e
				n++
			}
		}
		read += n
		most = max(most, n)
	}
	if read != files || minutes < 60 {
		t.Errorf("%d of %d files were read again after %d minutes, want all, over hours", read, files, minutes)
	}
	if most > files/200 {
		t.Errorf("%d of %d files were read again in one minute", most, files)
	}
}
