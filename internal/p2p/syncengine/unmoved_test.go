package syncengine

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/opensave/opensave/internal/delta"
)

// Confirming again what is already agreed records nothing new until the time
// shown has aged; a changed save is looked at in full.
func TestStillInSync_StampsSeldomAndNotForAChange(t *testing.T) {
	env, _ := setupIfHashEngine(t)
	ctx := context.Background()
	write(t, env.localDir, "save.dat", "same")
	write(t, env.remoteDir, "save.dat", "same")
	if _, err := env.engine.SyncGame(ctx, "game1", []Peer{env.peer}); err != nil {
		t.Fatal(err)
	}
	game, err := env.store.GetGame("game1")
	if err != nil {
		t.Fatal(err)
	}
	agreed := env.store.GetAgreedHash("game1", env.peer.ID)
	env.engine.ConfirmInSync(ctx, "game1", env.peer, agreed) // once in full
	told := 0
	env.engine.Progress.OnSyncConfirmed = func(string) { told++ }

	for range 3 {
		if !env.engine.stillInSync(ctx, game, env.peer, agreed) {
			t.Fatal("an agreed, unchanged save was not recognised")
		}
	}
	if told != 0 {
		t.Errorf("a time just recorded was recorded %d times again", told)
	}
	env.engine.stamped[servedKey("game1", env.peer.ID)] = time.Now().Add(-stampEvery - time.Second)
	if !env.engine.stillInSync(ctx, game, env.peer, agreed) || told != 1 {
		t.Errorf("an aged time was recorded %d times, want 1", told)
	}

	if env.engine.stillInSync(ctx, game, env.peer, "another hash") {
		t.Error("a hash never agreed on was taken for the agreed one")
	}
	write(t, env.localDir, "save.dat", "changed")
	if env.engine.stillInSync(ctx, game, env.peer, agreed) {
		t.Error("a changed save was taken for the agreed one")
	}
}

// A save emptied before the filesystem has said so: the remembered state still
// says it holds files, and the sync must not carry the deletion over.
func TestEmptied_BeforeTheWatchHeardOfIt(t *testing.T) {
	env, _ := setupIfHashEngine(t)
	ctx := context.Background()
	write(t, env.localDir, "save.dat", "same")
	write(t, env.remoteDir, "save.dat", "same")
	if _, err := env.engine.SyncGame(ctx, "game1", []Peer{env.peer}); err != nil {
		t.Fatal(err)
	}
	delta.WatchBegan(env.localDir, func() bool { return true })
	t.Cleanup(func() { delta.WatchEnded(env.localDir) })
	if _, _, err := delta.CurrentHash(env.localDir); err != nil {
		t.Fatal(err)
	}
	// No Disturbed: the event is still on its way. The peer changed, so this
	// is no quick answer.
	if err := os.Remove(filepath.Join(env.localDir, "save.dat")); err != nil {
		t.Fatal(err)
	}
	write(t, env.remoteDir, "other.dat", "new there")

	if _, err := env.engine.SyncGame(ctx, "game1", []Peer{env.peer}); !errors.Is(err, ErrHeld) {
		t.Errorf("the sync of an emptied save ended with %v, want it held", err)
	}
	if got := readFile(t, env.remoteDir, "save.dat"); got != "same" {
		t.Errorf("the other device's copy is %q, want it kept", got)
	}
}

// "Keep mine" records the agreement while the other device still holds its own
// save, with only the files both had. Once it has taken this one, confirming
// that must complete the list, on whichever side is asked, although the state
// was agreed already: a file left out of it and deleted here would come back.
func TestAgreedBeforeShared_TheListIsCompleted(t *testing.T) {
	for name, confirm := range map[string]func(env *engineEnv, agreed string){
		"told by the other device": func(env *engineEnv, agreed string) {
			env.engine.ConfirmInSync(context.Background(), "game1", env.peer, agreed)
		},
		"asked from here": func(env *engineEnv, _ string) {
			if _, err := env.engine.SyncGame(context.Background(), "game1", []Peer{env.peer}); err != nil {
				t.Fatal(err)
			}
		},
	} {
		t.Run(name, func(t *testing.T) {
			env, _ := setupIfHashEngine(t)
			for _, dir := range []string{env.localDir, env.remoteDir} {
				write(t, dir, "both.dat", "same")
				write(t, dir, "mine.dat", "only here until now")
			}
			m, err := delta.BuildManifest(env.localDir)
			if err != nil {
				t.Fatal(err)
			}
			agreed := m.ManifestHash()
			// As markResolvedLocal leaves it.
			if err := env.store.SetSyncState("game1", env.peer.ID, []string{"both.dat"}, nil); err != nil {
				t.Fatal(err)
			}
			if err := env.store.SetAgreedHash("game1", env.peer.ID, agreed); err != nil {
				t.Fatal(err)
			}
			shared := func() int {
				files, _, err := env.store.GetSyncState("game1", env.peer.ID)
				if err != nil {
					t.Fatal(err)
				}
				return len(files)
			}
			confirm(env, agreed)
			if n := shared(); n != 2 {
				t.Fatalf("%d files recorded as shared, want both", n)
			}
			// And again after something took a file out of it.
			if err := env.store.ForgetSharedPaths("game1", "", []string{"mine.dat"}, nil); err != nil {
				t.Fatal(err)
			}
			confirm(env, agreed)
			if n := shared(); n != 2 {
				t.Errorf("after a file was taken out, %d recorded as shared, want both again", n)
			}
		})
	}
}
