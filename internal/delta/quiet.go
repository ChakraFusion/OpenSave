package delta

import (
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"
)

// What a save hashed to, kept while its folder is watched and nothing in it
// has changed.
//
// Two devices that agree about a game ask each other so again every minute,
// and each question walked the whole save on both of them, several times: to
// see whether it was emptied, to take its hash, to confirm the answer. With
// the file hashes cached (hashcache.go) a walk reads no file, but for a save
// of a quarter of a million files it is still two seconds of CPU and 260 MB
// allocated, and an app with nothing to do kept a whole core busy with them.
//
// The filesystem already says when a watched folder changes. So a hash taken
// of one is good until it does.
//
// What makes that safe:
//
//   - only a folder under watch has one, and only while its watch is whole
//     (WatchBegan's healthy): with events lost, or a subfolder not yet
//     watched, nothing is answered from here;
//   - anything the filesystem reports ends it at once (Disturbed), before the
//     watcher has decided what the event was; so does every write OpenSave
//     makes itself, through InvalidateRoot and InvalidateFiles;
//   - a walk during which something changed is not kept (quietMark);
//   - it is not believed for long, since a filesystem that reports nothing
//     looks the same as one where nothing happens (quietFor);
//   - it only ever says "as it was". Whatever is to be copied, deleted or
//     compared file by file is decided from a manifest built for it.
type quietSave struct {
	watches int
	healthy func() bool
	// gen counts what has happened to the folder; a hash belongs to one.
	gen uint64

	hash  string
	files int
	kept  bool
	until time.Time
}

var quiet = struct {
	sync.Mutex
	saves map[string]*quietSave
}{saves: map[string]*quietSave{}}

// How long a hash is believed: quietShare times what the walk took, so that
// the walks a quiet save still costs stay a fixed small share of the time
// (a third of a percent) whatever its size. A small save is looked at again
// about as often as it always was.
const (
	quietShare = 300
	quietMin   = time.Minute
	quietMax   = 15 * time.Minute
)

func quietFor(walk time.Duration) time.Duration {
	return min(max(walk*quietShare, quietMin), quietMax)
}

func quietKey(root string) string { return cacheKeyFor(root) }

// WatchBegan records that root is under watch. healthy reports whether the
// watch sees everything at the moment; it is called often and must not block.
func WatchBegan(root string, healthy func() bool) {
	quiet.Lock()
	defer quiet.Unlock()
	key := quietKey(root)
	s := quiet.saves[key]
	if s == nil {
		s = &quietSave{}
		quiet.saves[key] = s
	}
	s.watches++
	s.healthy = healthy
	s.gen++
	s.kept = false
}

// WatchEnded undoes one WatchBegan.
func WatchEnded(root string) {
	quiet.Lock()
	defer quiet.Unlock()
	key := quietKey(root)
	s := quiet.saves[key]
	if s == nil {
		return
	}
	s.gen++
	s.kept = false
	if s.watches--; s.watches <= 0 {
		delete(quiet.saves, key)
	}
}

// Disturbed records that something in root changed, or may have.
func Disturbed(root string) {
	quiet.Lock()
	defer quiet.Unlock()
	if s := quiet.saves[quietKey(root)]; s != nil {
		s.gen++
		s.kept = false
	}
}

// disturbedUnder is Disturbed for every watched save that holds path or lies
// inside it: what was written is named by whoever wrote it, not always by the
// folder that is watched.
func disturbedUnder(path string) {
	key := quietKey(path)
	sep := string(filepath.Separator)
	quiet.Lock()
	defer quiet.Unlock()
	for k, s := range quiet.saves {
		if k == key || strings.HasPrefix(k, key+sep) || strings.HasPrefix(key, k+sep) {
			s.gen++
			s.kept = false
		}
	}
}

// quietMark is the state of a save's folder just before a walk of it.
type quietMark struct {
	key   string
	gen   uint64
	began time.Time
	ok    bool
}

// markQuiet is taken before the walk whose result is to be kept.
func markQuiet(root string) quietMark {
	quiet.Lock()
	defer quiet.Unlock()
	key := quietKey(root)
	s := quiet.saves[key]
	if s == nil || s.healthy == nil || !s.healthy() {
		return quietMark{}
	}
	return quietMark{key: key, gen: s.gen, began: time.Now(), ok: true}
}

// keep records what the walk found. Nothing is kept if the folder changed since
// the mark.
func (m quietMark) keep(hash string, files int) {
	if !m.ok {
		return
	}
	quiet.Lock()
	defer quiet.Unlock()
	s := quiet.saves[m.key]
	if s == nil || s.gen != m.gen || !s.healthy() {
		return
	}
	now := time.Now()
	s.hash, s.files, s.kept = hash, files, true
	s.until = now.Add(quietFor(now.Sub(m.began)))
}

// CurrentHash is the ManifestHash of root as it stands, and how many save files
// it holds (NeverSynced ones not counted): known without a walk while the folder
// is watched and nothing in it has changed, and from a manifest otherwise.
func CurrentHash(root string) (hash string, files int, err error) {
	if hash, files, ok := quietHash(root); ok {
		return hash, files, nil
	}
	mark := markQuiet(root)
	m, err := BuildManifest(root)
	if err != nil {
		return "", 0, err
	}
	for p := range m.Files {
		if !NeverSynced(p) {
			files++
		}
	}
	hash = m.ManifestHash()
	mark.keep(hash, files)
	return hash, files, nil
}

// quietHash is CurrentHash where no walk is needed.
func quietHash(root string) (hash string, files int, ok bool) {
	// A folder that went as a whole, or the drive it was on, may take its watch
	// with it without a word.
	if _, err := os.Stat(root); err != nil {
		return "", 0, false
	}
	quiet.Lock()
	defer quiet.Unlock()
	s := quiet.saves[quietKey(root)]
	if s == nil || !s.kept || !time.Now().Before(s.until) || !s.healthy() {
		return "", 0, false
	}
	return s.hash, s.files, true
}
