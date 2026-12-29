// Package storagesweep is the background cleanup that keeps old finished jobs and idle conversations out of the
// hot directories (gormlin:166, ruling gormlin:168 option C). It decides which item is old enough and safe to touch,
// then calls the code that already archives or deletes: joblifecycle's DeleteFinished deletes a finished command job
// (its result is already in its conversation, gormlin:199); ArchiveIf moves a child, DAG or goal job's envelope and
// sidecars into jobs/archive/ by rename (nothing is compressed) and records when; the conversation store gzips an
// idle transcript into transcripts/archive/; DeleteArchived and DeleteArchivedForStorageSweep remove what has been
// archived longer than the person's delete setting. This package never moves or removes a file itself.
// Kinds: command jobs deleted after DeleteCommandJobsAfterHours, child/DAG/goal jobs archived after
// ArchiveWorkJobsAfterDays, transcripts after ArchiveTranscriptsAfterDays. dag_command records are never archived or deleted: they are the
// idempotency record of a DAG command (a repeat of that command is answered from it, not run again), have no
// owner in the job lifecycle, and are read from the hot folder only.
package storagesweep

import (
	"context"
	"fmt"
	"log/slog"
	"sync"
	"time"

	"github.com/jeffpierce/gormlin/internal/conversation"
	"github.com/jeffpierce/gormlin/internal/jobfiles"
	"github.com/jeffpierce/gormlin/internal/seam"
)

// By is the actor the sweep's archive calls carry into the lifecycle log lines.
const By = conversation.StorageSweepActor

// Jobs is the jobs home as the sweep reads it.
type Jobs interface {
	ListEnvelopes(kind string) ([]jobfiles.Job, error)              // hot jobs, no bodies
	ArchivedIDs(ctx context.Context, kind string) ([]string, error) // archived ids of kind, by file name only
	ListUnfinished(kind string) ([]jobfiles.Job, error)
	RestoredAt(id string) (time.Time, bool, error)
	ReadRetained(id string) (jobfiles.Job, bool, error)
	// ArchiveStamps lists every archived job with the time it was archived (names and small stamp files only).
	ArchiveStamps(ctx context.Context) (rows []jobfiles.ArchiveStampRow, unstamped int, err error)
}

// Transcripts is the conversation store as the sweep uses it. Each call refuses what is in use or not due and
// never waits behind another conversation action (conversation.ArchiveBusyError, ErrCatalogActionBusy).
type Transcripts interface {
	ArchiveCandidates(ctx context.Context, idleBefore time.Time) ([]conversation.ArchiveCandidate, error)
	ArchiveForStorageSweep(ctx context.Context, id seam.OpaqueID, idleBefore time.Time) (conversation.StorageArchiveResult, error)
	ArchivedTranscripts(ctx context.Context) ([]conversation.ArchivedTranscript, error)
	DeleteArchivedForStorageSweep(ctx context.Context, id seam.OpaqueID, archivedBefore time.Time) (int64, error)
	// RemoveLeftoverArchiveSummaries removes saved summaries whose archived transcript a person deleted by hand.
	RemoveLeftoverArchiveSummaries(ctx context.Context) (int, error)
}

// Holds is what the owners of work jobs say is still in use, read once and trusted for a few seconds.
type Holds struct {
	ActiveGoalChildren map[string]string // job id -> goal id, for the children of a goal that is not completed or stopped
	AnyGoalChildren    map[string]string // the same for every retained goal; filled only when the pass deletes
	UnfinishedRuns     map[string]bool   // DAG runs that have not finished
}

// Work is what the sweep asks of the owners of child, DAG, goal and command jobs. Nil leaves work jobs alone.
type Work interface {
	// Holds reads live owners for archive, or all retained goal children for delete.
	Holds(ctx context.Context, all bool) (Holds, error)
	// ChildSettled is nil when the child has no turn running and no result still owed to its parent.
	ChildSettled(ctx context.Context, job jobfiles.Job) error
}

// Files is the data root, for the byte counts.
type Files interface {
	Root() string
}

// Lifecycle checks the rule under the placement lease in the requested home:
// active for ArchiveIf, archived for FinishArchive.
type Lifecycle interface {
	ArchiveIf(id, by string, rule func(jobfiles.Job) error) error
	FinishArchive(id, by string, rule func(jobfiles.Job) error) error
	// DeleteArchived removes a job only if it is archived now and was archived before archivedBefore.
	DeleteArchived(ctx context.Context, id, by string, archivedBefore time.Time) error
	// DeleteFinished removes a finished job wherever it lies, with the kind's unattended checks (command jobs).
	DeleteFinished(ctx context.Context, id, by string) error
}

// Config composes a Sweeper. Context bounds every pass (a pass never runs on a request's context).
type Config struct {
	Context   context.Context
	Jobs      Jobs
	Files     Files
	Lifecycle Lifecycle
	Settings  seam.StorageSettingsReader
	Evidence  EvidencePruner // nil: run evidence copies are not pruned (evidence.go)
	Log       *slog.Logger
	Now       func() time.Time
	// Transcripts and Work are optional: without them the pass leaves transcripts, and child/DAG/goal jobs, alone.
	Transcripts Transcripts
	Work        Work
	// Pause is how long a pass rests after each job it moves (after each batch of command jobs it deletes), so the
	// lifecycle lock is free for the person's own actions between items; TranscriptPause is the same after a transcript, which
	// takes CPU to compress. FirstDelay and Every schedule Run.
	Pause, TranscriptPause, FirstDelay, Every time.Duration
}

// Sweeper implements seam.StorageSweeper and runs the scheduled passes.
type Sweeper struct {
	cfg Config

	mu     sync.Mutex
	flight *flight

	causes map[string]string // last failure cause per item, so a repeat refusal is not a new WARN every pass
	// unfinished are jobs (id -> kind) that were moved into the archive while their owner could not drop its copy; the
	// next pass finishes them (joblifecycle: a repeat finishes what is left) if the settings and the job still allow it.
	// Only the pass goroutine touches it. A restart loses it harmlessly: the owner rebuilds from disk and never loads an
	// archived job.
	unfinished map[string]string
}

type flight struct {
	done  chan struct{}
	reply seam.StorageSweepReply
	err   error
}

var _ seam.StorageSweeper = (*Sweeper)(nil)

// New checks the composition and returns the sweeper. Nothing runs until Run or SweepNow.
func New(cfg Config) (*Sweeper, error) {
	switch {
	case cfg.Jobs == nil, cfg.Files == nil, cfg.Lifecycle == nil, cfg.Settings == nil:
		return nil, fmt.Errorf("storage sweep needs the jobs home, data root, job lifecycle and settings")
	}
	if cfg.Context == nil {
		cfg.Context = context.Background()
	}
	if cfg.Log == nil {
		cfg.Log = slog.Default()
	}
	if cfg.Now == nil {
		cfg.Now = time.Now
	}
	if cfg.FirstDelay <= 0 {
		cfg.FirstDelay = 3 * time.Minute
	}
	if cfg.Every <= 0 {
		cfg.Every = time.Hour
	}
	if cfg.TranscriptPause <= 0 {
		cfg.TranscriptPause = 50 * time.Millisecond
	}
	if cfg.Work == nil {
		cfg.Log.Info("storage sweep: child, DAG and goal jobs are not archived or deleted", "module", "storage", "cause", "no owner access was composed")
	}
	if cfg.Transcripts == nil {
		cfg.Log.Info("storage sweep: transcripts are not archived or deleted", "module", "storage", "cause", "no conversation store was composed")
	}
	return &Sweeper{cfg: cfg, causes: map[string]string{}, unfinished: map[string]string{}}, nil
}

// Run does the scheduled passes: the first a few minutes after start, then every hour, until ctx ends.
func (s *Sweeper) Run(ctx context.Context) {
	s.cfg.Log.Info("storage sweep scheduled", "module", "storage", "first_in_ms", s.cfg.FirstDelay.Milliseconds(), "every_ms", s.cfg.Every.Milliseconds())
	timer := time.NewTimer(s.cfg.FirstDelay)
	defer timer.Stop()
	for {
		select {
		case <-ctx.Done():
			s.waitForPass() // a pass in flight stops at its next item; the window waits for it so no store is closed under it
			return
		case <-timer.C:
			if _, err := s.sweep(ctx, "scheduled"); err != nil && ctx.Err() == nil {
				s.cfg.Log.Warn("storage sweep failed", "module", "storage", "trigger", "scheduled", "cause", err.Error(), "effect", "the next scheduled pass tries again")
			}
			timer.Reset(s.cfg.Every)
		}
	}
}

// SweepNow is the Admin "Run now" button. A pass already running is joined, never doubled.
func (s *Sweeper) SweepNow(ctx context.Context) (seam.StorageSweepReply, error) {
	return s.sweep(ctx, "run_now")
}

// sweep starts a pass on the sweeper's own context (or joins the one running) and waits for it. Only
// the wait honours ctx: a request that gives up does not cut the pass off halfway.
func (s *Sweeper) sweep(ctx context.Context, trigger string) (seam.StorageSweepReply, error) {
	s.mu.Lock()
	f := s.flight
	if f == nil {
		f = &flight{done: make(chan struct{})}
		s.flight = f
		go s.runPass(f, trigger)
	} else {
		s.cfg.Log.Info("storage sweep joined the pass already running", "module", "storage", "trigger", trigger)
	}
	s.mu.Unlock()
	select {
	case <-f.done:
		return f.reply, f.err
	case <-ctx.Done():
		return seam.StorageSweepReply{}, ctx.Err()
	}
}

func (s *Sweeper) runPass(f *flight, trigger string) {
	defer func() {
		if r := recover(); r != nil {
			f.err = fmt.Errorf("storage sweep stopped by an internal error: %v", r)
			s.cfg.Log.Error("storage sweep panicked", "module", "storage", "trigger", trigger, "cause", fmt.Sprint(r))
		}
		s.mu.Lock()
		s.flight = nil
		s.mu.Unlock()
		close(f.done)
	}()
	f.reply, f.err = s.pass(s.cfg.Context, trigger)
}

// waitForPass blocks until the pass in flight, if any, has returned.
func (s *Sweeper) waitForPass() {
	s.mu.Lock()
	f := s.flight
	s.mu.Unlock()
	if f != nil {
		<-f.done
	}
}
