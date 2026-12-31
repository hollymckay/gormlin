package conversation

import (
	"context"
	"encoding/json"
	"fmt"
	"log/slog"
	"sort"
	"time"

	"github.com/jeffpierce/gormlin/internal/jobfiles"
	"github.com/jeffpierce/gormlin/internal/seam"
)

// refusalAuthorities is protected by childJobMu. The epoch prevents a cursor
// from an earlier process from silently skipping facts after job deletion.
var refusalAuthorities = map[string]*refusalAuthority{}

type refusalAuthority struct {
	epoch       seam.OpaqueID
	high, limit int64
}

func refusalAuthorityLocked(root string) *refusalAuthority {
	a := refusalAuthorities[root]
	if a == nil {
		a = &refusalAuthority{epoch: seam.NewOpaqueID()}
		refusalAuthorities[root] = a
	}
	return a
}

// refusedChild is what retainedRefusals keeps of one child job that recorded a
// capture failure: the ordering key its envelope contributes and its rows. The
// job body itself is not kept; the scan decodes each file once and drops it.
type refusedChild struct {
	createdAt time.Time
	id        string
	refusals  []seam.ChildResultCaptureRefusal
}

// retainedRefusals reads the chat's candidate jobs across both homes. Without
// a parent the strict inventory reader returns all refusals in retained order.
func (s *Store) retainedRefusals(ctx context.Context, parent ...seam.OpaqueID) ([]seam.ChildResultCaptureRefusal, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	var children []refusedChild
	visit := func(e jobfiles.RetainedEntry) error {
		if e.Problem != "" {
			// The strict refusal the listing this replaced returned: damaged evidence must never read as absence.
			return jobfiles.RetainedProblemError(e)
		}
		if e.Job.Kind != childJobKind {
			return nil
		}
		var rec childOriginRecord
		if err := json.Unmarshal(e.Job.Body, &rec); err != nil {
			if len(parent) > 0 {
				return fmt.Errorf("read refusal candidate %s: %w", e.ID, err)
			}
			slog.Default().Warn("child capture failures: a child job could not be read; it is passed over", "module", string(seam.ModuleConversation),
				"job_id", e.Job.ID, "cause", err.Error())
			return nil
		}
		if len(parent) > 0 && string(rec.Admission.WorkOriginID) != e.ID {
			return fmt.Errorf("refusal candidate %s has a conflicting origin", e.ID)
		}
		if len(rec.CaptureRefusals) == 0 {
			return nil
		}
		children = append(children, refusedChild{createdAt: e.Job.CreatedAt, id: e.Job.ID, refusals: rec.CaptureRefusals})
		return nil
	}
	var err error
	if len(parent) == 0 {
		_, _, err = s.homes.Jobs.ScanRetainedKind(ctx, childJobKind, visit)
	} else {
		// The chat's refusal page includes archived assignments. A candidate ID is
		// never evidence of a refusal: check the saved rows in that exact job.
		var origins []seam.OpaqueID
		origins, err = s.childPointers("refusal", parent[0])
		if err == nil {
			for _, origin := range origins {
				if err = ctx.Err(); err != nil {
					break
				}
				job, archived, readErr := s.homes.Jobs.ReadRetainedKindExact(childJobKind, string(origin))
				if readErr == jobfiles.ErrRetainedEnvelopeMissing {
					continue
				}
				if readErr != nil {
					err = readErr
					break
				}
				if err = visit(jobfiles.RetainedEntry{ID: job.ID, Job: job, Archived: archived}); err != nil {
					break
				}
			}
		}
	}
	if err != nil {
		if ctxErr := ctx.Err(); ctxErr != nil {
			return nil, ctxErr
		}
		return nil, fmt.Errorf("read retained child capture failures: %w", err)
	}
	// The first refusal saved for an id wins, taken in the order a retained list
	// of these jobs sorts them (jobfiles sortJobs: creation time, then job id).
	sort.Slice(children, func(i, j int) bool {
		if !children[i].createdAt.Equal(children[j].createdAt) {
			return children[i].createdAt.Before(children[j].createdAt)
		}
		return children[i].id < children[j].id
	})
	var all []seam.ChildResultCaptureRefusal
	ids := map[seam.OpaqueID]bool{}
	for _, child := range children {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		for _, r := range child.refusals {
			if ids[r.RefusalID] {
				continue
			}
			ids[r.RefusalID] = true
			all = append(all, r)
		}
	}
	sort.Slice(all, func(i, j int) bool { return all[i].Sequence < all[j].Sequence })
	return all, nil
}

// originRefusals reads the capture failures saved on one child's own job,
// the only place a refusal for that child is kept.
func (s *Store) originRefusals(origin seam.OpaqueID) ([]seam.ChildResultCaptureRefusal, error) {
	job, _, err := s.homes.Jobs.ReadRetained(string(origin))
	if err != nil {
		return nil, fmt.Errorf("read child capture failures: %w", err)
	}
	var rec childOriginRecord
	if job.Kind != childJobKind || json.Unmarshal(job.Body, &rec) != nil {
		return nil, fmt.Errorf("child assignment %s could not be read", origin)
	}
	return rec.CaptureRefusals, nil
}

func savedCaptureRefusal(rows []seam.ChildResultCaptureRefusal, command seam.ChildResultCaptureCommand) *seam.ChildResultCaptureRefusal {
	var saved *seam.ChildResultCaptureRefusal
	for i := range rows {
		existing := &rows[i]
		if existing.ChildWorkOriginID == command.ChildWorkOriginID && existing.Source.Kind == command.Source.Kind && existing.Source.ReceiptID == command.Source.ReceiptID && (saved == nil || existing.Sequence >= saved.Sequence) {
			saved = existing
		}
	}
	return saved
}

func (s *Store) persistCaptureRefusal(ctx context.Context, producer seam.WorkProducerIdentity, command seam.ChildResultCaptureCommand, out seam.ChildResultCaptureRefusal) (seam.ChildResultCaptureRefusal, bool, error) {
	ctx, flush := stateNotificationScope(ctx)
	defer flush()
	root, err := s.childCapturePendingRoot()
	if err != nil {
		return out, false, err
	}
	childJobMu.Lock()
	var notify func()
	defer func() {
		childJobMu.Unlock()
		if notify != nil {
			finishAfterStateNotifications(ctx, notify)
		}
	}()
	a := refusalAuthorityLocked(root)
	job, _, err := s.homes.Jobs.ReadRetained(string(command.ChildWorkOriginID))
	if err != nil {
		return out, false, fmt.Errorf("read child assignment for capture failure: %w", err)
	}
	var rec childOriginRecord
	if job.Kind != childJobKind {
		return out, false, fmt.Errorf("child capture failure: job %s has kind %q, not %q", job.ID, job.Kind, childJobKind)
	}
	if err = json.Unmarshal(job.Body, &rec); err != nil {
		return out, false, fmt.Errorf("child capture failure: decode child assignment %s: %w", job.ID, err)
	}
	// A failure already saved for this source is the answer; the newest one wins.
	for _, r := range rec.CaptureRefusals {
		a.high = max(a.high, r.Sequence)
	}
	saved := savedCaptureRefusal(rec.CaptureRefusals, command)
	if saved != nil {
		return *saved, false, nil
	}
	if a.high == int64(^uint64(0)>>1) {
		return out, false, fmt.Errorf("child capture failure sequence is exhausted")
	}
	if a.high >= a.limit {
		first, last, err := s.reserveChildSequence(a.high, true)
		if err != nil {
			return out, false, err
		}
		a.high, a.limit = first-1, last
	}
	out.Sequence = a.high + 1
	pointers := childPointers{}
	pointers.add("refusal", out.ParentConversationID, out.ChildWorkOriginID)
	if err := pointers.save(s.homes.Files); err != nil {
		return out, false, err
	}
	rec.CaptureRefusals = append(rec.CaptureRefusals, out)
	rec.collapseResultRows()
	job.RecoveryPending = childRecoveryPending(job, rec)
	job.Body, err = json.Marshal(rec)
	if err != nil {
		return out, false, fmt.Errorf("encode child capture failure: %w", err)
	}
	if err = ctx.Err(); err != nil {
		return out, false, err
	}
	// A failed replacement may have written this sequence. Keep the high-water
	// mark even when acknowledgement is uncertain; a gap is safe to skip.
	a.high = out.Sequence
	if err = s.homes.Jobs.WriteDeferred(job, &notify); err != nil {
		return out, false, fmt.Errorf("save child capture failure: %w", err)
	}
	return out, true, nil
}
