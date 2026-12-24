package store

import (
	"testing"
	"time"
)

// A time noted for a game that did not move is what is reported, and goes to
// the row only once the row's own has aged.
func TestNoteGameStillSynced(t *testing.T) {
	s := openTestStore(t)
	if err := s.CreateGame(Game{ID: "g", Name: "G", SavePath: "x"}); err != nil {
		t.Fatal(err)
	}
	row := func() (ts string) {
		t.Helper()
		if err := s.db.Get(&ts, `SELECT last_synced FROM game_peer_sync_state WHERE game_id = 'g' AND peer_id = 'p'`); err != nil {
			t.Fatal(err)
		}
		return ts
	}
	note := func(ts string) {
		t.Helper()
		if err := s.NoteGameStillSynced("g", "p", ts); err != nil {
			t.Fatal(err)
		}
		if got, err := s.GameLastSynced("g"); err != nil || got["p"] != ts {
			t.Errorf("reported %q, %v, want %q", got["p"], err, ts)
		}
	}
	const first, second, third = "2026-01-01T10:00:00.000Z", "2026-01-01T10:05:00.000Z", "2026-01-01T11:01:00.000Z"
	note(first)
	if row() != first {
		t.Errorf("the first time was not written: %q", row())
	}
	note(second)
	if row() != first {
		t.Errorf("a time minutes later was written: %q", row())
	}
	s.still.written[wholeKey("g", "p")] = time.Now().Add(-stillSyncedWriteEvery)
	note(third)
	if row() != third {
		t.Errorf("an aged row was not written: %q", row())
	}
}
