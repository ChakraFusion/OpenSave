package syncengine

import (
	"context"
	"time"

	"github.com/opensave/opensave/internal/delta"
	"github.com/opensave/opensave/internal/store"
)

// A game that is the same on both devices, and was the last time they looked,
// is confirmed so every minute. This is that case, done without walking the
// save or rewriting what is already recorded (see also quick.go).

// stampEvery is how often "still in sync" is written down. The time is shown
// to people and nothing is decided more loosely for its being a little old;
// written at every confirmation, it was a write to the database per game and
// device, twice a minute, and the dashboard drawn again for each.
const stampEvery = 5 * time.Minute

// recordStillSynced is recordSynced for a game that did not move: only when
// what is recorded has aged. Reports whether it was written.
func (e *Engine) recordStillSynced(gameID, peerID string) bool {
	e.stampedMu.Lock()
	at, ok := e.stamped[servedKey(gameID, peerID)]
	e.stampedMu.Unlock()
	if ok && time.Since(at) < stampEvery {
		return false
	}
	ts := syncedNow()
	_ = e.Store.UpdatePeerLastSynced(peerID, ts)
	_ = e.Store.NoteGameStillSynced(gameID, peerID, ts)
	e.noteStamped(gameID, peerID)
	return true
}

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

// stillInSync handles a peer's "in-sync" report about a state already agreed
// on with it and still held here, with the list of what both hold recorded for
// it: nothing is left to record but the time. False for anything else, which ConfirmInSync looks at.
func (e *Engine) stillInSync(ctx context.Context, game store.Game, peer Peer, claimedHash string) bool {
	if claimedHash == "" || e.Store.GetAgreedHash(game.ID, peer.ID) != claimedHash || !e.oneFolderNoRules(game.ID) ||
		!e.Store.SharedWhole(game.ID, peer.ID, claimedHash) {
		return false
	}
	hash, _, err := e.currentHash(ctx, game)
	if err != nil || hash != claimedHash {
		return false
	}
	if e.recordStillSynced(game.ID, peer.ID) {
		e.notifySyncConfirmed(game.ID)
	}
	return true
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
