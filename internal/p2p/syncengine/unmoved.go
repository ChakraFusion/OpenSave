package syncengine

import (
	"context"

	"github.com/opensave/opensave/internal/delta"
	"github.com/opensave/opensave/internal/store"
)

// oneFolderNoRules reports whether a game's ManifestHash is the whole of what
// is compared for it: no other save locations, nothing left out.
func (e *Engine) oneFolderNoRules(gameID string) bool {
	roots, err := e.Store.GameRootPaths(gameID)
	return err == nil && len(roots) == 0 && e.rulesFor(gameID).Empty()
}

// currentHash is delta.CurrentHash of the game's save folder, held still
// while it is read, as ReadManifest does.
func (e *Engine) currentHash(ctx context.Context, game store.Game) (hash string, files int, err error) {
	done, err := e.Reading(ctx, game.ID)
	if err != nil {
		return "", 0, err
	}
	defer done()
	return delta.CurrentHash(game.SavePath)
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

// heldSave is a save found whole in a snapshot.
type heldSave struct{ snapshotID, hash string }

// heldBySnapshot reports whether a snapshot of this branch holds the save as
// it is now, its content hash being hash. By what the snapshots hold: the hash
// recorded with the last snapshot (Game.LastManifestHash) is the watcher's, and
// a snapshot recorded after a pull or under a peer's id leaves it alone. A save
// kept only by such snapshots read as not kept at all, and was archived once
// more for every device's newest snapshot — again after each clean-up, since
// those carry the other device's old dates.
//
// Looked up once per state of the save: comparing walks it.
func (e *Engine) heldBySnapshot(gameID, branch, hash string) bool {
	if e.Snapshots == nil || hash == "" {
		return false
	}
	e.heldMu.Lock()
	was, ok := e.heldBy[gameID]
	e.heldMu.Unlock()
	if ok && was.hash == hash {
		if s, err := e.Store.GetSnapshot(was.snapshotID); err == nil && s.BranchName == branch {
			return true
		}
	}
	id, held := e.Snapshots.HoldsCurrentSave(gameID, branch)
	if !held {
		return false
	}
	e.heldMu.Lock()
	if e.heldBy == nil {
		e.heldBy = map[string]heldSave{}
	}
	e.heldBy[gameID] = heldSave{id, hash}
	e.heldMu.Unlock()
	return true
}
