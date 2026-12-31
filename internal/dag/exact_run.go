package dag

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"reflect"
	"time"

	"github.com/jeffpierce/gormlin/internal/jobfiles"
	"github.com/jeffpierce/gormlin/internal/seam"
)

// exactRun reads the same active file for target selection, stop producer
// authority, and the saved fence. Callers ordering a write hold runLock.
func (s *Store) exactRun(id seam.OpaqueID) (*runDoc, jobfiles.Job, error) {
	jobs, err := s.jobs()
	if err != nil {
		return nil, jobfiles.Job{}, err
	}
	job, err := jobs.ReadActiveExact(string(id))
	if jobfiles.IsMissing(err) || err == nil && job.Kind != kindDAG {
		return nil, jobfiles.Job{}, invalid("run_missing", "The DAG run does not exist.")
	}
	if err != nil {
		return nil, jobfiles.Job{}, err
	}
	run, err := decodeRun(job)
	return run, job, err
}

func decodeRun(job jobfiles.Job) (*runDoc, error) {
	var run runDoc
	if err := json.Unmarshal(job.Body, &run); err != nil {
		return nil, fmt.Errorf("decode DAG run %s: %w", job.ID, err)
	}
	if run.RunID == "" || string(run.RunID) != job.ID || string(run.Parent.ConversationID) != job.Owner.ConversationID ||
		string(run.Parent.StandingAgentID) != job.Owner.StandingAgentID {
		return nil, fmt.Errorf("DAG run %s does not match its envelope identity", job.ID)
	}
	for _, h := range run.Holds {
		if h == nil {
			return nil, fmt.Errorf("DAG run %s has a missing hold", job.ID)
		}
	}
	for _, c := range run.Cancels {
		if c == nil {
			return nil, fmt.Errorf("DAG run %s has a missing cancel", job.ID)
		}
	}
	for _, task := range run.Tasks {
		if task == nil {
			return nil, fmt.Errorf("DAG run %s has a missing task", job.ID)
		}
		for _, attempt := range task.Attempts {
			if attempt == nil {
				return nil, fmt.Errorf("DAG run %s has a missing attempt", job.ID)
			}
		}
	}
	return &run, nil
}

// beginExactRunWrite must precede runLock: an in-flight placement can call
// back into the DAG owner to publish its projection under that lock.
func (s *Store) beginExactRunWrite(id seam.OpaqueID) (func(), error) {
	jobs, err := s.jobs()
	if err != nil {
		return nil, err
	}
	return jobs.BeginOwnerOperation(context.Background(), string(id))
}

// persistExactRun compares and replaces the exact active envelope under the
// caller's placement owner and runLock. Read back only after a failed write.
func (s *Store) persistExactRun(expected jobfiles.Job, run *runDoc, notices *[]func(), publish bool) (attempted bool, err error) {
	return s.persistExactRunWait(expected, run, notices, publish, nil)
}

// persistExactRunWait is persistExactRun for a control fence (wait non-nil),
// which waits out a busy jobs-home lock instead of failing (run_fence_wait.go).
func (s *Store) persistExactRunWait(expected jobfiles.Job, run *runDoc, notices *[]func(), publish bool, wait *fenceWait) (attempted bool, err error) {
	started := time.Now()
	outcome := "refused"
	var write *runWriteAttempt
	defer func() {
		if write != nil {
			*notices = append(*notices, write.pin.Close)
			if write.notice != nil {
				*notices = append(*notices, write.notice)
			}
		}
		elapsed := time.Since(started).Milliseconds()
		cause := ""
		if err != nil {
			cause = diagnosticCause(err)
		}
		*notices = append(*notices, func() {
			s.log.Info("DAG exact run save", "module", "dag", "receipt", true, "run_id", expected.ID,
				"outcome", outcome, "elapsed_ms", elapsed, "cause", cause)
		})
	}()

	jobs, err := s.jobs()
	if err != nil {
		return false, err
	}
	body, err := json.Marshal(run)
	if err != nil {
		return false, err
	}
	next := expected
	next.RecoveryPending = recoveryPending(run)
	next.Body = body
	next.State = envelopeState(run)
	next.Cause = runCause(run, next.State)

	// The caller already obtained this preimage and qualified any live-only
	// fields. Keep those fields in the caller's projection and let the
	// pinned writer compare the envelope and placement in one operation.
	pin, err := jobs.BeginFinalization(expected.ID)
	if err != nil {
		return false, err
	}
	write = &runWriteAttempt{store: jobs, pin: pin, expected: expected, prepared: jobfiles.PrepareActiveReplacement(next)}
	ctx := context.Background()
	var projection *runDoc
	if publish {
		projection = run
	}
	outcome = "writer_panicked"
	matched, entered, err := s.writeFenceAttempt(ctx, write, wait, notices)
	if matched {
		outcome = "saved"
		return false, s.publishConfirmedRun(ctx, projection, nil)
	}
	if !entered {
		outcome = "refused"
		if err == nil || errors.Is(err, jobfiles.ErrFinalizationChanged) {
			outcome = "changed"
			return false, conflict("run_changed", "The active run changed before the fence could be saved.")
		}
		return false, err
	}

	observed, readErr := jobs.ReadActiveExact(expected.ID)
	outcome = "unconfirmed"
	switch {
	case readErr == nil && sameExactEnvelope(observed, write.prepared):
		// Readback alone cannot settle an error during a file sync. Confirm
		// the prepared envelope, then publish under its original pin.
		confirmed, confirmErr := jobs.ConfirmActiveReplacement(ctx, write.prepared)
		readErr = confirmErr
		if confirmed && readErr == nil {
			readErr = s.publishConfirmedRun(ctx, projection, pin)
			if readErr == nil {
				outcome = "landed"
				return false, nil
			}
		}
	case readErr == nil && sameExactEnvelope(observed, expected):
		outcome = "not_landed"
	}
	return outcome == "unconfirmed", errors.Join(err, readErr)
}

func (s *Store) publishConfirmedRun(ctx context.Context, run *runDoc, pin *jobfiles.FinalizationPin) error {
	if run != nil {
		s.mu.Lock()
		defer s.mu.Unlock()
	}
	if pin != nil {
		release, err := pin.TryCommit(ctx)
		if err != nil {
			return err
		}
		defer release()
	}
	if run != nil {
		s.putRunLocked(run.RunID, run)
	}
	return nil
}

func sameExactEnvelope(observed, expected jobfiles.Job) bool {
	var body bytes.Buffer
	if json.Compact(&body, observed.Body) != nil {
		return false
	}
	var want bytes.Buffer
	if json.Compact(&want, expected.Body) != nil || !bytes.Equal(body.Bytes(), want.Bytes()) {
		return false
	}
	observed.Body, expected.Body = nil, nil
	return reflect.DeepEqual(observed, expected)
}

// Host-only fields do not survive JSON. Carry only those coordinates and
// content flags across writes, not the pending input or recovery tool call.
type attemptHost struct {
	pending *seam.ChildCreateCommand
	actor   *seam.LiveControlActor
}

func hostContent(c seam.Content) seam.Content {
	out := seam.Content{Blocks: make([]seam.ContentBlock, len(c.Blocks))}
	for i, b := range c.Blocks {
		out.Blocks[i].HostPromptMetadata = b.HostPromptMetadata
		out.Blocks[i].HostGoalControlMetadata = b.HostGoalControlMetadata
		if t := b.ToolResult; t != nil {
			out.Blocks[i].ToolResult = &seam.ToolResult{EndTurn: t.EndTurn, Content: hostContent(t.Content)}
		}
	}
	return out
}

func liveRunHeader(run *runDoc) *runRow {
	row := runHeader(run)
	for _, task := range run.Tasks {
		for _, a := range task.Attempts {
			var host attemptHost
			if p := a.AdmissionPending; p != nil {
				host.pending = &seam.ChildCreateCommand{OriginalAttachment: p.OriginalAttachment, Input: hostContent(p.Input)}
			}
			if n := a.NativeRetry; n != nil && n.Recovery != nil {
				actor := n.Recovery.Actor
				host.actor = &seam.LiveControlActor{DAG: actor.DAG}
				host.actor.Origin.Endpoint = actor.Origin.Endpoint
			}
			if host.pending == nil && host.actor == nil {
				continue
			}
			if row.live == nil {
				row.live = make(map[seam.OpaqueID]attemptHost)
			}
			row.live[a.ID] = host
		}
	}
	return row
}

func (s *Store) readIndexedRun(id seam.OpaqueID, row *runRow) (*runDoc, jobfiles.Job, error) {
	run, job, err := s.exactRun(id)
	if err != nil || row == nil || len(row.live) == 0 {
		return run, job, err
	}
	for aid, host := range row.live {
		_, a := run.attempt(aid)
		if run.Revision != row.Revision || a == nil || host.pending != nil && a.AdmissionPending == nil || host.actor != nil && (a.NativeRetry == nil || a.NativeRetry.Recovery == nil) {
			return nil, jobfiles.Job{}, conflict("run_projection_changed", "The active run differs from its live admission record.")
		}
		if p := host.pending; p != nil {
			a.AdmissionPending.OriginalAttachment = p.OriginalAttachment
			if err := copyPendingContentHostFields(p.Input, &a.AdmissionPending.Input); err != nil {
				return nil, jobfiles.Job{}, err
			}
		}
		if actor := host.actor; actor != nil {
			a.NativeRetry.Recovery.Actor.DAG = actor.DAG
			a.NativeRetry.Recovery.Actor.Origin.Endpoint = actor.Origin.Endpoint
		}
	}
	return run, job, nil
}
