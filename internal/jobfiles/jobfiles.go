// Package jobfiles is the jobs home of the data root:
// one file per job, jobs/<kind>/<id>.json (layout.go), whatever kind of job it is (a command
// job, a DAG run, a goal, a child agent's assignment). Each kind owns its
// Body; this package owns only the envelope every job shares, so the Board,
// alerts and startup can list jobs of every kind the same way.
package jobfiles

import (
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"os"
	"regexp"
	"runtime"
	"sort"
	"sync"
	"time"

	"github.com/jeffpierce/gormlin/internal/filestore"
)

// Folder holds every job file under the data root.
const Folder = "jobs"

// States a job can be in. A job that was running when Gormlin stopped is
// marked interrupted at the next start (MarkInterrupted).
const (
	StateRunning     = "running"
	StateHeld        = "held"
	StateDone        = "done"
	StateFailed      = "failed"
	StateCancelled   = "cancelled"
	StateInterrupted = "interrupted"
)

// Owner is the conversation and agent a job reports back to.
type Owner struct {
	ConversationID  string `json:"conversation_id,omitempty"`
	StandingAgentID string `json:"standing_agent_id,omitempty"`
}

// Job is the envelope of one job file. Body is the kind's own JSON.
type Job struct {
	ID        string          `json:"id"`
	Kind      string          `json:"kind"` // "command", "dag", "goal", "child"
	Title     string          `json:"title,omitempty"`
	State     string          `json:"state"`
	Cause     string          `json:"cause,omitempty"` // why it failed, was held or was interrupted
	Owner     Owner           `json:"owner"`
	CreatedAt time.Time       `json:"created_at"`
	UpdatedAt time.Time       `json:"updated_at"`
	Body      json.RawMessage `json:"body,omitempty"`
}

var validID = regexp.MustCompile(`^[A-Za-z0-9._-]{1,128}$`)

// Store reads and writes job files. Each job has one writing owner (the
// package of its kind), which serializes its own writes. Listing reads an
// in-process index of the active folder, built on first use (one file at a time,
// off Store.mu: index_build.go) and updated by every write, archive
// and delete, so a Board refresh never re-reads files.
type Store struct {
	*rootAuthority
	files                 *filestore.Store
	writeJSON             func(string, any) error
	writeFailureTestHooks *writeFailureTestHooks
	log                   *slog.Logger
	sink                  *stateSinkRef
	lifeMu                sync.Mutex
	uses                  int
	indexWork             sync.WaitGroup // the full index build this store started; Close waits for it
	releaseSlots          map[*FinalizationRelease]struct{}
	closing               bool // set once a close is waiting for this store's own background work
	closed                bool
	cleanup               runtime.Cleanup
}

// New is the compatibility constructor for callers which already have a valid
// local root. Production composition uses Open to report acquisition errors.
func New(files *filestore.Store, log *slog.Logger) *Store {
	store, err := Open(files, log)
	if err != nil {
		panic(err)
	}
	return store
}

// Open joins the process-local authority for this resolved Jobs root.
func Open(files *filestore.Store, log *slog.Logger) (*Store, error) {
	if log == nil {
		log = slog.Default()
	}
	root, err := acquireRoot(files)
	if err != nil {
		return nil, err
	}
	store := &Store{rootAuthority: root, files: files, log: log, sink: &stateSinkRef{}}
	store.sink.owner = store
	// The first Open of a root moves what is still in the old flat layout before anything reads it (layout_migrate.go).
	root.layoutOnce.Do(func() {
		if root.layoutErr = migrateFlatLayout(store); root.layoutErr == nil {
			var kinds []string
			if kinds, root.layoutErr = store.knownKinds(true); root.layoutErr == nil {
				store.readArchiveMonthsAtOpen(kinds)
			}
		}
	})
	if root.layoutErr != nil {
		releaseRoot(root)
		return nil, fmt.Errorf("jobfiles: jobs layout: %w", root.layoutErr)
	}
	store.cleanup = runtime.AddCleanup(store, releaseRoot, root)
	return store, nil
}

// path checks that id can name a job's files. The folder they are in depends on the kind (layout.go).
func path(id string) (string, error) {
	if !validID.MatchString(id) {
		return "", fmt.Errorf("job id %q is not a valid file name", id)
	}
	return id + ".json", nil
}

// Read returns one active job; a missing (or archived) job satisfies errors.Is(err, os.ErrNotExist).
func (s *Store) Read(id string) (Job, error) {
	finish, err := s.beginUse()
	if err != nil {
		return Job{}, err
	}
	defer finish()
	if _, err := path(id); err != nil {
		return Job{}, err
	}
	// No jobs-home mutex (read_offlock.go).
	job, _, err := s.readPlacedEnvelope(id, func() (string, error) {
		home, err := s.uniqueLocked(id, ".json", s.kindHint(id))
		if err != nil {
			return "", err
		}
		if home == "" || homeArchived(home) {
			return "", fmt.Errorf("job %s is not active: %w", id, os.ErrNotExist)
		}
		return home, nil
	})
	return job, err
}

// kindHintLocked is the kind the index or the active set already knows for id ("" when neither does), so a
// lookup by id alone looks in that kind's folders first. The caller holds mu.
func (s *Store) kindHintLocked(id string) string {
	if snap, ok := s.active[id]; ok {
		return snap.job.Kind
	}
	if job, ok := s.aset.jobs[id]; ok {
		return job.Kind
	}
	return ""
}

// List returns every active job of kind ("" for all kinds), oldest first,
// each with its own copy of Body. A caller that only reads envelope fields
// should use ListEnvelopes, which copies no bodies.
func (s *Store) List(kind string) ([]Job, error) {
	snaps, err := s.ListSnapshots(kind)
	if err != nil {
		return nil, err
	}
	jobs := make([]Job, 0, len(snaps))
	for _, snap := range snaps {
		job, err := s.Read(snap.job.ID)
		if IsMissing(err) {
			continue
		}
		if err != nil {
			return nil, err
		}
		jobs = append(jobs, job)
	}
	return jobs, nil
}

// ListEnvelopes is List without bodies: Body is nil on every job. It does not
// decode or copy any body, so it is the cheap listing for callers that need
// only kind, state, owner, cause and times; one that must rewrite a job reads
// it whole with Read first.
func (s *Store) ListEnvelopes(kind string) ([]Job, error) {
	snaps, err := s.ListSnapshots(kind)
	if err != nil {
		return nil, err
	}
	jobs := make([]Job, len(snaps))
	for i, snap := range snaps {
		jobs[i] = snap.job
	}
	return jobs, nil
}

func (s *Store) ListSnapshots(kind string) ([]*JobSnapshot, error) {
	finish, err := s.beginUse()
	if err != nil {
		return nil, err
	}
	defer finish()
	s.mu.Lock()
	if err := s.awaitListedLocked(kind); err != nil {
		s.mu.Unlock()
		return nil, err
	}
	snapshots := s.snapshotsLocked(kind)
	s.mu.Unlock()
	sortSnapshots(snapshots)
	return snapshots, nil
}

// IndexedSnapshots reports a cold kind without starting or joining its build.
func (s *Store) IndexedSnapshots(kind string) ([]*JobSnapshot, bool, error) {
	finish, err := s.beginUse()
	if err != nil {
		return nil, false, err
	}
	defer finish()
	s.mu.Lock()
	if !s.kindIndexedLocked(kind) {
		s.mu.Unlock()
		return nil, false, nil
	}
	snapshots := s.snapshotsLocked(kind)
	s.mu.Unlock()
	sortSnapshots(snapshots)
	return snapshots, true, nil
}

func (s *Store) snapshotsLocked(kind string) []*JobSnapshot {
	var snapshots []*JobSnapshot
	for _, snap := range s.active {
		if (kind == "" && snap.job.Kind != DAGReplayKind) || snap.job.Kind == kind {
			snapshots = append(snapshots, snap)
		}
	}
	return snapshots
}

func cloneJob(job Job) Job {
	job.Body = append([]byte(nil), job.Body...)
	return job
}

// readFolderLocked reads every job file in folder (one kind's folder) while the caller holds mu.
// A file that cannot be read is collected for logging after the lock is released.
func (s *Store) readFolderLocked(folder string) ([]Job, []jobReadFailure, error) {
	names, err := s.files.List(folder, ".json")
	if err != nil {
		return nil, nil, err
	}
	jobs := make([]Job, 0, len(names))
	var failures []jobReadFailure
	for _, name := range names {
		var job Job
		if err := s.files.ReadJSON(folder+"/"+name, &job); err != nil {
			failures = append(failures, jobReadFailure{file: folder + "/" + name, err: err})
			continue
		}
		jobs = append(jobs, job)
	}
	return jobs, failures, nil
}

type jobReadFailure struct {
	file string
	err  error
}

func (s *Store) logReadFailures(failures []jobReadFailure) {
	for _, failure := range failures {
		if homeArchived(failure.file) && IsMissing(failure.err) {
			s.log.Info("archived job file left out of listing", "module", "jobs", "file", failure.file, "cause", failure.err)
			continue
		}
		s.log.Error("job file unreadable", "module", "jobs", "file", failure.file, "error", failure.err.Error(), "effect", "job skipped; it will not appear in Jobs")
	}
}

// jobBefore reports whether a sorts before b: oldest first, ties by id. Both
// sortJobs and sortSnapshots order by this, so a listing of jobs and a listing
// of the snapshots that hold them agree.
func jobBefore(a, b Job) bool {
	if !a.CreatedAt.Equal(b.CreatedAt) {
		return a.CreatedAt.Before(b.CreatedAt)
	}
	return a.ID < b.ID
}

func sortJobs(jobs []Job) {
	sort.Slice(jobs, func(a, b int) bool {
		return jobBefore(jobs[a], jobs[b])
	})
}

// IsMissing reports whether err means the job file does not exist.
func IsMissing(err error) bool { return errors.Is(err, os.ErrNotExist) }
