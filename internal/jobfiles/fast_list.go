package jobfiles

import (
	"errors"
	"fmt"
	"sync"
	"time"
)

// The full index (index_build.go) reads every file in jobs/: 6372 files and 78 MB at the 2026-11-24 16:32 boot,
// 7.7 s, and every first listing waited for it (the DAG run load, the first jobs.list: 'lane held' 6.5-7.9 s,
// Jobs and Board empty). The two listings a person is waiting for need far less than that:
//
//   - ListKindFast: every job of a tracked kind (DAG runs). The saved active set holds their envelopes, so their ids
//     are known without listing the folder, and only those files (176 runs, 13 MB) are read, in parallel, with
//     share-delete access and no lock. The answer is complete.
//   - ListNewestFast: the newest jobs of one kind (command jobs: a page of the Jobs list). The set gives the
//     unfinished ones; the folder listing gives modification times, and files are read newest first until the
//     wanted number of jobs of the kind is in hand and no older file can still be newer than the last of them
//     (a job's file is never older than its created_at). Usually a few dozen of thousands of files.
//
// Neither builds the index nor waits for it. When the index already exists, or the saved set cannot be trusted
// (the cause is in FastList.Cause and in the log), they answer from the index exactly as List does.
// ConfirmAgainstIndex is how a caller checks a fast answer against the index once it exists.

// FastList is what a listing that did not wait for the full index returned.
type FastList struct {
	Jobs     []Job  // oldest first, each with its Body
	Source   string // "set" (the saved set named the files), "recent" (set + newest files) or "index"
	Complete bool   // false: older jobs of the kind exist that were not read (ListNewestFast only)
	Cause    string // why the index answered instead of the set
	Listed   int    // job files in the folder (ListNewestFast)
	Opened   int    // files opened
}

const (
	fastReadWorkers   = 6
	fastRecentOpenCap = 2000 // a newest-first walk that needs more files than this was not a cheap listing: use the index
	fastCutoffMargin  = 2 * time.Second
)

var errFastTooDeep = errors.New("the newest files did not hold enough jobs of the kind within the open limit")

// ListKindFast returns every job of a tracked kind ("dag", "child") with its Body, oldest first, without waiting
// for the full index.
func (s *Store) ListKindFast(kind string) (FastList, error) {
	if !trackedKind(kind) {
		return FastList{}, fmt.Errorf("jobs: kind %q is not tracked in the active set; use ListNewestFast or List", kind)
	}
	return s.fastList(kind, 0)
}

// ListNewestFast returns every unfinished job of kind plus the newest finished ones, enough that the newest
// `want` jobs of the kind are all in it, oldest first, each with its Body. Complete says whether older jobs of
// the kind exist that were not read.
func (s *Store) ListNewestFast(kind string, want int) (FastList, error) {
	if kind == "" || want < 1 {
		return FastList{}, errors.New("jobs: a newest-first listing needs a kind and a count")
	}
	return s.fastList(kind, want)
}

func (s *Store) fastList(kind string, want int) (out FastList, err error) {
	started := time.Now()
	finish, err := s.beginUse()
	if err != nil {
		return FastList{}, err
	}
	defer finish()
	defer func() {
		if err != nil {
			return
		}
		log := s.log.Debug
		if out.Source != "index" {
			log = s.log.Info
		}
		log("jobs listed without waiting for the index", "module", "jobs", "kind", kind, "source", out.Source, "rows", len(out.Jobs),
			"complete", out.Complete, "wanted", want, "folder_files", out.Listed, "opened", out.Opened, "cause", out.Cause,
			"elapsed_ms", time.Since(started).Milliseconds())
	}()
	s.mu.Lock()
	indexed := s.kindIndexedLocked(kind)
	var after func()
	var onSet bool
	var why string
	var envelopes []Job
	if !indexed {
		after, onSet, why = s.peekActiveSetLocked()
		if onSet {
			envelopes = s.setLocked(kind, want == 0)
		}
	}
	s.mu.Unlock()
	if after != nil {
		after()
	}
	if indexed || !onSet {
		return s.fastFromIndex(kind, why)
	}
	ids := make([]string, 0, len(envelopes))
	for _, env := range envelopes {
		ids = append(ids, env.ID)
	}
	jobs := s.readExactMany(ids, kind)
	out = FastList{Source: "set", Complete: true, Opened: len(ids)}
	if want > 0 {
		recent, stats, err := s.recentOfKind(kind, want, jobs)
		if err != nil {
			return s.fastFromIndex(kind, err.Error())
		}
		jobs = append(jobs, recent...)
		out.Source, out.Complete, out.Listed, out.Opened = "recent", stats.complete, stats.listed, out.Opened+stats.opened
	}
	sortJobs(jobs)
	out.Jobs = jobs
	return out, nil
}

func (s *Store) fastFromIndex(kind, why string) (FastList, error) {
	jobs, err := s.List(kind)
	return FastList{Jobs: jobs, Source: "index", Complete: true, Cause: why}, err
}

// IndexedSnapshots says whether a listing of kind ("" for every kind) is answered by the index, and when it is,
// returns that index's own entries, oldest first, as the immutable snapshots it holds. Only the pointers are copied
// under mu: no body is copied or decoded here, so a caller that shows one page pays only for the rows it materializes
// with Job(). indexed is false, with no error, when the index cannot answer yet; the caller keeps its own path.
//
// When the check does say yes, the listing still goes through ListSnapshots, so an index dropped between the check
// and the listing waits for its rebuild exactly as a listing from the index always has: the answer stays complete
// rather than silently falling back to a fast page a caller has already stopped preparing for. beginUse comes first
// so a closed or nil store is refused before mu is touched; ListSnapshots takes its own use of the same authority.
func (s *Store) IndexedSnapshots(kind string) (snaps []*JobSnapshot, indexed bool, err error) {
	finish, err := s.beginUse()
	if err != nil {
		return nil, false, err
	}
	defer finish()
	s.mu.Lock()
	indexed = s.kindIndexedLocked(kind)
	s.mu.Unlock()
	if !indexed {
		return nil, false, nil
	}
	snaps, err = s.ListSnapshots(kind)
	if err != nil {
		return nil, false, err
	}
	return snaps, true, nil
}

// readExactMany reads the files of ids in parallel, without a lock. A job that left the active folder since it was
// named is left out; a file that cannot be read is logged and left out, as the index build leaves it out.
func (s *Store) readExactMany(ids []string, kind string) []Job {
	slots := make([]Job, len(ids))
	errs := make([]error, len(ids))
	var wg sync.WaitGroup
	next := make(chan int)
	for w := 0; w < min(fastReadWorkers, len(ids)); w++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for i := range next {
				slots[i], errs[i] = s.readActiveExactIn(KindFolder(kind), ids[i])
			}
		}()
	}
	for i := range ids {
		next <- i
	}
	close(next)
	wg.Wait()
	jobs := make([]Job, 0, len(ids))
	for i, err := range errs {
		switch {
		case err == nil:
			jobs = append(jobs, slots[i])
		case IsMissing(err):
		default:
			s.log.Error("job file unreadable", "module", "jobs", "file", KindFolder(kind)+"/"+ids[i]+".json", "error", err.Error(),
				"effect", "job skipped; it will not appear in Jobs until the full index reads it")
		}
	}
	return jobs
}

// AfterIndexBuilt runs fn, in its own goroutine, once the full index exists: at once if it does, otherwise right
// after the build that swaps it in (the boot's background build, or whichever listing needs it first). It starts no
// build itself, so a caller that served a listing without the index registers here and costs nothing until the
// index is there. A build discarded because a write's outcome was unknown keeps the registration for the next one.
func (s *Store) AfterIndexBuilt(fn func()) {
	s.mu.Lock()
	if s.allIndexed {
		s.mu.Unlock()
		go fn()
		return
	}
	s.afterIndex = append(s.afterIndex, fn)
	s.mu.Unlock()
}

// ConfirmAgainstIndex returns the jobs of kind the index holds that served does not, with how many jobs of the kind
// the index holds. It waits for the index if it is still building, so call it from AfterIndexBuilt or a goroutine,
// never on a caller's path. A listing made without the index that was complete returns none.
func (s *Store) ConfirmAgainstIndex(kind string, served map[string]struct{}) (missing []Job, indexed int, err error) {
	all, err := s.List(kind)
	if err != nil {
		return nil, 0, err
	}
	for _, job := range all {
		if _, ok := served[job.ID]; !ok {
			missing = append(missing, job)
		}
	}
	return missing, len(all), nil
}
