package store

import (
	"strings"
	"sync"
)

// Whether the list of files a game shares with a device (SetSyncState) is
// known to be whole for an agreed state.
//
// An agreement can be recorded before the list is: after "keep mine", the
// base is this device's save while the other still holds its own, and the
// list is only what the two had in common. The next confirmation completes
// it. One that found the state already agreed and stopped there would leave
// it short, and a file missing from it, deleted here later, reads as one only
// the other device has: it comes back.
//
// In memory, so each start confirms every game once in full. Any write to the
// list forgets it; what clears the list some other way clears the agreement
// with it, which is asked first.
type wholeShared struct {
	mu sync.Mutex
	of map[string]string // game and peer -> the agreed hash it is whole for
}

func wholeKey(gameID, peerID string) string { return gameID + "\x00" + peerID }

// NoteSharedWhole records that the shared files of a game and peer are all the
// files of the save that hashes to hash. After SetSyncState, which forgets it.
func (s *Store) NoteSharedWhole(gameID, peerID, hash string) {
	s.whole.mu.Lock()
	defer s.whole.mu.Unlock()
	if s.whole.of == nil {
		s.whole.of = map[string]string{}
	}
	s.whole.of[wholeKey(gameID, peerID)] = hash
}

// SharedWhole reports whether NoteSharedWhole was last told this hash, with no
// write to the list since.
func (s *Store) SharedWhole(gameID, peerID, hash string) bool {
	s.whole.mu.Lock()
	defer s.whole.mu.Unlock()
	return hash != "" && s.whole.of[wholeKey(gameID, peerID)] == hash
}

// forgetSharedWhole is for every device when peerID is "".
func (s *Store) forgetSharedWhole(gameID, peerID string) {
	s.whole.mu.Lock()
	defer s.whole.mu.Unlock()
	for k := range s.whole.of {
		if k == wholeKey(gameID, peerID) || (peerID == "" && strings.HasPrefix(k, gameID+"\x00")) {
			delete(s.whole.of, k)
		}
	}
}
