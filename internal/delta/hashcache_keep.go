package delta

import (
	"bufio"
	"encoding/binary"
	"encoding/hex"
	"errors"
	"fmt"
	"hash"
	"hash/crc32"
	"io"
	"os"
	"path/filepath"
	"strings"
	"time"
)

// The hashes kept across restarts.
//
// The cache lived in memory only, so every start read and hashed every byte of
// every save again: for a save of 238,000 files, 43 seconds of CPU. It is
// written to a file while OpenSave runs and when it stops, and read back at
// the next start.
//
// What makes that safe is what makes the cache safe at all: an entry is used
// only while the file's size and modification time are the ones it was hashed
// under, and it is read again after a while however unchanged it looks — the
// age of an entry is kept with it. A file that is damaged, cut short or from
// another version is not used, whole or in part: the cost is one cold start,
// which is what every start was. Only the daemon keeps one; a CLI command
// neither reads nor writes it.

// hashCacheMagic names the format. Change it when the format, or how a file is
// hashed into blocks, changes.
const hashCacheMagic = "opensave hash cache 1\n"

// keepUnusedFor drops entries nothing has asked for in this long when the
// cache is written: files deleted, or games no longer tracked.
const keepUnusedFor = 7 * 24 * time.Hour

var errHashCacheFormat = errors.New("not a hash cache this version reads")

// LoadHashCache reads the hashes an earlier run kept at path. A file that is
// not there is no error. Entries already in memory are newer and stay.
func LoadHashCache(path string) (entries int, err error) {
	f, err := os.Open(path)
	if err != nil {
		if os.IsNotExist(err) {
			return 0, nil
		}
		return 0, err
	}
	defer f.Close()

	r := &sumReader{r: bufio.NewReaderSize(f, 1<<20), sum: crc32.NewIEEE()}
	magic := make([]byte, len(hashCacheMagic))
	if _, err := io.ReadFull(r, magic); err != nil || string(magic) != hashCacheMagic {
		return 0, errHashCacheFormat
	}
	now := time.Now()
	loaded := map[cacheKey]cacheEntry{}
	for {
		more, err := r.ReadByte()
		if err != nil {
			return 0, fmt.Errorf("%w: %v", errHashCacheFormat, err)
		}
		if more == 0 {
			break
		}
		key, e, current, err := readEntry(r)
		if err != nil {
			return 0, fmt.Errorf("%w: %v", errHashCacheFormat, err)
		}
		// A clock set back since would leave an entry trusted until it
		// caught up.
		if e.storedAt > momentOf(now) {
			e.storedAt = 0
		}
		if e.usedAt > momentOf(now) {
			e.usedAt = momentOf(now)
		}
		if current {
			loaded[key] = e
		}
	}
	want := r.sum.Sum32()
	var got [4]byte
	if _, err := io.ReadFull(r.r, got[:]); err != nil || binary.LittleEndian.Uint32(got[:]) != want {
		return 0, fmt.Errorf("%w: its checksum does not match", errHashCacheFormat)
	}

	hashCache.Lock()
	defer hashCache.Unlock()
	if len(hashCache.entries) == 0 {
		// Taken as it is: at a start, when this runs, there is nothing to
		// merge with, and a second map is room for nothing.
		hashCache.entries, hashCache.bytes = loaded, 0
		for _, e := range loaded {
			hashCache.bytes += e.cost
		}
		entries, loaded = len(loaded), nil
	}
	for k, e := range loaded {
		if _, have := hashCache.entries[k]; have {
			continue
		}
		hashCache.entries[k] = e
		hashCache.bytes += e.cost
		entries++
	}
	if hashCache.bytes > cacheMaxBytes {
		evictLocked()
	}
	return entries, nil
}

// SaveHashCache writes the cache to path, replacing what was there only once
// it is complete.
func SaveHashCache(path string) (err error) {
	// The keys first and then a batch at a time, so a large cache is neither
	// copied nor held locked while it is written.
	hashCache.Lock()
	keys := make([]cacheKey, 0, len(hashCache.entries))
	for k := range hashCache.entries {
		keys = append(keys, k)
	}
	unsaved := hashCache.unsaved
	hashCache.Unlock()

	f, err := os.CreateTemp(filepath.Dir(path), filepath.Base(path)+".*.tmp")
	if err != nil {
		return err
	}
	defer func() {
		if err != nil {
			f.Close()
			os.Remove(f.Name())
		}
	}()
	buf := bufio.NewWriterSize(f, 1<<20)
	sum := crc32.NewIEEE()
	w := io.MultiWriter(buf, sum)
	if _, err = io.WriteString(w, hashCacheMagic); err != nil {
		return err
	}
	oldest := time.Now().Add(-keepUnusedFor)
	var out []byte
	for len(keys) > 0 {
		n := min(len(keys), 2000)
		out = out[:0]
		hashCache.Lock()
		for _, k := range keys[:n] {
			if e, ok := hashCache.entries[k]; ok && e.usedAt > momentOf(oldest) {
				out = appendEntry(append(out, 1), k.String(), e)
			}
		}
		hashCache.Unlock()
		keys = keys[n:]
		if _, err = w.Write(out); err != nil {
			return err
		}
	}
	if _, err = w.Write([]byte{0}); err != nil {
		return err
	}
	if err = binary.Write(buf, binary.LittleEndian, sum.Sum32()); err != nil {
		return err
	}
	if err = buf.Flush(); err != nil {
		return err
	}
	if err = f.Sync(); err != nil {
		return err
	}
	if err = f.Close(); err != nil {
		return err
	}
	if err = os.Rename(f.Name(), path); err != nil {
		return err
	}
	hashCache.Lock()
	hashCache.unsaved = max(hashCache.unsaved-unsaved, 0)
	hashCache.Unlock()
	return nil
}

// UnsavedHashes is how many entries are new or changed since the cache was
// last saved, so an idle device does not write the same file again and again.
func UnsavedHashes() int {
	hashCache.Lock()
	defer hashCache.Unlock()
	return hashCache.unsaved
}

func appendEntry(b []byte, key string, e cacheEntry) []byte {
	f := e.file()
	b = appendString(b, key)
	b = binary.AppendVarint(b, e.stamp.size)
	b = binary.AppendVarint(b, e.stamp.mtimeNs)
	b = binary.AppendVarint(b, e.storedAt.time().Unix())
	b = binary.AppendVarint(b, e.usedAt.time().Unix())
	b = binary.AppendVarint(b, f.Size)
	b = binary.AppendVarint(b, int64(f.MtimeMs))
	b = binary.AppendUvarint(b, uint64(f.BlockSize))
	b = appendHash(b, f.Hash)
	b = binary.AppendUvarint(b, uint64(len(f.Blocks)))
	for _, bl := range f.Blocks {
		b = binary.AppendUvarint(b, uint64(bl.Index))
		b = binary.AppendUvarint(b, uint64(bl.Length))
		if len(f.Blocks) > 1 { // a single block's hash is the file's (HashFile)
			b = appendHash(b, bl.Hash)
		}
	}
	return b
}

func appendString(b []byte, s string) []byte {
	return append(binary.AppendUvarint(b, uint64(len(s))), s...)
}

// appendHash writes a hash as its 32 bytes rather than 64 characters.
func appendHash(b []byte, h string) []byte {
	var raw [32]byte
	_, _ = hex.Decode(raw[:], []byte(h))
	return append(b, raw[:]...)
}

// readEntry reads what appendEntry wrote. current is false for one hashed in
// blocks of another size than a file of its size is now.
func readEntry(r *sumReader) (key cacheKey, e cacheEntry, current bool, err error) {
	var f FileEntry
	n, err := binary.ReadUvarint(r)
	if err != nil {
		return key, e, false, err
	}
	if n > 1<<16 {
		return key, e, false, errors.New("a path too long to be one")
	}
	raw := make([]byte, n)
	if _, err := io.ReadFull(r, raw); err != nil {
		return key, e, false, err
	}
	var nums [6]int64
	for i := range nums {
		if nums[i], err = binary.ReadVarint(r); err != nil {
			return key, e, false, err
		}
	}
	stamp := cacheStamp{size: nums[0], mtimeNs: nums[1]}
	storedAt, usedAt := time.Unix(nums[2], 0), time.Unix(nums[3], 0)
	f.Size, f.MtimeMs = nums[4], Milli(nums[5])
	size, err := binary.ReadUvarint(r)
	if err != nil {
		return key, e, false, err
	}
	f.BlockSize = int(size)
	if f.Hash, err = readHash(r); err != nil {
		return key, e, false, err
	}
	count, err := binary.ReadUvarint(r)
	if err != nil {
		return key, e, false, err
	}
	for i := uint64(0); i < count; i++ {
		index, err := binary.ReadUvarint(r)
		if err != nil {
			return key, e, false, err
		}
		length, err := binary.ReadUvarint(r)
		if err != nil {
			return key, e, false, err
		}
		b := Block{Index: int(index), Length: int(length), Hash: f.Hash}
		if count > 1 {
			if b.Hash, err = readHash(r); err != nil {
				return key, e, false, err
			}
		}
		if f.Blocks == nil && count == 1 {
			f.Blocks = make([]Block, 0, 1)
		}
		f.Blocks = append(f.Blocks, b)
	}
	current = f.BlockSize == BlockSizeFor(f.Size) && f.Size == stamp.size
	key = splitKey(string(raw))
	key.name = strings.Clone(key.name)
	return key, newCacheEntry(stamp, f, storedAt, usedAt), current, nil
}

func readHash(r io.Reader) (string, error) {
	var raw [32]byte
	if _, err := io.ReadFull(r, raw[:]); err != nil {
		return "", err
	}
	return hex.EncodeToString(raw[:]), nil
}

// sumReader checksums what is read through it.
type sumReader struct {
	r   *bufio.Reader
	sum hash.Hash32
}

func (s *sumReader) Read(p []byte) (int, error) {
	n, err := s.r.Read(p)
	_, _ = s.sum.Write(p[:n])
	return n, err
}

func (s *sumReader) ReadByte() (byte, error) {
	b, err := s.r.ReadByte()
	if err == nil {
		_, _ = s.sum.Write([]byte{b})
	}
	return b, err
}
