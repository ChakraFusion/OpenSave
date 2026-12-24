package delta

import "time"

// The re-read of entries past cacheMaxAge, spread out.
//
// A save's files are hashed together, so their entries came of age together,
// and the re-read meant to be staggered per file was the whole save at once,
// every hour. Now what is due is re-read a share at a time: as much per
// minute as gets round the cache in cacheMaxAge, and until its turn comes an
// entry is served as it is. An entry can be older than cacheMaxAge by about as
// much again before it is looked at — after a start, everything kept from a
// run hours ago is due at once — and no longer.
const (
	// recheckPerFile is what reading a file costs before its first byte, in
	// bytes of reading. Measured: 0.18 ms for a 3 KB save file.
	recheckPerFile = 64 << 10
	// recheckMinPerMinute gets round an ordinary library in minutes once it is
	// due, at a few hundredths of a second of work a minute.
	recheckMinPerMinute = 16 << 20
	// recheckMaxGap bounds what a quiet spell saves up.
	recheckMaxGap = 20 * time.Minute
)

func recheckCost(e cacheEntry) int64 { return recheckPerFile + e.stamp.size }

// recheckLocked reports whether an entry past cacheMaxAge is to be re-read
// now. The caller holds hashCache.
func recheckLocked(e cacheEntry, now time.Time) bool {
	r := &hashCache.recheck
	gap := now.Sub(r.at)
	if r.at.IsZero() || gap < 0 {
		gap = time.Minute
	}
	if gap >= time.Minute {
		gap = min(gap, recheckMaxGap)
		var all int64
		for _, v := range hashCache.entries {
			all += recheckCost(v)
		}
		perMinute := max(all/int64(cacheMaxAge/time.Minute), recheckMinPerMinute)
		// What the last share overran is taken off this one; what it left is
		// not added.
		r.left = min(r.left, 0) + int64(float64(perMinute)*gap.Minutes())
		r.at = now
	}
	if r.left <= 0 {
		return false
	}
	r.left -= recheckCost(e)
	return true
}

// recheckBudget is the state of recheckLocked: what is left of the current
// share, and when it began.
type recheckBudget struct {
	left int64
	at   time.Time
}
