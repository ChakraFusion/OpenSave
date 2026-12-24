package watcher

import (
	"github.com/fsnotify/fsnotify"

	"github.com/opensave/opensave/internal/delta"
)

// What the watch tells delta/quiet.go, which answers "what does this save
// hash to" without a walk for as long as nothing here says it changed.

// roots is every save location this watch covers.
func (gw *gameWatch) roots() []string {
	return append([]string{gw.savePath}, mapValues(gw.extra)...)
}

// whole reports whether the watch sees everything in its folders right now:
// no events lost or left waiting, no folder yet to be watched.
func (gw *gameWatch) whole() bool {
	return !gw.stopped.Load() && !gw.busy.Load() && !gw.rewatch.Load() && len(gw.folders) == 0 && len(gw.checks) == 0
}

// disturbed passes an event on as it arrives, not after the debounce, and
// before it is judged: a file that is no save (eventRelevant) can still be
// part of the hash. For a single-file save the folder's other files are not.
func (gw *gameWatch) disturbed(event fsnotify.Event) {
	if gw.isFile && !gw.eventRelevant(event) {
		return
	}
	gw.disturbedAll()
}

// disturbedAll is every location at once: an event names a path as the
// filesystem spells it, and working out whose it is could go wrong where
// this only costs a walk.
func (gw *gameWatch) disturbedAll() {
	for _, root := range gw.roots() {
		delta.Disturbed(root)
	}
}
