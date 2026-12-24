package store

import (
	"sync"
	"time"
)

// When a game was last confirmed in sync with a device, between the times it
// is written down.
//
// The column sits in the row that also lists every file the two share, 7 MB of
// it for a save of 238,000 files, and SQLite reads all of a row to change any
// of it. A game nothing happens to is confirmed all day long, so its time is
// kept here and written once in a while; what is asked for is the newer.
type stillSynced struct {
	mu      sync.Mutex
	at      map[string]string    // game and peer (wholeKey) -> ISO 8601
	written map[string]time.Time // when the row last took one
}

// stillSyncedWriteEvery is how far the row may fall behind: what is lost of
// the time shown when OpenSave is ended.
const stillSyncedWriteEvery = time.Hour

// NoteGameStillSynced is UpdateGamePeerLastSynced for a game that did not move.
func (s *Store) NoteGameStillSynced(gameID, peerID, timestampISO8601 string) error {
	k := wholeKey(gameID, peerID)
	s.still.mu.Lock()
	recent := time.Since(s.still.written[k]) < stillSyncedWriteEvery
	if recent {
		s.still.at[k] = timestampISO8601
	}
	s.still.mu.Unlock()
	if recent {
		return nil
	}
	return s.UpdateGamePeerLastSynced(gameID, peerID, timestampISO8601)
}

// noteWritten records that the row holds this time.
func (n *stillSynced) noteWritten(gameID, peerID, ts string) {
	n.mu.Lock()
	defer n.mu.Unlock()
	if n.at == nil {
		n.at, n.written = map[string]string{}, map[string]time.Time{}
	}
	k := wholeKey(gameID, peerID)
	n.at[k], n.written[k] = ts, time.Now()
}

// newer is the later of the row's time and the one kept here. ISO 8601 in UTC
// sorts by time.
func (n *stillSynced) newer(gameID, peerID, row string) string {
	n.mu.Lock()
	defer n.mu.Unlock()
	return max(row, n.at[wholeKey(gameID, peerID)])
}
