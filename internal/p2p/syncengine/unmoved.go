package syncengine

import (
	"github.com/opensave/opensave/internal/delta"
)

// oneFolderNoRules reports whether a game's ManifestHash is the whole of what
// is compared for it: no other save locations, nothing left out.
func (e *Engine) oneFolderNoRules(gameID string) bool {
	roots, err := e.Store.GameRootPaths(gameID)
	return err == nil && len(roots) == 0 && e.rulesFor(gameID).Empty()
}

// recordAgreed records a state both devices hold: the base, and as shared
// files all of them. local is that state as read here, hash its ManifestHash.
func (e *Engine) recordAgreed(gameID, peerID string, local delta.Manifest, hash string) {
	whole := e.persistLineage(gameID, peerID, local, local) // identical sides: lineage = our own paths
	_ = e.Store.SetAgreedHash(gameID, peerID, hash)
	if whole && e.rulesFor(gameID).Empty() {
		e.Store.NoteSharedWhole(gameID, peerID, hash)
	}
}
