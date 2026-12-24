package snapshot

import (
	"os"
	"path/filepath"
	"testing"
)

// HoldsCurrentSave says yes only for exactly the save on disk, in every
// location, and only while the archive is there.
func TestHoldsCurrentSave(t *testing.T) {
	env := setup(t)
	extra := filepath.Join(t.TempDir(), "settings")
	if err := os.MkdirAll(extra, 0o777); err != nil {
		t.Fatal(err)
	}
	if err := env.store.AddGameRoot("game1", "config", extra); err != nil {
		t.Fatal(err)
	}
	writeSave(t, env.saveDir, "slot1.sav", "one")
	writeSave(t, env.saveDir, "slot2.sav", "two")
	writeSave(t, extra, "video.ini", "1080p")

	check := func(want bool, when string) {
		t.Helper()
		if id, held := env.mgr.HoldsCurrentSave("game1", "main"); held != want {
			t.Errorf("%s: held = %v (%s), want %v", when, held, id, want)
		}
	}
	check(false, "with no snapshot")
	snap, err := env.mgr.Create("game1", "", true)
	if err != nil {
		t.Fatal(err)
	}
	check(true, "right after a snapshot")
	writeSave(t, extra, "video.ini", "1440p")
	check(false, "with a file of the other location changed")
	writeSave(t, extra, "video.ini", "1080p")
	check(true, "with it changed back")
	writeSave(t, env.saveDir, "slot3.sav", "three")
	check(false, "with a file more")
	os.Remove(filepath.Join(env.saveDir, "slot3.sav"))
	os.Remove(filepath.Join(env.saveDir, "slot2.sav"))
	check(false, "with a file less")
	writeSave(t, env.saveDir, "slot2.sav", "two")
	check(true, "with everything back")
	if err := os.Remove(snap.ZipPath); err != nil {
		t.Fatal(err)
	}
	check(false, "with the archive gone")
}
