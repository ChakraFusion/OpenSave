package syncengine

import (
	"context"
	"testing"

	"github.com/opensave/opensave/internal/delta"
)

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
