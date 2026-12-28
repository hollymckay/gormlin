// Package jobs is the command-job lifecycle authority. Each job is one file,
// jobs/<job_id>.json, written through internal/jobfiles with kind "command";
// its body is the job record (command, producer, outcome, output coverage)
// and, for a foreground job, its waiter (the parent to tell when a detached
// job ends). Control actions and the pending result delivery of a detached
// job are in-process state that ends when Gormlin exits. The Store contains no
// process handles and never performs an OS operation.
package jobs

import (
	"context"
	"encoding/json"
	"errors"
	"log/slog"
	"sync"
	"sync/atomic"
	"weak"

	"github.com/jeffpierce/gormlin/internal/filestore"
	"github.com/jeffpierce/gormlin/internal/homes"
	"github.com/jeffpierce/gormlin/internal/jobfiles"
	"github.com/jeffpierce/gormlin/internal/seam"
)

// Kind is the jobfiles kind of every file this package owns.
const Kind = "command"

// body is the "body" of a command job file.
type body struct {
	Record seam.JobRecord  `json:"record"`
	Waiter *seam.JobWaiter `json:"waiter,omitempty"`
	// Exact envelope returned by the last read, for control-write comparison.
	retained     *jobfiles.Job
	archivedHome bool
	// The host qualified producer and parent together before foreground admission.
	Delivery *seam.JobResultOutboxRecord `json:"result_delivery,omitempty"`
	// Last admission, committed with the job state, settles a prepared journal record after interruption.
	ActionAnchor *seam.JobAction `json:"action_anchor,omitempty"`
}

// Store serializes every read-modify-write of a command job file under mu.
type Store struct {
	files *filestore.Store
	jobs  *jobfiles.Store
	log   *slog.Logger

	mu            sync.Mutex
	notifications []func()                                      // guarded by mu; flushed only after owner locks release
	active        map[seam.JobTarget]struct{}                   // non-terminal jobs this process knows of
	actions       map[seam.JobTarget][]seam.JobAction           // control progress, in-process only
	outbox        map[seam.OpaqueID]*seam.JobResultOutboxRecord // pending result deliveries, in-process only
	outboxByJob   map[seam.JobTarget]seam.OpaqueID
	outboxOrder   outboxOrder // guarded by mu; the order results entered the outbox (outbox_signal.go)
	rebuildMu     sync.Mutex
	rebuildAt     int
	resolutionMu  sync.RWMutex
	parentStatus  seam.JobResultParentStatusReader
	manualInbox   seam.JobResultManualInbox
	importWake    func(context.Context, seam.JobResultOutboxRecord) error
	queued        resultObservers // told when a result enters the outbox (outbox_signal.go)

	skipped sync.Map // job id to the last decode error logged for it

	confirming atomic.Bool // a background check of a list served without the full index is waiting (fast_list.go)

	// pageKeys maps the published snapshot of the last indexed listing to the sort
	// keys decoded from it, so paging that listing merges, sorts and scopes by
	// those keys and decodes only the selected bodies (index_page.go). Guarded by
	// mu. The key is weak: a snapshot that a later listing generation replaced is
	// collectable, and the map is rebuilt for each indexed listing and cleared
	// when listing falls back to the full path. It holds no job records.
	pageKeys map[weak.Pointer[jobfiles.JobSnapshot]]pageKey

	archived archivedQuiet // archived job list and DAG evidence (outbox_archived.go)
	runs     runIndex      // command jobs by DAG run (run_index.go)
}

var _ seam.JobRepository = (*Store)(nil)

// NewStore binds the command-job lifecycle to the homes of l: job files under
// jobs/ through the jobs home.
func NewStore(l *homes.Homes, log *slog.Logger) *Store {
	if l == nil {
		return newStore(nil, nil, log)
	}
	h := l
	return newStore(h.Files, h.Jobs, log)
}

func newStore(files *filestore.Store, jobs *jobfiles.Store, log *slog.Logger) *Store {
	if log == nil {
		log = slog.Default()
	}
	return &Store{
		files: files, jobs: jobs, log: log.With("module", "jobs"),
		active:  map[seam.JobTarget]struct{}{},
		actions: map[seam.JobTarget][]seam.JobAction{},
		outbox:  map[seam.OpaqueID]*seam.JobResultOutboxRecord{}, outboxByJob: map[seam.JobTarget]seam.OpaqueID{},
	}
}

// load reads the job file of target. The caller holds mu.
func (s *Store) load(target seam.JobTarget) (body, error) {
	if s == nil || s.jobs == nil {
		return body{}, jobErr(seam.CodeJobInvalid, "job files are unavailable")
	}
	job, err := s.jobs.Read(string(target.JobID))
	if jobfiles.IsMissing(err) {
		return body{}, jobErr(seam.CodeJobMissing, "job target was not found")
	}
	if err != nil {
		return body{}, storeErr("read job file", err)
	}
	return decodeBody(job, target)
}

func decodeBody(job jobfiles.Job, target seam.JobTarget) (body, error) {
	var b body
	if job.Kind != Kind {
		return b, jobErr(seam.CodeJobMissing, "job target was not found")
	}
	if err := json.Unmarshal(job.Body, &b); err != nil {
		return b, storeErr("decode job file", err)
	}
	if b.Record.JobID != seam.OpaqueID(job.ID) || (target.JobAttemptID != "" && b.Record.JobAttemptID != target.JobAttemptID) {
		return b, jobErr(seam.CodeJobMissing, "job target was not found")
	}
	b.retained = &job
	return b, nil
}

// save replaces the job file with b. The envelope state is derived from the
// record here and nowhere else. The caller holds mu.
// saveMutation is used only while the exact job mutation admission and Store
// lock are held; its notification is delivered by unlockMutation.
func (s *Store) saveMutation(b body) error {
	return s.writeBody(b, false, true, nil)
}

// saveTerminal is saveMutation for a terminal transition: report receives the
// write's facts for the terminal job event (terminal_event.go).
func (s *Store) saveTerminal(b body, report *jobfiles.WriteReport) error {
	return s.writeBody(b, false, true, report)
}

func (s *Store) saveNew(b body) error {
	return s.writeBody(b, true, true, nil)
}

func jobFromBody(b body) (jobfiles.Job, error) {
	raw, err := json.Marshal(b)
	if err != nil {
		return jobfiles.Job{}, storeErr("encode job file", err)
	}
	r := b.Record
	state, cause := jobfiles.StateRunning, ""
	if r.State == seam.JobTerminal {
		cause = r.ReasonCode
		switch r.Outcome {
		case seam.JobSucceeded:
			state, cause = jobfiles.StateDone, ""
		case seam.JobFailed:
			state = jobfiles.StateFailed
		case seam.JobCancelled:
			state = jobfiles.StateCancelled
		default:
			state = jobfiles.StateInterrupted
		}
	}
	job := jobfiles.Job{
		ID: string(r.JobID), Kind: Kind, Title: commandTitle(r.Command), State: state, Cause: cause,
		Owner:     jobfiles.Owner{ConversationID: string(r.Producer.ConversationID), StandingAgentID: string(r.Producer.StandingAgentID)},
		CreatedAt: r.CreatedAt, Body: raw,
	}
	return job, nil
}

// writeBody writes b. A command job file write prints no per-write line: the
// terminal job event carries the terminal write (report), and the job file
// itself is the record of every earlier one (control_revision counts them).
func (s *Store) writeBody(b body, onlyAbsent, deferred bool, report *jobfiles.WriteReport) error {
	job, err := jobFromBody(b)
	if err != nil {
		return err
	}
	if !deferred {
		if err = s.jobs.Write(job); err == nil {
			s.runs.add(b.Record)
		}
		return storeErr("write job file", err)
	}
	var notify func()
	defer func() {
		if notify != nil {
			s.afterMutation(notify)
		}
	}()
	if report == nil {
		report = new(jobfiles.WriteReport)
	}
	if onlyAbsent {
		var created bool
		created, err = s.jobs.WriteIfAbsentDeferredReport(job, &notify, report)
		if err == nil && !created {
			return jobErr(seam.CodeJobConflict, "job identity is already retained")
		}
	} else {
		err = s.jobs.WriteDeferredReport(job, &notify, report)
	}
	if err == nil {
		s.runs.add(b.Record)
	}
	return storeErr("write job file", err)
}

// all returns every readable command job, oldest first. Unreadable files are
// logged by jobfiles or here and skipped.
func (s *Store) all() ([]body, error) {
	files, err := s.jobs.List(Kind)
	if err != nil {
		return nil, storeErr("list job files", err)
	}
	return s.decodeAll(files), nil
}

// logState records a non-terminal control step (cancel or shutdown admitted,
// cleanup evidence kept, a foreground fence). Admission, launch, running and
// every terminal transition are not logged here: the terminal job event
// (terminal_event.go) carries them.
func (s *Store) logState(record seam.JobRecord, event string) {
	s.afterMutation(func() {
		s.log.Info("job lifecycle", "event", event, seam.KeyOperationID, record.Producer.OperationID,
			"job_id", record.JobID, "job_attempt_id", record.JobAttemptID,
			"principal_id", record.Producer.PrincipalID, "host_id", record.Producer.HostID,
			"state", record.State, "outcome", record.Outcome, "control_revision", record.ControlRevision)
	})
}

// RecordOutput is the only writer of JobRecord.Output.
func (s *Store) RecordOutput(ctx context.Context, target seam.JobTarget, coverage seam.JobOutputCoverage) error {
	if err := validateTarget(target); err != nil {
		return err
	}
	finish, err := s.beginMutation(ctx, target.JobID)
	if err != nil {
		return err
	}
	s.mu.Lock()
	defer s.unlockMutation(finish)
	b, err := s.load(target)
	if err != nil {
		return err
	}
	if coverage.JobTarget != target || coverage.ReservedBytes < 0 || coverage.ReservedChunks < 0 ||
		coverage.RetainedBytes < 0 || coverage.ReservedBytes > seam.JobOutputPerJobBytes ||
		coverage.RetainedBytes > coverage.ReservedBytes {
		return jobErr(seam.CodeJobInvalid, "output coverage identity or accounting is invalid")
	}
	if prior := b.Record.Output; prior != nil && (coverage.ReservedBytes < prior.ReservedBytes ||
		coverage.ReservedChunks < prior.ReservedChunks || coverage.RetainedBytes < prior.RetainedBytes) {
		// The reservation only grows (it is what the quota counts) and reports are recorded at an interval,
		// so an older one arriving late is normal. The newer record already stored stays; nothing is
		// written and nothing is refused.
		s.afterMutation(func() {
			s.log.Debug("job output coverage older than the stored one; ignored", "job_id", target.JobID, "job_attempt_id", target.JobAttemptID,
				"reported_reserved_bytes", coverage.ReservedBytes, "reported_reserved_chunks", coverage.ReservedChunks, "reported_retained_bytes", coverage.RetainedBytes,
				"stored_reserved_bytes", prior.ReservedBytes, "stored_reserved_chunks", prior.ReservedChunks, "stored_retained_bytes", prior.RetainedBytes)
		})
		return nil
	}
	b.Record.Output = &coverage
	// No line per report: the coverage is in the job file, and the terminal job
	// event carries the final one (terminal_event.go).
	return s.saveMutation(b)
}

func storeErr(op string, err error) error {
	if err == nil {
		return nil
	}
	var typed *Error
	if errors.As(err, &typed) {
		return err
	}
	return &Error{Code: seam.CodeJobInvalid, Message: op + " failed", cause: err}
}
