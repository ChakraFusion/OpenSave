package p2p

import (
	"context"
	"path/filepath"
	"testing"
	"time"

	"github.com/opensave/opensave/internal/delta"
	"github.com/opensave/opensave/internal/p2p/syncengine"
	"github.com/opensave/opensave/internal/snapshot"
	"github.com/opensave/opensave/internal/store"
)

// quickPeers have nothing of the save yet, and report on a pull the moment
// they are asked for one.
type quickPeers struct {
	report func(peer syncengine.Peer)
	asked  []string
}

func (q *quickPeers) FetchManifest(context.Context, syncengine.Peer, string, syncengine.ManifestQuery) (syncengine.ManifestResponse, error) {
	return syncengine.ManifestResponse{Manifest: delta.Manifest{Files: map[string]delta.FileEntry{}}}, nil
}
func (q *quickPeers) FetchBlocks(context.Context, syncengine.Peer, syncengine.FileRef, []int, int) ([]syncengine.BlockData, error) {
	return nil, nil
}
func (q *quickPeers) DeleteRemote(context.Context, syncengine.Peer, syncengine.FileRef) error {
	return nil
}
func (q *quickPeers) TriggerPeerPull(peer syncengine.Peer, _ string) {
	q.asked = append(q.asked, peer.ID)
	q.report(peer)
}
func (q *quickPeers) ReportSyncEvent(syncengine.Peer, string, string, map[string]any) {}

// A close device's report ends the wait before the slower ones, however the
// pull ended, over the relay too, and also when it comes before the sync has
// begun to wait.
func TestClosestFirst_AReportEndsTheWait(t *testing.T) {
	for _, event := range []string{"sync-complete", "sync-error"} {
		t.Run(event, func(t *testing.T) {
			refreshInLine(t, false)
			e, s := newMatchTestEngine(t)
			dir := filepath.Join(t.TempDir(), "save")
			writeFile(t, filepath.Join(dir, "slot1.sav"), "one")
			if err := s.CreateGame(store.Game{ID: "g", Name: "G", SavePath: dir, ActiveBranch: "main", AutoSync: true, MaxSnapshots: 5}); err != nil {
				t.Fatal(err)
			}
			w := &WanClient{engine: e}
			// Two devices that sign their reports, as a real one does.
			devices := map[string]*WanClient{}
			pair := func(name, address string) syncengine.Peer {
				pe, ps := newMatchTestEngine(t)
				dev := &WanClient{engine: pe}
				p := syncengine.Peer{ID: dev.localPeerID(), Name: name, Address: address, Port: 1}
				devices[p.ID] = dev
				if err := s.UpsertPeer(store.Peer{ID: p.ID, Name: name, Address: address, Port: 1, Status: "online"}); err != nil {
					t.Fatal(err)
				}
				if err := ps.UpsertPeer(store.Peer{ID: w.localPeerID(), Name: "Here", Address: "relay", Status: "online"}); err != nil {
					t.Fatal(err)
				}
				pinKey(t, ps, w.localPeerID(), s)
				pinKey(t, s, p.ID, ps)
				return p
			}
			home, vpn := pair("Home", "192.168.178.20"), pair("VPN", "100.99.121.82")
			q := &quickPeers{report: func(p syncengine.Peer) {
				w.handleMessage(context.Background(), devices[p.ID].buildSyncEvent(w.localPeerID(), "g", event, []byte(`{}`)))
			}}
			e.Sync = syncengine.New(s, snapshot.New(s), q)
			start := time.Now()
			ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
			defer cancel()
			if _, err := e.Sync.SyncGame(ctx, "g", []syncengine.Peer{vpn, home}); err != nil {
				t.Fatal(err)
			}
			if len(q.asked) != 2 || q.asked[0] != home.ID {
				t.Fatalf("asked %v to take the save, want home and then vpn", q.asked)
			}
			if took := time.Since(start); took > 10*time.Second {
				t.Errorf("the sync waited %s for a device that had already reported", took.Round(time.Second))
			}
		})
	}
}
