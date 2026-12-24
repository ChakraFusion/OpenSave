package delta

import (
	"path/filepath"
	"runtime"
	"strings"
	"unique"
)

// InvalidateFiles forgets the cached hashes of the named files under root, and
// of everything below a name that is a folder, and keeps the rest.
//
// For a caller that knows exactly what was written: the watcher, told by the
// filesystem, and a pull, which writes the files itself. Both used
// InvalidateRoot, which re-reads the whole save on the next pass: for a save
// of a quarter of a million files, some 40 seconds of CPU each time the game
// wrote one of them.
//
// Anything that leaves the names in doubt falls back to InvalidateRoot, which
// cannot be wrong, only wasteful:
//
//   - a name outside root;
//   - a name with characters beyond ASCII, which the walk and the caller may
//     spell differently (unicodenames.go);
//   - on Windows, a name holding "~", which may be the short form (SAVEGA~1)
//     of one cached under its long form.
//
// A caller that does not know what changed calls InvalidateRoot.
func InvalidateFiles(root string, paths []string) {
	if len(paths) == 0 || strings.TrimSpace(root) == "" {
		return
	}
	root = filepath.Clean(root)
	// A linked save folder's files are cached under the folder it points at.
	// The caller may name them either way: the watcher reports the one, a pull
	// writes through the other.
	real := filepath.Clean(RealRoot(root))

	drop := make(map[cacheKey]struct{}, len(paths))
	for _, p := range paths {
		p = filepath.Clean(p)
		rel, ok := relUnder(real, p)
		if !ok {
			rel, ok = relUnder(root, p)
		}
		if !ok || !isASCII(rel) || (runtime.GOOS == "windows" && strings.Contains(rel, "~")) {
			InvalidateRoot(root)
			return
		}
		if rel == "" {
			InvalidateRoot(root)
			return
		}
		drop[splitKey(cacheKeyFor(filepath.Join(real, rel)))] = struct{}{}
	}

	top := len(cacheKeyFor(real))
	hashCache.Lock()
	defer hashCache.Unlock()
	// Whether a folder, or one above it up to the save folder, was named: the
	// same for every file in it.
	named := map[unique.Handle[string]]bool{}
	folderNamed := func(folder unique.Handle[string]) bool {
		hit, known := named[folder]
		if known {
			return hit
		}
		for at := strings.TrimSuffix(folder.Value(), string(filepath.Separator)); len(at) > top && !hit; {
			_, hit = drop[splitKey(at)]
			cut := strings.LastIndexByte(at, filepath.Separator)
			if cut < 0 {
				break
			}
			at = at[:cut]
		}
		named[folder] = hit
		return hit
	}
	for k, v := range hashCache.entries {
		if _, hit := drop[k]; hit || folderNamed(k.folder) {
			hashCache.bytes -= v.cost
			delete(hashCache.entries, k)
		}
	}
}

// relUnder is p relative to root, "" for root itself; ok is false when p is
// not in root.
func relUnder(root, p string) (rel string, ok bool) {
	a, b := cacheKeyFor(root), cacheKeyFor(p)
	if a == b {
		return "", true
	}
	prefix := strings.TrimSuffix(a, string(filepath.Separator)) + string(filepath.Separator)
	if !strings.HasPrefix(b, prefix) {
		return "", false
	}
	r, err := filepath.Rel(root, p)
	return r, err == nil
}
