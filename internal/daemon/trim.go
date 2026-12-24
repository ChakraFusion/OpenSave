package daemon

import (
	"context"
	"os"
	"runtime"
	"runtime/debug"
	"time"
)

// Memory a burst of work needed is given back to the system when it is over.
//
// Go keeps freed memory up to what the next collection is due at, half as much
// again as is in use, which on an idle device is hours away: after one sync of
// a large save OpenSave showed that sync's memory for the rest of the day.
//
// And while nothing happens it collects sooner: that half again was the
// largest single thing an idle OpenSave held. A collection then costs as much
// as before and comes a few times as often, which is still seldom; under load
// it would not be, so there the setting OpenSave started with holds.
const (
	trimLook  = 30 * time.Second
	trimEvery = 10 // looks
	// trimFrom is the least worth a collection (a fraction of a second).
	trimFrom = 32 << 20
	// idleAlloc is the most allocated between two looks by a device doing
	// nothing: answering the other devices takes about a tenth of it.
	idleAlloc = 256 << 20
)

// gcPercentFor is the collector's setting for what was allocated since the
// last look, base being the one OpenSave started with.
func gcPercentFor(base int, allocated uint64) int {
	if base <= 0 || allocated > idleAlloc {
		return base
	}
	return max(base*2/5, 1)
}

func (d *Daemon) trimMemory(ctx context.Context) {
	base := debug.SetGCPercent(-1)
	debug.SetGCPercent(base)
	set := base
	defer func() { debug.SetGCPercent(base) }()
	fixed := os.Getenv("GOGC") != "" // someone's own choice

	var last uint64
	ticker := time.NewTicker(trimLook)
	defer ticker.Stop()
	for look := 1; ; look++ {
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
		}
		var m runtime.MemStats
		runtime.ReadMemStats(&m)
		if want := gcPercentFor(base, m.TotalAlloc-last); !fixed && want != set {
			debug.SetGCPercent(want)
			set = want
		}
		last = m.TotalAlloc
		if look%trimEvery == 0 && m.HeapIdle-m.HeapReleased >= trimFrom {
			debug.FreeOSMemory()
		}
	}
}
