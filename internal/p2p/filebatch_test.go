package p2p

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strconv"
	"testing"
	"time"

	"github.com/opensave/opensave/internal/e2ee"
	"github.com/opensave/opensave/internal/p2p/syncengine"
	"github.com/opensave/opensave/internal/store"
)

// Many files are served in one answer. One that cannot be is said so in its
// own entry, and nothing outside the save folder is served.
func TestFileBatch(t *testing.T) {
	c := newCVEFixture(t)
	root := t.TempDir()
	save, outside := filepath.Join(root, "save"), filepath.Join(root, "outside")
	for _, d := range []string{save, outside} {
		if err := os.MkdirAll(d, 0o777); err != nil {
			t.Fatal(err)
		}
	}
	put := func(path, content string) {
		t.Helper()
		if err := os.WriteFile(path, []byte(content), 0o666); err != nil {
			t.Fatal(err)
		}
	}
	put(filepath.Join(outside, "secret.txt"), "secret")
	makeDirLink(t, filepath.Join(save, "link"), outside)
	const small = 300
	for i := range small {
		put(filepath.Join(save, fmt.Sprintf("%d.bin", i)), fmt.Sprint("chunk ", i))
	}
	if err := c.store.CreateGame(store.Game{ID: "g", Name: "G", SavePath: save, ActiveBranch: "main", AutoSync: true}); err != nil {
		t.Fatal(err)
	}
	local, err := c.store.GetSettings()
	if err != nil {
		t.Fatal(err)
	}
	asked := 0
	ask := func(files ...syncengine.FileBlocksRequest) (int, []syncengine.FileBlocks) {
		t.Helper()
		body, _ := json.Marshal(map[string]any{"files": files})
		req := c.lanRequest(t, http.MethodPost, "/api/p2p/files/g", body)
		// A number of its own each time, or the second is refused as a replay.
		asked++
		nonce, at := fmt.Sprint("batch-", asked), time.Now().UnixMilli()
		req.Header.Set(lanAuthNonceHeader, nonce)
		req.Header.Set(lanAuthTimeHeader, strconv.FormatInt(at, 10))
		req.Header.Set(lanAuthHeader, e2ee.RequestMAC(c.authKey, c.peer.ID, local.NodeID, req.URL.RequestURI(), http.MethodPost, body, nonce, at))
		req.RemoteAddr = "192.0.2.10:40000"
		rec := httptest.NewRecorder()
		c.router.ServeHTTP(rec, req)
		var got struct{ Files []syncengine.FileBlocks }
		if rec.Code == http.StatusOK {
			if err := json.Unmarshal(rec.Body.Bytes(), &got); err != nil {
				t.Fatal(err)
			}
		}
		return rec.Code, got.Files
	}
	one := func(path string) syncengine.FileBlocksRequest {
		return syncengine.FileBlocksRequest{RelPath: path, BlockIndices: []int{0}, BlockSize: 64 << 10}
	}

	// 300 small files claim more than the limit by block size, and hold little.
	var all []syncengine.FileBlocksRequest
	for i := range small {
		all = append(all, one(fmt.Sprintf("%d.bin", i)))
	}
	code, got := ask(all...)
	if code != http.StatusOK || len(got) != small {
		t.Fatalf("%d files: HTTP %d with %d", small, code, len(got))
	}
	for i, f := range got {
		blocks, err := decodeBlocks(f.Blocks)
		if want := fmt.Sprint("chunk ", i); err != nil || f.Error != "" || len(blocks) != 1 || string(blocks[0].Data) != want {
			t.Fatalf("file %d came back as %+v (%v), want %q", i, f, err, want)
		}
	}

	code, got = ask(one("0.bin"), one("not there.bin"), one("../outside/secret.txt"), one("link/secret.txt"))
	if code != http.StatusOK || len(got) != 4 || got[0].Error != "" {
		t.Fatalf("HTTP %d, %+v; want the first file and three refusals", code, got)
	}
	for _, f := range got[1:] {
		if f.Error == "" || len(f.Blocks) != 0 {
			t.Errorf("%s was served: %+v", f.RelPath, f)
		}
	}

	again := one("0.bin")
	again.BlockIndices = make([]int, 1000) // the first block, over and over
	if code, _ := ask(again); code != http.StatusBadRequest {
		t.Errorf("one block asked for 1000 times: HTTP %d, want it refused", code)
	}
	if code, _ := ask(make([]syncengine.FileBlocksRequest, fileBatchMaxFiles+1)...); code != http.StatusBadRequest {
		t.Errorf("too many files: HTTP %d, want it refused", code)
	}
}
