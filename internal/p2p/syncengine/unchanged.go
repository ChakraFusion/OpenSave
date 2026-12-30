package syncengine

import (
	"context"
	"maps"
	"slices"

	"github.com/opensave/opensave/internal/delta"
	"github.com/opensave/opensave/internal/store"
)

// Leaving out the list of a peer's files where this device can write it
// itself.
//
// The periodic reconcile fetched the whole list of every game from every peer
// once a minute, to learn that nothing had changed: for a save of a quarter of
// a million files, tens of MB of JSON each time. So the peer is told what the
// two saves hashed to when they were last found to be the same
// (ManifestQuery.IfHash). Where its save still hashes to that, it answers
// everything else as always and leaves the list out
// (ManifestResponse.Unchanged). This device reads its own save next, as in any
// sync, and if that is still the same as well, its own list is the peer's.
// From there on the sync runs as it would have.
//
// The hash is over the lists as the disks have them, before exclusion rules
// and without launcher files being left out. A game whose launcher file is
// another on each device therefore has its list sent every time, as before.

// noteSameList remembers that the lists of a game's main save location here
// and on a peer are the same, or that they are not. Only of a game with one
// location: that is the only kind whose list may be left out. In memory, so
// each start fetches every list once.
func (e *Engine) noteSameList(gameID, peerID string, local, remote delta.Manifest) {
	hash := local.ManifestHash()
	if len(remote.Extra) > 0 || remote.ManifestHash() != hash {
		hash = ""
	}
	e.sameListMu.Lock()
	defer e.sameListMu.Unlock()
	if e.sameList == nil {
		e.sameList = map[string]string{}
	}
	key := gameID + "\x00" + peerID
	if hash == "" {
		delete(e.sameList, key)
		return
	}
	e.sameList[key] = hash
}

func (e *Engine) sameListAs(gameID, peerID string) string {
	e.sameListMu.Lock()
	defer e.sameListMu.Unlock()
	return e.sameList[gameID+"\x00"+peerID]
}

// saveRead is this device's save as readHeld read it, and where it was then.
type saveRead struct {
	manifest delta.Manifest
	at       saveAt
}

// fetchListIfChanged is fetchManifest for a sync. Where the peer left its list
// out, the save here has been read to stand in for it, and is returned so that
// it need not be read again.
func (e *Engine) fetchListIfChanged(ctx context.Context, peer Peer, game store.Game, q ManifestQuery) (ManifestResponse, *saveRead, error) {
	q.IfHash = e.sameListAs(game.ID, peer.ID)
	answer, err := e.fetchManifest(ctx, peer, game.ID, q)
	if err != nil || !answer.Unchanged {
		return answer, nil, err
	}
	at := e.whereSaveIs(game.ID)
	if now, err := e.Store.GetGame(game.ID); err == nil {
		local, err := e.readHeld(ctx, game.ID, delta.PrimaryRoot, now.SavePath, e.rulesFor(game.ID))
		if err == nil && q.IfHash != "" && local.ManifestHash() == q.IfHash {
			// A copy: what a sync does to the one must not show in the other.
			answer.Manifest = local
			answer.Manifest.Files = maps.Clone(local.Files)
			answer.Manifest.Dirs = slices.Clone(local.Dirs)
			answer.Manifest.Extra = nil
			return answer, &saveRead{manifest: local, at: at}, nil
		}
	}
	// Changed here since, or not to be read: the list is needed after all.
	q.IfHash = ""
	answer, err = e.fetchManifest(ctx, peer, game.ID, q)
	return answer, nil, err
}
