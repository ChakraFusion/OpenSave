package p2p

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"testing"

	"github.com/go-chi/chi/v5"

	"github.com/opensave/opensave/internal/delta"
	"github.com/opensave/opensave/internal/p2p/syncengine"
	"github.com/opensave/opensave/internal/store"
)

// Asked with what its save hashes to, a device answers without the list of
// files, and with it once the save is another one, on both ways alike.
func TestManifest_TheListIsLeftOutWhereItIsKnown(t *testing.T) {
	for name, ask := range map[string]func(e *Engine, hash string) []byte{
		"on the network": func(e *Engine, hash string) []byte {
			w := httptest.NewRecorder()
			r := chi.NewRouter()
			r.Get("/m/{gameId}", e.handleManifest)
			r.ServeHTTP(w, httptest.NewRequest(http.MethodGet, "/m/elden-ring?name=Elden+Ring&ifHash="+hash, nil))
			return w.Body.Bytes()
		},
		"over the relay": func(e *Engine, hash string) []byte {
			body, _ := json.Marshal(manifestRequestBody{Name: "Elden Ring", IfHash: hash})
			_, answer := (&WanClient{engine: e}).serveManifest("/m/elden-ring", body, "peer")
			b, _ := json.Marshal(answer)
			return b
		},
	} {
		t.Run(name, func(t *testing.T) {
			old, s := newMatchTestEngine(t)
			e := New(s, old.Snapshots, func(string, string) {})
			save := t.TempDir()
			if err := s.CreateGame(store.Game{ID: "elden-ring", Name: "Elden Ring", SavePath: save, ActiveBranch: "main"}); err != nil {
				t.Fatal(err)
			}
			writeFile(t, filepath.Join(save, "slot1.sav"), "one")
			m, err := delta.BuildManifest(save)
			if err != nil {
				t.Fatal(err)
			}
			answer := func(hash string) (resp syncengine.ManifestResponse) {
				t.Helper()
				if err := json.Unmarshal(ask(e, hash), &resp); err != nil {
					t.Fatal(err)
				}
				if resp.ActiveBranch != "main" {
					t.Errorf("branch = %q, want it said either way", resp.ActiveBranch)
				}
				return resp
			}
			if r := answer(""); r.Unchanged || len(r.Manifest.Files) != 1 {
				t.Errorf("not asked: unchanged %v, %d files", r.Unchanged, len(r.Manifest.Files))
			}
			if r := answer(m.ManifestHash()); !r.Unchanged || len(r.Manifest.Files) != 0 {
				t.Errorf("same save: unchanged %v, %d files", r.Unchanged, len(r.Manifest.Files))
			}
			writeFile(t, filepath.Join(save, "slot2.sav"), "two")
			if r := answer(m.ManifestHash()); r.Unchanged || len(r.Manifest.Files) != 2 {
				t.Errorf("another save: unchanged %v, %d files", r.Unchanged, len(r.Manifest.Files))
			}
		})
	}
}
