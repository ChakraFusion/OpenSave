package syncengine

import (
	"context"
	"slices"
	"testing"

	"github.com/opensave/opensave/internal/store"
)

// The snapshot recorded under the peer's id after a pull records what it
// holds, like any snapshot here: the next snapshot reuses it rather than
// compressing the whole save again.
func TestSync_TheSnapshotAfterAPullRecordsItsFiles(t *testing.T) {
	env := setupEngine(t)
	write(t, env.remoteDir, "save.dat", "remote progress")
	write(t, env.remoteDir, "profile.dat", "remote profile")
	env.transport.latestSnap = &SnapshotInfo{ID: "snap_777", Timestamp: "2026-06-01T00:00:00.000Z", Comment: "peer snap"}

	if _, err := env.engine.SyncWithPeer(context.Background(), "game1", env.peer); err != nil {
		t.Fatal(err)
	}
	if _, err := env.store.GetSnapshot("snap_777"); err != nil {
		t.Fatalf("mirror snapshot not recorded: %v", err)
	}
	files, err := env.store.SnapshotFiles("snap_777")
	if err != nil {
		t.Fatal(err)
	}
	if len(files) != 2 {
		t.Errorf("the snapshot after the pull records %d file(s), want 2: %+v", len(files), files)
	}
}

// A save that is the same on three devices, the others' newest snapshots
// months old: one of those is recorded here, for a device without a snapshot
// of the save, and that is enough. It used to be archived once per device, and
// the age clean-up, going by the old dates, deleted what the next minute's
// confirmation then archived again: the whole save, at every start and every
// six hours, on a device where nothing happened.
func TestMirror_AnOldDateIsNotDeletedAndMadeAgain(t *testing.T) {
	env, tr := setupIfHashEngine(t)
	ctx := context.Background()
	for _, dir := range []string{env.localDir, env.remoteDir} {
		write(t, dir, "save.dat", "same")
		write(t, dir, "deep/er.dat", "same too")
	}
	other := Peer{ID: "node_other", Name: "Other Device", Address: "127.0.0.1", Port: 9998}
	if err := env.store.UpsertPeer(store.Peer{ID: other.ID, Name: other.Name, Address: other.Address, Port: other.Port, Status: "online"}); err != nil {
		t.Fatal(err)
	}
	// This device's own snapshot, of an earlier save, is the newest by date.
	write(t, env.localDir, "save.dat", "before")
	own, err := env.engine.Snapshots.Create("game1", "", true)
	if err != nil {
		t.Fatal(err)
	}
	write(t, env.localDir, "save.dat", "same")

	confirm := func() {
		t.Helper()
		for _, p := range []struct {
			peer Peer
			snap string
		}{{env.peer, "snap_1"}, {other, "snap_2"}} {
			tr.latestSnap = &SnapshotInfo{ID: p.snap, Timestamp: "2024-01-01T00:00:00.000Z", Comment: "Auto backup"}
			// In full, and then the short way.
			for range 2 {
				if res, err := env.engine.SyncWithPeer(ctx, "game1", p.peer); err != nil || res.Status != "in_sync" {
					t.Fatalf("sync with %s = %+v, %v", p.peer.Name, res, err)
				}
			}
		}
	}
	ids := func() (out []string) {
		t.Helper()
		snaps, err := env.store.ListSnapshots("game1", "main")
		if err != nil {
			t.Fatal(err)
		}
		for _, s := range snaps {
			out = append(out, s.ID)
		}
		return out
	}

	confirm()
	want := []string{own.ID, "snap_1"}
	if got := ids(); !slices.Equal(got, want) {
		t.Fatalf("snapshots after confirming with both devices: %v, want %v", got, want)
	}
	if removed, _, _ := env.engine.Snapshots.PruneOlderThan(30); removed != 0 {
		t.Errorf("the clean-up removed %d: the only snapshot of the save as it is now", removed)
	}
	confirm()
	if got := ids(); !slices.Equal(got, want) {
		t.Errorf("snapshots after the clean-up and another confirmation: %v, want %v", got, want)
	}

	// The save moves on, on both sides, with no snapshot of it here: recorded.
	for _, dir := range []string{env.localDir, env.remoteDir} {
		write(t, dir, "save.dat", "played on")
	}
	tr.latestSnap = &SnapshotInfo{ID: "snap_3", Timestamp: "2024-02-01T00:00:00.000Z", Comment: "Auto backup"}
	if _, err := env.engine.SyncWithPeer(ctx, "game1", env.peer); err != nil {
		t.Fatal(err)
	}
	if _, err := env.store.GetSnapshot("snap_3"); err != nil {
		t.Errorf("a save no snapshot here holds was not recorded: %v", err)
	}
	// Now the one before it is only old.
	if removed, _, _ := env.engine.Snapshots.PruneOlderThan(30); removed != 1 {
		t.Errorf("the clean-up removed %d, want 1: the older recorded one", removed)
	}
}
