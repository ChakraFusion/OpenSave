package syncengine

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"sync"
	"time"

	"github.com/opensave/opensave/internal/delta"
)

// Pulling many small files, many to a request.
//
// A pull used to cost one HTTP round trip per file, one after the other.
// Measured on a Windows LAN, that came to ~200ms a file, of which writing the
// file (temp, fsync, rename) was ~2ms — so a save made of a quarter-million
// small files took half a day to move 50MB. Batching removes the round trips;
// the writing
// is the same as before, file by file, and just as safe: each file still goes
// through a PatchWriter (temp file, content verified against the manifest's
// hash, fsync), and is put in place with all the others once everything is here
// (pullFiles).

const (
	// batchFileMaxBytes is the most a file may need fetched to go into a
	// batch. Anything bigger keeps the per-file path, which already fetches
	// its blocks in parallel and has nothing to gain here.
	batchFileMaxBytes = 256 << 10
	// batchMaxFiles and batchMaxBytes bound one request, well inside what the
	// responder accepts (p2p.fileBatchMaxFiles / fileBatchMaxBytes).
	batchMaxFiles = 256
	batchMaxBytes = 4 << 20
	// batchMaxClaimed bounds a request as the responder measures it: every
	// block requested at the file's full block size, whatever the file's real
	// size. 256 files of 4 KB claim 16 MB that way, which is the responder's
	// whole limit (p2p.fileBatchMaxBytes), so any file of two blocks in such
	// a batch had it refused as "batch too large" — and the whole pull with
	// it, over and over, on saves of many small files. Kept under the limit
	// with room to spare.
	batchMaxClaimed = 12 << 20
)

// claimedBytes is what a file costs a batch as the responder counts it.
func claimedBytes(f delta.FileEntry, indices []int) int64 {
	bs := f.BlockSize
	if bs <= 0 {
		bs = 64 * 1024
	}
	return int64(len(indices)) * int64(bs)
}

// batchWorkers is how many batch requests are in flight at once: enough to
// keep the link and the responder's disk busy while this side writes. A var
// only so a test can make the order deterministic.
var batchWorkers = 4

type batchJob struct {
	relPath   string
	localPath string
	remote    delta.FileEntry
	indices   []int
}

// changedBytes is how much of a file a pull has to fetch.
func changedBytes(f delta.FileEntry, indices []int) int64 {
	var n int64
	for _, idx := range indices {
		if idx >= 0 && idx < len(f.Blocks) {
			n += int64(f.Blocks[idx].Length)
		}
	}
	return n
}

// groupBatches splits jobs into requests of at most batchMaxFiles files,
// batchMaxBytes of blocks, and batchMaxClaimed as the responder counts them.
func groupBatches(jobs []batchJob) [][]batchJob {
	var out [][]batchJob
	var cur []batchJob
	var curBytes, curClaimed int64
	for _, j := range jobs {
		b := changedBytes(j.remote, j.indices)
		c := claimedBytes(j.remote, j.indices)
		if len(cur) > 0 && (len(cur) >= batchMaxFiles || curBytes+b > batchMaxBytes || curClaimed+c > batchMaxClaimed) {
			out = append(out, cur)
			cur, curBytes, curClaimed = nil, 0, 0
		}
		cur = append(cur, j)
		curBytes += b
		curClaimed += c
	}
	if len(cur) > 0 {
		out = append(out, cur)
	}
	return out
}

// fetchedFile is a file a pull has rebuilt whole and checked, and not put in
// place yet.
type fetchedFile struct {
	relPath, localFilePath string
	writer                 *delta.PatchWriter
}

// batchable says whether a file goes into a batch.
func batchable(f delta.FileEntry, indices []int) bool {
	return len(indices) > 0 && changedBytes(f, indices) <= batchFileMaxBytes
}

// fetchBatched rebuilds jobs from batches, several requests at a time. It
// returns every file it finished, with an error as well: the caller keeps them
// for the next attempt. Without an error, any it did not finish are to be
// fetched one by one: the peer turned out not to serve batches. failed is
// where the file the error is about goes, "" if it is about none.
func (e *Engine) fetchBatched(ctx context.Context, batcher BatchFetcher, peer Peer, gameID, root string,
	jobs []batchJob, throttle *throttler, tracker *progressTracker, onProgress func(force bool)) (done []fetchedFile, failed string, err error) {

	outer := ctx
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()

	var mu sync.Mutex
	batches := groupBatches(jobs)
	work := make(chan []batchJob)
	var wg sync.WaitGroup
	for range min(batchWorkers, len(batches)) {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for batch := range work {
				files, at, batchErr := e.fetchOneBatch(ctx, batcher, peer, gameID, root, batch, throttle, tracker, onProgress)
				mu.Lock()
				done = append(done, files...)
				if batchErr != nil && ctx.Err() == nil {
					err, failed = batchErr, at
					cancel() // the rest is not worth finishing
				}
				mu.Unlock()
				if batchErr != nil {
					return
				}
				// One line per batch instead of one per file: a quarter-million
				// "file updated" lines rotated every other message out of the log.
				e.Log("info", fmt.Sprintf("%d files fetched (%s … %s)", len(files), files[0].relPath, files[len(files)-1].relPath))
				onProgress(true)
			}
		}()
	}
	for _, b := range batches {
		select {
		case work <- b:
		case <-ctx.Done():
		}
	}
	close(work)
	wg.Wait()

	if errors.Is(err, ErrBatchUnsupported) {
		return done, "", nil
	}
	if err == nil {
		err = outer.Err()
	}
	return done, failed, err
}

// fetchOneBatch fetches one batch and rebuilds its files.
func (e *Engine) fetchOneBatch(ctx context.Context, batcher BatchFetcher, peer Peer, gameID, root string,
	batch []batchJob, throttle *throttler, tracker *progressTracker, onProgress func(force bool)) (done []fetchedFile, failed string, err error) {

	req := make([]FileBlocksRequest, len(batch))
	for i, j := range batch {
		req[i] = FileBlocksRequest{RelPath: j.relPath, BlockIndices: j.indices, BlockSize: j.remote.BlockSize}
	}

	var resp []FileBlocks
	const maxAttempts = 3
	for attempt := 1; attempt <= maxAttempts; attempt++ {
		resp, err = batcher.FetchFileBatch(ctx, peer, gameID, root, req)
		if err == nil || errors.Is(err, ErrBatchUnsupported) {
			break
		}
		// Refused as too large — a responder that counts or limits batches
		// differently: the same request will be refused again, so it goes
		// as two halves instead. Asking again unchanged failed the whole pull.
		if strings.Contains(err.Error(), "batch too large") && len(batch) > 1 {
			half := len(batch) / 2
			first, at, err := e.fetchOneBatch(ctx, batcher, peer, gameID, root, batch[:half], throttle, tracker, onProgress)
			if err != nil {
				return first, at, err
			}
			second, at, err := e.fetchOneBatch(ctx, batcher, peer, gameID, root, batch[half:], throttle, tracker, onProgress)
			return append(first, second...), at, err
		}
		if ctx.Err() != nil {
			return nil, "", ctx.Err()
		}
		e.Log("warn", fmt.Sprintf("batch fetch attempt %d/%d of %d files failed: %v", attempt, maxAttempts, len(batch), err))
		if attempt < maxAttempts {
			select {
			case <-ctx.Done():
				return nil, "", ctx.Err()
			case <-time.After(time.Duration(attempt) * time.Second):
			}
		}
	}
	if err != nil {
		return nil, "", fmt.Errorf("fetch batch of %d files: %w", len(batch), err)
	}

	byPath := make(map[string]FileBlocks, len(resp))
	for _, f := range resp {
		byPath[f.RelPath] = f
	}
	for _, j := range batch {
		if ctx.Err() != nil {
			return done, "", ctx.Err()
		}
		f, ok := byPath[j.relPath]
		if !ok {
			return done, j.localPath, fmt.Errorf("fetch blocks for %s: %s did not send it", j.relPath, peer.Name)
		}
		if f.Error != "" {
			return done, j.localPath, fmt.Errorf("fetch blocks for %s: %s", j.relPath, f.Error)
		}
		writer, err := rebuildBatched(j, f.Blocks)
		if err != nil {
			return done, j.localPath, fmt.Errorf("patch %s: %w", j.relPath, err)
		}
		done = append(done, fetchedFile{j.relPath, j.localPath, writer})
		n := changedBytes(j.remote, j.indices)
		tracker.add(n)
		onProgress(false)
		throttle.wait(ctx, n)
	}
	return done, "", nil
}

// rebuildBatched rebuilds one file from its fetched blocks, exactly as
// fetchFile does: unchanged blocks from the copy on disk, the rest from the
// peer, checked by the PatchWriter.
func rebuildBatched(j batchJob, blocks []BlockData) (_ *delta.PatchWriter, err error) {
	writer, err := delta.NewPatchWriter(j.localPath, j.remote)
	if err != nil {
		return nil, err
	}
	defer func() {
		if err != nil {
			writer.Abort()
		}
	}()
	incoming := make(map[int]bool, len(j.indices))
	for _, idx := range j.indices {
		incoming[idx] = true
	}
	if err := writer.SeedUnchanged(j.localPath, incoming); err != nil {
		return nil, err
	}
	for _, b := range blocks {
		if err := writer.WriteBlock(b.Index, b.Data); err != nil {
			return nil, err
		}
	}
	if err := writer.Finish(); err != nil {
		return nil, err
	}
	return writer, nil
}
