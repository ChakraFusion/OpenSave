package syncengine

import (
	"context"
	"testing"

	"github.com/opensave/opensave/internal/delta"
)

// ifHashTransport leaves out the list as a current peer does, and counts how
// often it did and did not.
type ifHashTransport struct {
	*fakeTransport
	full, unchanged int
}

func (t *ifHashTransport) FetchManifest(ctx context.Context, peer Peer, gameID string, q ManifestQuery) (ManifestResponse, error) {
	resp, err := t.fakeTransport.FetchManifest(ctx, peer, gameID, q)
	if err != nil {
		return resp, err
	}
	if q.IfHash != "" && resp.Manifest.ManifestHash() == q.IfHash {
		t.unchanged++
		resp.Manifest, resp.Unchanged = delta.Manifest{}, true
		return resp, nil
	}
	t.full++
	return resp, nil
}

// setupSameSave is two devices found to hold the same save.
func setupSameSave(t *testing.T) (*engineEnv, *ifHashTransport) {
	t.Helper()
	env := setupEngine(t)
	tr := &ifHashTransport{fakeTransport: env.transport}
	env.engine.Transport = tr
	write(t, env.localDir, "save.dat", "same")
	write(t, env.remoteDir, "save.dat", "same")
	syncIs(t, env, "in_sync")
	if tr.full != 1 || tr.unchanged != 0 {
		t.Fatalf("setup: %d lists and %d left out, want 1 and 0", tr.full, tr.unchanged)
	}
	return env, tr
}

func syncIs(t *testing.T, env *engineEnv, want string) Result {
	t.Helper()
	res, err := env.engine.SyncWithPeer(context.Background(), "game1", env.peer)
	if err != nil || res.Status != want {
		t.Fatalf("sync = %+v, %v; want %s", res, err, want)
	}
	return res
}

func TestUnchanged_TheListIsLeftOut(t *testing.T) {
	env, tr := setupSameSave(t)
	for range 3 {
		syncIs(t, env, "in_sync")
	}
	if tr.full != 1 || tr.unchanged != 3 {
		t.Errorf("%d lists and %d left out, want 1 and 3", tr.full, tr.unchanged)
	}
}

func TestUnchanged_AChangeThereSendsTheList(t *testing.T) {
	env, tr := setupSameSave(t)
	write(t, env.remoteDir, "new.dat", "made on the other device")
	if res := syncIs(t, env, "updated"); res.Direction != "pull" {
		t.Errorf("direction = %s, want pull", res.Direction)
	}
	if tr.unchanged != 0 {
		t.Error("the list was left out of a changed save")
	}
	if got := readSave(t, env.localDir, "new.dat"); got != "made on the other device" {
		t.Errorf("new.dat = %q here", got)
	}
}

// The peer leaves its list out, but the save here is another one by now: the
// list is asked for after all, and the peer told to take the change.
func TestUnchanged_AChangeHereAsksForTheList(t *testing.T) {
	env, tr := setupSameSave(t)
	write(t, env.localDir, "mine.dat", "made here")
	before := env.transport.pullTriggers
	if res, err := env.engine.SyncWithPeer(context.Background(), "game1", env.peer); err != nil || res.Status == "in_sync" {
		t.Fatalf("sync = %+v, %v", res, err)
	}
	if env.transport.pullTriggers == before {
		t.Error("the peer was not told to take the change made here")
	}
	if tr.unchanged != 1 || tr.full != 2 {
		t.Errorf("%d lists and %d left out, want 2 and 1", tr.full, tr.unchanged)
	}
	if len(env.transport.deletedOnPeer) > 0 {
		t.Errorf("deleted on the peer: %v", env.transport.deletedOnPeer)
	}
}

// Everything but the list is still read: here, that the peer went to another
// branch, with the same save in it.
func TestUnchanged_TheRestOfTheAnswerCounts(t *testing.T) {
	env, tr := setupSameSave(t)
	env.transport.remoteBranch = "speedrun"
	if _, err := env.engine.SyncWithPeer(context.Background(), "game1", env.peer); err != nil {
		t.Fatal(err)
	}
	if tr.unchanged != 1 {
		t.Fatalf("the list was left out %d times, want 1", tr.unchanged)
	}
	g, err := env.store.GetGame("game1")
	if err != nil {
		t.Fatal(err)
	}
	if g.ActiveBranch != "speedrun" {
		t.Errorf("still on branch %q", g.ActiveBranch)
	}
	if got := readSave(t, env.localDir, "save.dat"); got != "same" {
		t.Errorf("save.dat = %q after following", got)
	}
}

// A launcher file that is another one on each device is no part of the save,
// but it is of the list: that is then sent, as before.
func TestUnchanged_NotWithADifferentLauncherFile(t *testing.T) {
	env := setupEngine(t)
	tr := &ifHashTransport{fakeTransport: env.transport}
	env.engine.Transport = tr
	for dir, content := range map[string]string{env.localDir: "here", env.remoteDir: "there"} {
		write(t, dir, "save.dat", "same")
		write(t, dir, "remotecache.vdf", content)
	}
	syncIs(t, env, "in_sync")
	syncIs(t, env, "in_sync")
	if tr.full != 2 || tr.unchanged != 0 {
		t.Errorf("%d lists and %d left out, want 2 and 0", tr.full, tr.unchanged)
	}
}

// A device that predates the question sends its list; it is used, and not
// asked for a second time.
func TestUnchanged_AnOldPeersListIsNotFetchedTwice(t *testing.T) {
	env := setupEngine(t) // the plain fake takes no notice of IfHash
	write(t, env.localDir, "save.dat", "same")
	write(t, env.remoteDir, "save.dat", "same")
	syncIs(t, env, "in_sync")
	before := env.transport.manifestCalls
	syncIs(t, env, "in_sync")
	if got := env.transport.manifestCalls - before; got != 1 {
		t.Errorf("%d requests for one sync, want 1", got)
	}
}

// unasked leaves the list out whatever it was asked.
type unasked struct{ *fakeTransport }

func (t unasked) FetchManifest(context.Context, Peer, string, ManifestQuery) (ManifestResponse, error) {
	return ManifestResponse{ActiveBranch: "main", Unchanged: true}, nil
}

// An empty list nobody asked for must not read as every file deleted.
func TestUnchanged_NotAskedForIsRefused(t *testing.T) {
	env, _ := setupSameSave(t)
	write(t, env.localDir, "save.dat", "played on") // so its list is asked for
	env.engine.Transport = unasked{env.transport}
	if res, err := env.engine.SyncWithPeer(context.Background(), "game1", env.peer); err == nil {
		t.Errorf("sync = %+v, want an error", res)
	}
	if got := readSave(t, env.localDir, "save.dat"); got != "played on" {
		t.Errorf("save.dat = %q", got)
	}
}
