package daemon

import (
	"fmt"
	"path/filepath"
	"strings"

	"github.com/opensave/opensave/internal/delta"
	"github.com/opensave/opensave/internal/ignore"
	"github.com/opensave/opensave/internal/presets"
	"github.com/opensave/opensave/internal/store"
)

// Giving back what turns out to be a save.
//
// As long as a file is left out as a game's settings, how it behaves is
// watched: in this device's automatic snapshots, and in what every other
// device sends (observeSettings). A settings file is changed now and then; a
// save changes with the sessions played. One that changes along with the rest
// of the save in most of them is a save after all: it syncs again, for good,
// whatever named it, and the log says which and why.

const observeMinMoved = 3 // changes along with the save before a file is given back

// exclusionsChanged carries a game's recorded hashes over to its exclusion
// list as it is now (adoptExclusionView), after detection changed it.
func (d *Daemon) exclusionsChanged(game store.Game) {
	d.forgetVerdicts(game.ID)
	if fresh, err := d.Store.GetGame(game.ID); err == nil {
		game = fresh
	}
	d.adoptExclusionView([]store.Game{game})
}

// observeSettings is told what a device holds of a game — another device's
// manifest as it arrives, or this device's own at an automatic snapshot — and
// keeps count, for every file left out as this game's settings, of how often
// it changed when the rest of the save did. peerID is "" for this device.
func (d *Daemon) observeSettings(game store.Game, peerID string, m delta.Manifest) {
	if game.SyncDeviceSettings {
		return
	}
	settings := d.deviceSettingsFor(game)
	if len(settings) == 0 {
		return
	}
	asSettings := ignore.Parse(strings.Join(settings, "\n"))
	var watched []string
	rest := delta.Manifest{Files: map[string]delta.FileEntry{}}
	for p, f := range m.Files {
		if asSettings.Match(p) {
			watched = append(watched, p)
		} else {
			rest.Files[p] = f
		}
	}
	if len(watched) == 0 {
		return
	}
	user := ignore.Parse(game.SyncIgnore)
	for p := range rest.Files {
		if delta.NeverSynced(p) || (!user.Empty() && user.Match(p)) {
			delete(rest.Files, p)
		}
	}
	restHash := rest.ManifestHash()

	// The rest of the save, as last seen from this device.
	r := d.Store.GetSettingsObservation(game.ID, peerID, "")
	saveMoved := r.LastHash != "" && r.LastHash != restHash
	first := r.LastHash == ""
	r.LastHash = restHash
	_ = d.Store.SaveSettingsObservation(r)

	var given []string
	for _, p := range watched {
		o := d.Store.GetSettingsObservation(game.ID, peerID, p)
		h := m.Files[p].Hash
		if saveMoved && o.LastHash != "" {
			if o.LastHash != h {
				o.Moved++
			} else {
				o.Still++
			}
		}
		o.LastHash = h
		_ = d.Store.SaveSettingsObservation(o)
		if first || !saveMoved {
			continue
		}
		moved, still := 0, 0
		if all, err := d.Store.SettingsObservations(game.ID, p); err == nil {
			for _, x := range all {
				moved += x.Moved
				still += x.Still
			}
		}
		if moved >= observeMinMoved && moved > still {
			why := presets.SettingsReason{Code: presets.ReasonChanges, N: moved, Of: moved + still}
			if d.Store.SetSettingsFile(store.SettingsFile{GameID: game.ID, Path: p, Verdict: store.VerdictSave, Reason: why.Encode()}) == nil {
				given = append(given, p+" ("+why.Text()+")")
			}
		}
	}
	if len(given) > 0 {
		d.exclusionsChanged(game)
		d.Log.Log("warn", fmt.Sprintf("%q: %s changed along with the save, so %s part of the save after all — syncing again.",
			game.Name, strings.Join(given, ", "), itThey(len(given))))
	}
}

// observeLocalSettings is observeSettings for this device's own save, at an
// automatic snapshot.
func (d *Daemon) observeLocalSettings(gameID string) {
	game, err := d.Store.GetGame(gameID)
	if err != nil {
		return
	}
	m, err := delta.BuildManifest(filepath.Clean(game.SavePath))
	if err != nil {
		return
	}
	d.observeSettings(game, "", m)
}

func itThey(n int) string {
	if n == 1 {
		return "it is"
	}
	return "they are"
}
