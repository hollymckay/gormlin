package jobfiles

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"runtime"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/jeffpierce/gormlin/internal/filestore"
)

// The active index is built one kind at a time, on the first listing of that kind, from that kind's folder alone
// (jobs/<kind>/*.json): a goal listing reads the goal folder, never the thousands of command jobs beside it. A
// build reads its files with a bounded pool of workers and holds Store.mu only for the final swap. While it runs,
// every other operation (Read, Write, a control action's envelope write) proceeds against the files directly;
// writes of that kind that land meanwhile are recorded in the build's overlay and applied at the swap. A listing of
// every kind (kind "") builds each kind in turn (index_kinds.go).
//
// Each worker freezes the job it has just read into an immutable *JobSnapshot straight away, with no lock held
// (index_snapshot.go): a tracked child's large body is compressed exactly once, here, and the index then holds the
// packed form until a listing asks for the body.

// indexBuild is the one cold build of one kind's index in flight.
type indexBuild struct {
	kind    string
	done    chan struct{}
	overlay map[string]*JobSnapshot // id -> snapshot written during the build; nil = removed
	invalid string                  // set when an uncertain write dropped the index mid-build
	cause   string                  // why the index is being read again (empty on the first build)
	trigger string                  // who asked for this build: boot_background, first_list, active_set_rebuild, rebuild_after_drop
	caller  string                  // for first_list and rebuild_after_drop: the first function outside this package on the stack
	err     error                   // set when the build could not list or read the folder
}

const maxIndexWorkers = 8

func indexWorkerCount(files int) int {
	workers := runtime.NumCPU()
	if workers < 2 {
		workers = 2
	}
	if workers > maxIndexWorkers {
		workers = maxIndexWorkers
	}
	if workers > files {
		workers = files
	}
	return workers
}

// awaitKindLocked returns with mu held and kind's jobs in s.active. It releases mu while the kind's folder is read
// (by this caller, or by another caller it waits for), so the caller must not assume state it read before the call.
// trigger names who asked ("" works it out: first_list, or rebuild_after_drop after a drop).
func (s *Store) awaitKindLocked(kind, trigger string) error {
	for !s.indexedKinds[kind] {
		if b := s.builds[kind]; b != nil {
			s.mu.Unlock()
			<-b.done
			s.mu.Lock()
			if b.err != nil {
				return b.err
			}
			continue
		}
		b := &indexBuild{kind: kind, done: make(chan struct{}), overlay: map[string]*JobSnapshot{}, cause: s.indexDropCause, trigger: trigger}
		if b.trigger == "" {
			b.trigger = "first_list"
			if b.cause != "" {
				b.trigger = "rebuild_after_drop"
			}
			b.caller = callerOutsideJobfiles()
		}
		if s.builds == nil {
			s.builds = make(map[string]*indexBuild)
		}
		s.builds[kind] = b
		s.mu.Unlock()
		err := s.runBuild(b)
		s.mu.Lock()
		if err != nil {
			return err
		}
	}
	return nil
}

// runBuild reads the kind's folder without mu, swaps the result in under mu, and returns with mu released.
func (s *Store) runBuild(b *indexBuild) (err error) {
	started := time.Now()
	swapped := false
	defer func() {
		if !swapped { // an error or panic before the swap: let waiters go
			s.mu.Lock()
			delete(s.builds, b.kind)
			b.err = err
			close(b.done)
			s.mu.Unlock()
		}
	}()
	folder := KindFolder(b.kind)
	built, err := s.readKindFolder(folder)
	if err != nil {
		s.log.Error("jobs index build failed", "module", "jobs", "kind", b.kind, "error", err.Error(), "effect", "listings of this kind fail until the folder can be read")
		return err
	}
	s.mu.Lock()
	swapped = true
	lockStart := time.Now()
	delete(s.builds, b.kind)
	if b.invalid != "" {
		close(b.done)
		s.mu.Unlock()
		s.log.Info("jobs index build discarded", "module", "jobs", "kind", b.kind, "files", built.files, "cause", b.invalid, "effect", "index is read again by the next caller")
		return nil
	}
	for id, snap := range b.overlay {
		if snap == nil {
			delete(built.index, id)
		} else {
			built.index[id] = snap
		}
	}
	if s.active == nil {
		s.active = make(map[string]*JobSnapshot, len(built.index))
	}
	for id, snap := range built.index {
		s.active[id] = snap
	}
	if s.indexedKinds == nil {
		s.indexedKinds = make(map[string]bool)
	}
	s.indexedKinds[b.kind] = true
	s.indexedBytes += built.bytes
	held := time.Since(lockStart)
	close(b.done)
	s.mu.Unlock()
	unreadable := 0
	for _, failure := range built.failures {
		if _, overlaid := b.overlay[strings.TrimSuffix(failure.name, ".json")]; overlaid {
			continue // written or removed while the build ran; the overlay is the truth
		}
		unreadable++
		s.log.Error("job file unreadable", "module", "jobs", "file", folder+"/"+failure.name, "error", failure.err.Error(), "effect", "job skipped; it will not appear in Jobs")
	}
	s.log.Info("jobs index built", "module", "jobs", "kind", b.kind, "files", built.files, "bytes", built.bytes, "workers", built.workers,
		"unreadable", unreadable, "overlaid", len(b.overlay), "packed", built.packed, "rebuild_cause", b.cause, "trigger", b.trigger, "caller", b.caller,
		"elapsed_ms", time.Since(started).Milliseconds(), "lock_held_ms", held.Milliseconds(), "lock_held_us", held.Microseconds())
	return nil
}

type builtIndex struct {
	index    map[string]*JobSnapshot // immutable snapshots; a packed child's job.Body is nil
	failures []indexReadFailure
	files    int
	bytes    int64
	packed   int // jobs whose body was compressed into their snapshot
	workers  int
}

type indexReadFailure struct {
	name string
	err  error
}

// readKindFolder reads every <id>.json of one kind folder with a bounded pool of workers. It takes no lock: a file
// replaced meanwhile is read whole (writes are atomic renames) and the build's overlay supersedes it at the swap.
// Workers freeze each job as they read it, so the codec runs off the lock and only on these fresh bytes.
func (s *Store) readKindFolder(folder string) (builtIndex, error) {
	names, err := s.files.List(folder, ".json")
	if err != nil {
		return builtIndex{}, err
	}
	if hook := s.indexReadHook; hook != nil {
		hook()
	}
	type slot struct {
		snap *JobSnapshot
		size int64
		err  error
	}
	slots := make([]slot, len(names))
	workers := indexWorkerCount(len(names))
	var next atomic.Int64
	var wg sync.WaitGroup
	for w := 0; w < workers; w++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for {
				i := int(next.Add(1)) - 1
				if i >= len(names) {
					return
				}
				job, size, err := s.readEnvelopeFile(folder + "/" + names[i])
				slots[i].size = size
				if err != nil {
					slots[i].err = err
					continue
				}
				// Own the fresh bytes here, off the lock: freezeJob packs a
				// large child body once and drops the raw copy.
				slots[i].snap = freezeJob(job)
			}
		}()
	}
	wg.Wait()
	built := builtIndex{files: len(names), workers: workers}
	jobs := make([]*JobSnapshot, 0, len(names))
	for i, sl := range slots {
		built.bytes += sl.size
		if sl.err != nil {
			built.failures = append(built.failures, indexReadFailure{name: names[i], err: sl.err})
			continue
		}
		if sl.snap.packed != nil {
			built.packed++
		}
		jobs = append(jobs, sl.snap)
	}
	sortSnapshots(jobs)
	built.index = make(map[string]*JobSnapshot, len(jobs))
	for _, snap := range jobs {
		built.index[snap.job.ID] = snap
	}
	return built, nil
}

// readEnvelopeFile is filestore.ReadJSON for a job file that also reports the file's size, with the same bound and
// error wording. It runs without the store mutex and opens the file sharing delete (openExactEnvelope), so an
// archive move of the file is not refused meanwhile; a concurrent replace can still be refused while the handle is
// open, and the writer retries that (filestore.replaceRetry).
func (s *Store) readEnvelopeFile(rel string) (Job, int64, error) {
	abs, err := s.files.Path(rel)
	if err != nil {
		return Job{}, 0, err
	}
	file, err := openExactEnvelope(abs)
	if err != nil {
		return Job{}, 0, err
	}
	defer file.Close()
	var data bytes.Buffer
	if info, statErr := file.Stat(); statErr == nil && info.Size() < filestore.ReadLimit() {
		data.Grow(int(info.Size()) + 1)
	}
	if _, err := data.ReadFrom(io.LimitReader(file, filestore.ReadLimit())); err != nil {
		return Job{}, int64(data.Len()), fmt.Errorf("read %s: %w", rel, err)
	}
	size := int64(data.Len())
	if err := filestore.CheckFileRead(rel, size); err != nil {
		return Job{}, size, err
	}
	var job Job
	if err := json.Unmarshal(data.Bytes(), &job); err != nil {
		return Job{}, size, fmt.Errorf("decode %s: %w", rel, err)
	}
	return job, size, nil
}
