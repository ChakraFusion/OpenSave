package delta

import (
	"crypto/sha256"
	"encoding/hex"
	"os"
	"path/filepath"
	"runtime"
	"sort"
	"strings"
	"sync"
	"time"
	"unique"
)

// A cache of file hashes, so building a manifest does not re-read bytes that
// have not changed.
//
// Why this exists: BuildManifest hashes every file it walks, and it is called
// on a timer whether or not anything changed — answering a peer's ping (at
// most once per 20s per game), the 60s reconcile backstop, and every incoming
// manifest request. On an idle machine with a paired peer that meant reading
// every byte of every save, forever. Reported as constant disk activity and
// several hundred megabytes of resident memory on a machine doing nothing:
// the reads were invisible because they happen BEFORE the comparison that
// finds nothing to do, so the app correctly reported "no syncs" while
// saturating a hard drive.
//
// The memory was not a leak either. Every pass allocated a fresh []Block for
// every file and dropped it moments later; that churn keeps Go's heap target
// high and the runtime returns pages to the OS lazily. Caching turns a
// repeated allocation into a resident one, which is both smaller and steady.
//
// What makes it safe is what it refuses to assume. An entry is only reused
// when size and modification time both match to the nanosecond, and callers
// that write into a save folder drop the whole folder from the cache rather
// than reasoning about which files they touched. See InvalidateRoot.

// cacheStamp is the observed identity of a file. Both fields must match for a
// cached hash to be reused.
//
// Nanoseconds, not seconds: a game writing a save twice inside one second is
// ordinary, and a second-resolution stamp would call the second write a cache
// hit and hand back the first write's hash.
type cacheStamp struct {
	size    int64
	mtimeNs int64
}

// mtimeMs is the time as a FileEntry has it.
func (st cacheStamp) mtimeMs() Milli { return Milli(time.Unix(0, st.mtimeNs).UnixMilli()) }

// cacheEntry is a hashed file as it is kept: most of a large save is files of
// one block, whose entry is their size, their time and one hash. As FileEntry
// holds it — the hash in hex, a list of one block — that was 400 bytes a file,
// 95 MB for a save of 238,000. file gives the FileEntry back.
type cacheEntry struct {
	stamp cacheStamp
	// hash is all there is to add for a file of one block. Any other is in
	// whole, as it was handed in.
	hash  [sha256.Size]byte
	whole *FileEntry
	// cost is the approximate bytes this entry holds, used to bound the
	// cache. Dominated by the block list.
	cost int
	// storedAt drives the periodic forced re-read. See cacheMaxAge.
	storedAt moment
	// usedAt drives eviction when the cache is over budget.
	usedAt moment
}

// moment is a time.Time in a third of the room, to the nanosecond.
type moment int64

func momentOf(t time.Time) moment {
	if t.IsZero() {
		return 0
	}
	return moment(t.UnixNano())
}

func (m moment) time() time.Time { return time.Unix(0, int64(m)) }

func newCacheEntry(stamp cacheStamp, f FileEntry, storedAt, usedAt time.Time) cacheEntry {
	e := cacheEntry{stamp: stamp, cost: entryCost(f), storedAt: momentOf(storedAt), usedAt: momentOf(usedAt)}
	oneBlock := len(f.Blocks) == 1 && f.Blocks[0] == Block{Hash: f.Hash, Length: int(f.Size)} &&
		f.Size == stamp.size && f.MtimeMs == stamp.mtimeMs() && f.BlockSize == BlockSizeFor(f.Size) && len(f.Hash) == hex.EncodedLen(len(e.hash))
	if oneBlock {
		if _, err := hex.Decode(e.hash[:], []byte(f.Hash)); err == nil {
			return e
		}
	}
	e.whole = &f
	return e
}

// file is the entry as HashFile gave it.
func (e cacheEntry) file() FileEntry {
	if e.whole != nil {
		return *e.whole
	}
	hash := hex.EncodeToString(e.hash[:])
	return FileEntry{
		Size:      e.stamp.size,
		Hash:      hash,
		Blocks:    []Block{{Hash: hash, Length: int(e.stamp.size)}},
		BlockSize: BlockSizeFor(e.stamp.size),
		MtimeMs:   e.stamp.mtimeMs(),
	}
}

// cacheMaxBytes bounds what the cache holds.
//
// Generous enough that an ordinary save library fits entirely — the whole
// point is to stop re-reading it — and far below the footprint this replaces.
// A library too big for the budget still benefits: the hottest files stay
// cached and the rest are re-read as before, which is strictly no worse than
// the old behaviour.
const (
	// cacheMinBytes is the floor, and the value a small library gets.
	//
	// A budget, not an allocation: the cache only ever holds entries for
	// files that exist, so a small library never comes near it. It has to
	// cover the rare library with one enormous save, though — a game that
	// writes every map chunk as its own file (Project Zomboid: ~240k files,
	// ~53MB by entryCost) filled a 64MB budget on its own, and the cache then
	// evicted and re-read that save on every pass, which is the churn it
	// exists to prevent.
	cacheMinBytes = 256 << 20
	// cacheMaxCeiling is the most this will ever hold, however many games are
	// tracked. A cache is meant to replace repeated reading, not to become
	// the memory problem it was added to fix.
	cacheMaxCeiling = 512 << 20
	// cachePerGameBytes is how much the budget grows per tracked game.
	//
	// From measurement rather than taste: a game's manifest costs roughly
	// (files x blocks x ~96 bytes), which for ordinary saves lands in the
	// low hundreds of kilobytes. A fixed 64 MB was sized for a normal
	// library and is not enough for someone tracking 350 games — the cache
	// sits at its cap and evicts entries it is about to want again, which
	// quietly reinstates the repeated reading it exists to remove.
	//
	// Doubled alongside the floor so a large library still gets more than a
	// small one (350 games -> 350MB).
	cachePerGameBytes = 1 << 20
)

// cacheMaxBytes is the current budget. Not a constant: it scales with how many
// games are tracked, because the right size for ten games and for three
// hundred differ by more than an order of magnitude.
var cacheMaxBytes = cacheMinBytes

// SetHashCacheBudgetForGames sizes the cache for a library of n games.
//
// Called when the set of tracked games changes. Clamped at both ends: a floor
// so a small library still caches usefully, and a ceiling so a very large one
// cannot turn this into the problem it was written to solve.
func SetHashCacheBudgetForGames(n int) {
	budget := n * cachePerGameBytes
	if budget < cacheMinBytes {
		budget = cacheMinBytes
	}
	if budget > cacheMaxCeiling {
		budget = cacheMaxCeiling
	}

	hashCache.Lock()
	cacheMaxBytes = budget
	over := hashCache.bytes > cacheMaxBytes
	hashCache.Unlock()

	// Shrinking mid-run has to take effect now rather than at the next
	// insert, or the cache would sit above a budget that has just been
	// lowered until something happened to write to it.
	if over {
		hashCache.Lock()
		evictLocked()
		hashCache.Unlock()
	}
}

// HashCacheBudget reports the current budget, for tests and diagnostics.
func HashCacheBudget() int {
	hashCache.Lock()
	defer hashCache.Unlock()
	return cacheMaxBytes
}

// cacheMaxAge forces a re-read of an entry that has been trusted for this
// long, however unchanged it looks.
//
// Size and mtime identify content well but not perfectly: a program that
// restores a file's mtime after writing it, or writes the same number of
// bytes within the same nanosecond stamp, would be missed. Syncthing has the
// same exposure and answers it the same way, with a periodic full rescan.
// This is that rescan, a share of the files at a time (recheckLocked).
//
// A day. While OpenSave runs, a write to a watched save is reported by the
// filesystem and that file is read again whatever its stamp says (InvalidateFiles),
// so this is for a write that kept the stamp and was not reported either. Every
// hour it read a save of 238,000 files over and over: 250 MB a minute, on a
// device doing nothing.
const cacheMaxAge = 24 * time.Hour

// approxBlockCost is the per-block memory charge: the struct's two ints and a
// string header, plus the 64 hex characters of the hash itself.
const approxBlockCost = 8 + 16 + 8 + 64

// hotWindow is how recently a file may have been modified and still be cached.
//
// Size and modification time identify content only if a second write cannot
// produce the same pair — and within one clock tick, it can. A filesystem's
// timestamp granularity is far coarser than a write: milliseconds on Linux
// (it follows the kernel tick), tens of milliseconds on some Windows volumes,
// whole seconds on FAT and some network mounts. Two writes of a fixed-size
// save inside that window leave the stamp unchanged and the bytes different,
// so the first write's hash would be handed back for the second — and the
// sync would then see nothing to do, for a save that had in fact changed.
//
// Caught by a test on Linux that rewrote a 12-byte file twice in a row: the
// content hash did not move. It passed on Windows only because the two writes
// happened to straddle a tick there.
//
// The rule is git's ("racy git"): a stamp is only trusted once the file has
// been still for longer than any granularity could hide a rewrite. Two seconds
// covers every filesystem in use. The cost is that a save is re-read on the
// passes immediately after it changes, which is a handful of reads of a file
// the game just wrote — the thing this cache exists to avoid is re-reading
// files that are NOT changing.
const hotWindow = 2 * time.Second

// isHot reports whether a stamp is too fresh to be trusted as an identity.
func (st cacheStamp) isHot() bool {
	return time.Since(time.Unix(0, st.mtimeNs)) < hotWindow
}

var hashCache = struct {
	sync.Mutex
	entries map[cacheKey]cacheEntry
	bytes   int
	// unsaved counts the entries new or changed since the cache was last
	// written to disk (hashcache_keep.go).
	unsaved int
	recheck recheckBudget
}{entries: map[cacheKey]cacheEntry{}}

// cachedHashFile returns the hash of path, reusing a previous result when the
// file's size and modification time are unchanged.
//
// info is the FileInfo the caller's directory walk already produced, so a hit
// costs no syscall at all beyond that walk.
//
// The returned FileEntry can share its Blocks slice with the cached copy, so
// callers must treat it as read-only. Every caller does today — the block
// lists are compared, never assigned into — and copying on each hit would
// reintroduce the per-pass allocation this cache exists to remove. If you
// need to modify one, copy it first.
// FileEntryFor is one file's manifest entry, from the cache when the file is
// unchanged since it was last hashed — which, for a file a peer has just
// asked this device to delete, it nearly always is: the peer decided on it
// from the manifest this device served a moment before. Treat the result as
// read-only, as for cachedHashFile.
func FileEntryFor(path string) (FileEntry, error) {
	info, err := os.Stat(path)
	if err != nil {
		return FileEntry{}, err
	}
	return cachedHashFile(path, info)
}

// FileEntryForInfo is FileEntryFor with the FileInfo a directory walk already
// has, so a cache hit costs no syscall at all.
func FileEntryForInfo(path string, info os.FileInfo) (FileEntry, error) {
	return cachedHashFile(path, info)
}

func cachedHashFile(path string, info os.FileInfo) (FileEntry, error) {
	key := splitKey(cacheKeyFor(path))
	stamp := cacheStamp{size: info.Size(), mtimeNs: info.ModTime().UnixNano()}

	hashCache.Lock()
	hit, ok := hashCache.entries[key]
	now := time.Now()
	if ok && hit.stamp == stamp && (now.Sub(hit.storedAt.time()) < cacheMaxAge || !recheckLocked(hit, now)) {
		hit.usedAt = momentOf(now)
		hashCache.entries[key] = hit
		hashCache.Unlock()
		return hit.file(), nil
	}
	hashCache.Unlock()

	entry, err := HashFile(path)
	if err != nil {
		// A file that could not be read must not leave a stale entry behind
		// claiming otherwise.
		invalidate(key)
		return FileEntry{}, err
	}

	// Re-stat rather than trusting the pre-read FileInfo. A file written
	// while it was being hashed would otherwise be stored under the stamp it
	// had before the write, and every later pass would return the torn read
	// as a hit. Storing the post-read stamp means the next pass sees a
	// mismatch and re-reads, which is the safe direction.
	after, statErr := os.Stat(path)
	if statErr != nil || after.Size() != stamp.size || after.ModTime().UnixNano() != stamp.mtimeNs {
		// Returned but not stored. This is the same value the uncached code
		// always returned for a file written mid-read, so nothing is made
		// worse; what must not happen is that value becoming a cache hit for
		// every later pass.
		return entry, nil
	}

	// A file this fresh may be written again within the same timestamp tick,
	// which would make this hash a hit for content it does not describe.
	// Returned but not stored; the next pass re-reads it, and by the pass
	// after that it is old enough to keep. See hotWindow.
	if stamp.isHot() {
		return entry, nil
	}

	store(key, newCacheEntry(stamp, entry, time.Now(), time.Now()))
	return entry, nil
}

// sameContent reports whether two entries are of the same bytes.
func (e cacheEntry) sameContent(o cacheEntry) bool {
	if e.whole == nil && o.whole == nil {
		return e.hash == o.hash
	}
	return e.file().Hash == o.file().Hash
}

func entryCost(e FileEntry) int {
	return 128 + len(e.Blocks)*approxBlockCost
}

// isCaseInsensitiveFS is true only where the filesystem is reliably
// case-insensitive.
//
// Windows only, deliberately. Lowering a key on a case-SENSITIVE filesystem
// would merge two genuinely different files — "save.dat" and "Save.dat" — into
// one cache entry and hand back the wrong hash for one of them. macOS is
// usually case-insensitive but can be formatted either way, and there is no
// cheap way to know which; the cost of not lowering there is a duplicate
// entry, which is wasteful rather than wrong.
var isCaseInsensitiveFS = runtime.GOOS == "windows"

// cacheKeyFor normalises a path so the same file looked up two ways shares one
// entry, and so InvalidateRoot's prefix match cannot be defeated by a caller
// spelling the root with different capitalisation than the walk that filled
// the cache.
func cacheKeyFor(path string) string {
	clean := filepath.Clean(path)
	if isCaseInsensitiveFS {
		clean = strings.ToLower(clean)
	}
	return clean
}

// cacheKey is a path as cacheKeyFor spells it, in two parts: the files of a
// folder share the one copy of its path. A quarter of a million whole paths
// were 23 MB.
type cacheKey struct {
	folder unique.Handle[string] // up to and with its last separator
	name   string
}

func splitKey(path string) cacheKey {
	cut := strings.LastIndexByte(path, filepath.Separator) + 1
	return cacheKey{unique.Make(path[:cut]), path[cut:]}
}

func (k cacheKey) String() string { return k.folder.Value() + k.name }

func store(key cacheKey, e cacheEntry) {
	key.name = strings.Clone(key.name) // not the whole path it is cut from
	hashCache.Lock()
	defer hashCache.Unlock()
	old, had := hashCache.entries[key]
	if had {
		hashCache.bytes -= old.cost
	}
	// A re-read that found the same is nothing new to save.
	if !had || old.stamp != e.stamp || !old.sameContent(e) {
		hashCache.unsaved++
	}
	hashCache.entries[key] = e
	hashCache.bytes += e.cost
	if hashCache.bytes > cacheMaxBytes {
		evictLocked()
	}
}

// evictLocked drops the least recently used entries until the cache is
// comfortably under budget. Called only on overflow, so the scan it costs is
// rare.
//
// Trimming to a fraction of the cap rather than to the cap itself stops a
// cache sitting exactly at the limit from evicting on every single insert.
func evictLocked() {
	type aged struct {
		key cacheKey
		at  moment
	}
	all := make([]aged, 0, len(hashCache.entries))
	for k, v := range hashCache.entries {
		all = append(all, aged{k, v.usedAt})
	}
	// sort.Slice, not an insertion sort: map iteration order is random, so
	// insertion sort was quadratic in the entry count — ~10^10 comparisons for
	// a quarter-million-file save, on every overflow.
	sort.Slice(all, func(i, j int) bool { return all[i].at < all[j].at })
	target := cacheMaxBytes * 3 / 4
	for _, a := range all {
		if hashCache.bytes <= target {
			return
		}
		hashCache.bytes -= hashCache.entries[a.key].cost
		delete(hashCache.entries, a.key)
	}
}

func invalidate(key cacheKey) {
	hashCache.Lock()
	defer hashCache.Unlock()
	if old, ok := hashCache.entries[key]; ok {
		hashCache.bytes -= old.cost
		delete(hashCache.entries, key)
	}
}

// InvalidateRoot forgets every cached hash at or below root.
//
// Call it after writing anything into a save folder. It is deliberately
// coarse: the alternative is for each writer to name the files it touched,
// and a writer that names one file too few produces a manifest that describes
// content the folder no longer holds — a silent wrong answer, in the code
// that decides what to copy over someone's save. Dropping the folder cannot
// be wrong, only wasteful, and the waste is one re-read.
//
// This matters more than it looks: OpenSave stamps a pulled file with the
// PEER'S modification time, and conflict resolution rewrites mtimes across a
// whole folder. Neither reliably moves an mtime forward, so neither can be
// relied on to invalidate an entry by itself.
func InvalidateRoot(root string) {
	if strings.TrimSpace(root) == "" {
		return
	}
	// A linked save folder's files are cached under the folder it points at,
	// where they were read (RealRoot).
	if real := RealRoot(root); real != root {
		invalidatePrefix(real)
	}
	invalidatePrefix(root)
}

func invalidatePrefix(root string) {
	prefix := cacheKeyFor(root)
	self, below := splitKey(prefix), prefix+string(filepath.Separator)
	hashCache.Lock()
	defer hashCache.Unlock()
	for k, v := range hashCache.entries {
		if k == self || strings.HasPrefix(k.folder.Value(), below) {
			hashCache.bytes -= v.cost
			delete(hashCache.entries, k)
		}
	}
}

// ClearHashCache empties the cache. For tests, and for anything that needs a
// guaranteed cold read.
func ClearHashCache() {
	hashCache.Lock()
	defer hashCache.Unlock()
	hashCache.entries = map[cacheKey]cacheEntry{}
	hashCache.bytes = 0
	hashCache.unsaved = 0
	hashCache.recheck = recheckBudget{}
}

// hashCacheStats reports what the cache holds, for tests.
func hashCacheStats() (entries, bytes int) {
	hashCache.Lock()
	defer hashCache.Unlock()
	return len(hashCache.entries), hashCache.bytes
}
