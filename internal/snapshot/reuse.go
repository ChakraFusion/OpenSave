package snapshot

import (
	"archive/zip"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"

	"github.com/opensave/opensave/internal/delta"
	"github.com/opensave/opensave/internal/store"
)

// Snapshots that re-pack only what changed.
//
// Every snapshot is a complete zip, restorable on its own — that stays. What
// changes is how it is written: a file whose content is exactly what the
// previous snapshot of the same branch holds is copied into the new archive
// as its already-compressed entry (zip.Writer.Copy), not read and deflated
// again. Only new and changed files are compressed.
//
// For a save of a quarter-million small files (Project Zomboid map chunks)
// where a play session touches a few hundred, that turns a snapshot from a
// minute of reading and deflating 0.76GB into writing mostly copied bytes.
//
// Content is identified by SHA-256 — the hash each snapshot already records
// per file (store.SnapshotFiles) and the one the manifest's hash cache holds,
// so an unchanged file is recognised without being read. Size is checked as
// well, cheaply, before the hash is asked for.
type reuseSource struct {
	zr     *zip.ReadCloser
	files  map[string]*zip.File // entry name -> previous entry
	hashes map[string]string    // entry name -> sha256 recorded for it
	reused int                  // entries copied, for tests
}

// lastReused is how many entries the most recent snapshot copied from its
// predecessor. Tests read it; nothing else does.
var lastReused atomic.Int64

// openReuseSource prepares the newest snapshot of a branch for reuse. Any
// problem — no snapshot, no recorded file list (an older snapshot, or a
// mirror), a zip that does not open — means no reuse, never a failed snapshot.
func (m *Manager) openReuseSource(gameID, branch string) *reuseSource {
	prev, err := m.LatestSnapshot(gameID, branch)
	if err != nil || prev.ZipPath == "" {
		return nil
	}
	recorded, err := m.Store.SnapshotFiles(prev.ID)
	if err != nil || len(recorded) == 0 {
		return nil
	}
	zr, err := zip.OpenReader(prev.ZipPath)
	if err != nil {
		return nil
	}
	r := &reuseSource{
		zr:     zr,
		files:  make(map[string]*zip.File, len(zr.File)),
		hashes: make(map[string]string, len(recorded)),
	}
	for _, f := range zr.File {
		r.files[f.Name] = f
	}
	for _, c := range recorded {
		name := c.Path
		if c.Root != "" {
			name = RootPrefix + c.Root + "/" + c.Path
		}
		r.hashes[name] = c.Hash
	}
	return r
}

func (r *reuseSource) Close() {
	if r == nil {
		lastReused.Store(0)
		return
	}
	lastReused.Store(int64(r.reused))
	if r.zr != nil {
		r.zr.Close()
	}
}

// addFileEntry adds filePath under entryName, copying the previous
// snapshot's entry when the content is the same, and archiving it afresh
// otherwise. Returns the file's sha256 either way. A nil receiver archives
// afresh, as every snapshot did before.
func (r *reuseSource) addFileEntry(w *zip.Writer, filePath, entryName string, info os.FileInfo) (string, error) {
	if r != nil {
		if hash, ok := r.reusable(filePath, entryName, info); ok {
			if err := w.Copy(r.files[entryName]); err != nil {
				return "", err
			}
			r.reused++
			return hash, nil
		}
	}
	return addFileEntry(w, filePath, entryName)
}

// reusable reports whether the previous snapshot holds exactly this file's
// current content under the same name.
func (r *reuseSource) reusable(filePath, entryName string, info os.FileInfo) (string, bool) {
	prevHash, ok := r.hashes[entryName]
	prev := r.files[entryName]
	if !ok || prev == nil || prev.Mode().IsDir() {
		return "", false
	}
	if info == nil {
		var err error
		if info, err = os.Stat(filePath); err != nil {
			return "", false
		}
	}
	if uint64(info.Size()) != prev.UncompressedSize64 {
		return "", false
	}
	// From the hash cache when the file is unchanged since it was last
	// hashed, which after the watcher's manifest build it nearly always is.
	entry, err := delta.FileEntryForInfo(filePath, info)
	if err != nil || entry.Hash != prevHash {
		return "", false
	}
	return prevHash, true
}

// ArchiveSaveTo archives a game's save — every location — into zipPath the way
// a snapshot here is archived: files unchanged since the branch's newest
// snapshot are copied from it rather than compressed again, and what it holds
// is returned for recording. For the snapshot recorded under the other
// device's id after a pull (syncengine recordMirrorSnapshot), which compressed
// the whole save from scratch: a quarter-million-file save sat at "100%" for
// minutes after its download had finished.
func (m *Manager) ArchiveSaveTo(gameID, branch, zipPath string) (skipped []string, captured []store.CapturedFile, err error) {
	m.inFlight.Add()
	defer m.inFlight.Done()
	game, err := m.Store.GetGame(gameID)
	if err != nil {
		return nil, nil, err
	}
	extra, rootsErr := m.Store.GameRootPaths(gameID)
	if rootsErr != nil {
		extra = nil
	}
	reuse := m.openReuseSource(gameID, branch)
	defer reuse.Close()
	return zipRootsCapturing(game.SavePath, extra, zipPath, reuse)
}

// HoldsCurrentSave reports whether a snapshot of the branch — its newest, or
// the one taken last — holds exactly the save as it is on disk now, every
// location, and which one does. By what the snapshots recorded of their files
// against the files themselves, whose hashes come from the hash cache; what
// cannot be read, or was not recorded, is not held.
func (m *Manager) HoldsCurrentSave(gameID, branch string) (snapshotID string, ok bool) {
	var candidates []store.Snapshot
	if s, err := m.LatestSnapshot(gameID, branch); err == nil {
		candidates = append(candidates, s)
	}
	if s, err := m.Store.LastTakenSnapshot(gameID, branch); err == nil && (len(candidates) == 0 || s.ID != candidates[0].ID) {
		candidates = append(candidates, s)
	}
	var now map[store.CapturedFile]bool
	for _, s := range candidates {
		if s.Problem != "" || !ArchiveExists(s.ZipPath) {
			continue
		}
		recorded, err := m.Store.SnapshotFiles(s.ID)
		if err != nil || len(recorded) == 0 {
			continue
		}
		if now == nil {
			if now, err = m.currentFiles(gameID); err != nil {
				return "", false
			}
		}
		if len(recorded) != len(now) {
			continue
		}
		same := true
		for _, f := range recorded {
			if !now[f] {
				same = false
				break
			}
		}
		if same {
			return s.ID, true
		}
	}
	return "", false
}

// currentFiles is what a snapshot taken now would record (archiveInto), read
// and hashed but not archived. Anything it could not read is an error.
func (m *Manager) currentFiles(gameID string) (map[store.CapturedFile]bool, error) {
	game, err := m.Store.GetGame(gameID)
	if err != nil {
		return nil, err
	}
	roots, err := m.Store.GameRootPaths(gameID)
	if err != nil {
		return nil, err
	}
	files := map[store.CapturedFile]bool{}
	add := func(root, folder string) error {
		info, err := os.Stat(folder)
		if err != nil {
			return err
		}
		if !info.IsDir() {
			entry, err := delta.FileEntryForInfo(folder, info)
			if err != nil {
				return err
			}
			files[store.CapturedFile{Root: root, Path: filepath.Base(folder), Hash: entry.Hash}] = true
			return nil
		}
		folder = delta.RealRoot(folder)
		return filepath.WalkDir(folder, func(path string, d fs.DirEntry, walkErr error) error {
			if walkErr != nil {
				return walkErr
			}
			if d.IsDir() || strings.HasSuffix(path, delta.TmpSuffix) {
				return nil
			}
			rel, err := filepath.Rel(folder, path)
			if err != nil {
				return err
			}
			info, err := d.Info()
			if err != nil {
				return err
			}
			entry, err := delta.FileEntryForInfo(path, info)
			if err != nil {
				return err
			}
			files[store.CapturedFile{Root: root, Path: filepath.ToSlash(rel), Hash: entry.Hash}] = true
			return nil
		})
	}
	if err := add("", game.SavePath); err != nil {
		return nil, err
	}
	for name, folder := range roots {
		if strings.TrimSpace(folder) == "" {
			continue
		}
		if err := add(name, folder); err != nil {
			return nil, err
		}
	}
	return files, nil
}
