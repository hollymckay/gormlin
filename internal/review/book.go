package review

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"sync"
	"sync/atomic"
	"time"

	"github.com/jeffpierce/gormlin/internal/diag"
	"github.com/jeffpierce/gormlin/internal/filestore"
	"github.com/jeffpierce/gormlin/internal/jobfiles"
	"github.com/jeffpierce/gormlin/internal/seam"
)

// Each DAG run keeps its review changesets (proposal, state, revert fields,
// run-effect journal, run-set captures) in jobs/dag/<run_id>.review, a sidecar of
// the run's job file, so archiving or deleting the run carries them along.

type proposalRow struct {
	Seq         int64           `json:"seq"`
	Principal   string          `json:"principal_id"`
	OperationID string          `json:"operation_id,omitempty"`
	ToolCallID  string          `json:"tool_call_id,omitempty"`
	Identity    json.RawMessage `json:"identity,omitempty"`
	OriginKind  string          `json:"origin_kind"`
	Proposal    Proposal        `json:"proposal"`
	// onFile: the file contents and diff rows are only in the run's review
	// file (book_contents.go). Unset while a new proposal is not yet written.
	onFile bool
}

type actionRow struct {
	Task       string    `json:"task_id"`
	Command    string    `json:"command_id"`
	Principal  string    `json:"principal_id"`
	ProposalID string    `json:"proposal_id"`
	RunID      string    `json:"run_id"`
	Action     string    `json:"action"`
	Request    string    `json:"request"`
	State      string    `json:"state"`
	Receipt    string    `json:"receipt"`
	Error      string    `json:"error,omitempty"`
	CreatedAt  time.Time `json:"created_at"`
	UpdatedAt  time.Time `json:"updated_at"`
}

type captureRow struct {
	Principal  string `json:"principal_id"`
	Command    string `json:"command_id"`
	ProposalID string `json:"proposal_id"`
	Receipt    string `json:"receipt"`
	RunID      string `json:"run_id"`
}

type runFile struct {
	Proposals []*proposalRow `json:"proposals"`
	Actions   []*actionRow   `json:"actions"`
	Captures  []*captureRow  `json:"captures,omitempty"`
}

// book holds runs with pending effects and runs requested since startup.
// The pending set and loaded rows are mutated only under mu, with
// every touched run rewritten before the mutating call returns. File contents
// and diff rows stay in the sidecars (book_contents.go).
type book struct {
	mu        sync.Mutex
	jobs      *jobfiles.Store
	files     *filestore.Store // holds the changes proposed from conversations (book_chat.go)
	log       *slog.Logger
	runs      map[string]struct{}
	seq       int64
	proposals []*proposalRow
	actions   []*actionRow
	captures  []*captureRow
	dirty     map[string]struct{}
	// changes counts runs written, attempted, loaded or let go (ReviewChanges,
	// read without mu so a reader never waits for a load); written counts
	// review files written under the current lock, published as a DAG job's
	// sidecar change once the lock is released.
	changes atomic.Uint64
	written int
	pushes  reviewPushes // the runs to push once the lock is released (state_push.go)
	// gate holds requests until Host.Load has recovered pending effects (load_gate.go);
	// synced/stamp say loaded runs are still active as of that archive stamp.
	pending       map[string]pendingRun
	notify        func()
	gate          loadGate
	synced        bool
	stamp         jobfiles.ArchiveStamp
	stats         loadStats
	resyncFailing diag.Transition
}

func newBook(jobs *jobfiles.Store, log *slog.Logger) *book {
	return &book{jobs: jobs, log: log, dirty: map[string]struct{}{}, runs: map[string]struct{}{}}
}

// with runs fn with the book locked and in step with the active folder; any
// run fn marked dirty is written before with returns, and a failed write is
// returned to the caller. It waits for the load first (load_gate.go).
func (b *book) with(fn func() error) error {
	if err := b.gate.await(context.Background(), "", innerWaitBound, b.log); err != nil {
		return err
	}
	return b.locked(fn)
}

// locked is with without the load gate: the load itself runs here.
func (b *book) locked(fn func() error) error {
	b.mu.Lock()
	defer b.unlock()
	if err := b.sync(); err != nil {
		return err
	}
	err := fn()
	if flushErr := b.flush(); flushErr != nil && err == nil {
		err = flushErr
	}
	return err
}

func (b *book) flush() error {
	var first error
	for run := range b.dirty {
		// The run's rows in memory changed whether or not the write below lands.
		b.changed(run)
		held := []*proposalRow{}
		file := runFile{Actions: []*actionRow{}}
		for _, p := range b.proposals {
			if string(p.Proposal.RunID) == run {
				held = append(held, p)
			}
		}
		for _, a := range b.actions {
			if a.RunID == run {
				file.Actions = append(file.Actions, a)
			}
		}
		for _, c := range b.captures {
			if c.RunID == run {
				file.Captures = append(file.Captures, c)
			}
		}
		var err error
		if file.Proposals, err = b.whole(held...); err == nil {
			err = b.retainRun(run, file)
		}
		if err != nil {
			b.log.Error("review run sidecar write failed", "module", "review", "run_id", run, "cause", err.Error(), "effect", "review run not retained")
			if first == nil {
				first = fmt.Errorf("review: retain run %s: %w", run, err)
			}
			continue
		}
		for _, p := range held {
			p.letGo()
		}
		delete(b.dirty, run)
		b.runs[run] = struct{}{}
		b.written++
		b.log.Debug("review run sidecar written", "module", "review", "run_id", run, "proposals", len(file.Proposals), "actions", len(file.Actions), "recovery_pending", b.pending[run].Recover, "shown", b.pending[run].Shown)
	}
	return first
}

// errNotFound reports that the requested proposal, run or action is not in the book.
var errNotFound = errors.New("review: not found")

func (b *book) addProposal(row *proposalRow) {
	b.seq++
	row.Seq = b.seq
	b.proposals = append(b.proposals, row)
	b.dirty[string(row.Proposal.RunID)] = struct{}{}
}

func (b *book) addAction(a actionRow) (*actionRow, error) {
	p, err := b.proposal(a.ProposalID, "")
	if err != nil {
		return nil, fmt.Errorf("review: action names no retained proposal: %w", err)
	}
	a.RunID = string(p.Proposal.RunID)
	if a.Receipt == "" {
		a.Receipt = "{}"
	}
	now := time.Now().UTC()
	a.CreatedAt, a.UpdatedAt = now, now
	b.actions = append(b.actions, &a)
	b.dirty[a.RunID] = struct{}{}
	return &a, nil
}

// setAction settles an action; an empty receipt keeps the retained one.
func (b *book) setAction(a *actionRow, state, receipt, cause string) {
	a.State, a.Error, a.UpdatedAt = state, cause, time.Now().UTC()
	if receipt != "" {
		a.Receipt = receipt
	}
	b.dirty[a.RunID] = struct{}{}
}

// move changes a proposal's state and bumps its revision.
func (b *book) move(p *proposalRow, state string) {
	p.Proposal.State = state
	p.Proposal.Revision++
	b.dirty[string(p.Proposal.RunID)] = struct{}{}
	b.log.Debug("review proposal state", "module", "review", "proposal_id", p.Proposal.ID, "state", state, "revision", p.Proposal.Revision)
}

func (b *book) addCapture(c captureRow) {
	b.captures = append(b.captures, &c)
	b.dirty[c.RunID] = struct{}{}
}

func (b *book) capture(principal, command string) *captureRow {
	for _, c := range b.captures {
		if c.Command == command {
			return c
		}
	}
	return nil
}

func (b *book) identity(p *proposalRow) (seam.DAGWorkerIdentity, error) {
	var id seam.DAGWorkerIdentity
	if json.Unmarshal(p.Identity, &id) != nil {
		return id, errors.New("review: retained proposing identity is invalid")
	}
	return id, nil
}

// dropAction removes an action that was admitted but whose delivery failed.
func (b *book) dropAction(task string) {
	for i, a := range b.actions {
		if a.Task == task {
			b.actions = append(b.actions[:i], b.actions[i+1:]...)
			b.dirty[a.RunID] = struct{}{}
			return
		}
	}
}
