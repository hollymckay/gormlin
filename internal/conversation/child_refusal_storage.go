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
	epoch seam.OpaqueID
	high  int64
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

// retainedRefusals reads a placement-locked snapshot of active and archived
// jobs without silently skipping unreadable evidence. It walks the child kind
// once (retained_scan.go), decodes each relevant file as far as its refusal
// rows, and holds no child body, so the snapshot costs the rows and not the
// bytes it read.
func (s *Store) retainedRefusals(ctx context.Context) ([]seam.ChildResultCaptureRefusal, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	var children []refusedChild
	_, _, err := s.homes.Jobs.ScanRetainedKind(ctx, childJobKind, func(e jobfiles.RetainedEntry) error {
		if e.Problem != "" {
			// The strict refusal the listing this replaced returned (jobfiles
			// retained_list.go): damaged evidence must never read as absence.
			name := e.ID
			if name == "" {
				name = "(invalid file name)"
			}
			return fmt.Errorf("jobfiles: retained envelope %s is %s: %w", name, e.Problem, e.Err)
		}
		if e.Job.Kind != childJobKind {
			return nil
		}
		var rec childOriginRecord
		if err := json.Unmarshal(e.Job.Body, &rec); err != nil {
			slog.Default().Warn("child capture failures: a child job could not be read; it is passed over", "module", string(seam.ModuleConversation),
				"job_id", e.Job.ID, "cause", err.Error())
			return nil
		}
		if len(rec.CaptureRefusals) == 0 {
			return nil
		}
		children = append(children, refusedChild{createdAt: e.Job.CreatedAt, id: e.Job.ID, refusals: rec.CaptureRefusals})
		return nil
	})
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
	all, err := s.retainedRefusals(ctx)
	if err != nil {
		return out, false, err
	}
	a := refusalAuthorityLocked(root)
	for _, existing := range all {
		if existing.Sequence > a.high {
			a.high = existing.Sequence
		}
	}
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
	var saved *seam.ChildResultCaptureRefusal
	for i := range all {
		existing := &all[i]
		if existing.ChildWorkOriginID == command.ChildWorkOriginID && existing.Source.Kind == command.Source.Kind && existing.Source.ReceiptID == command.Source.ReceiptID {
			saved = existing
		}
	}
	if saved != nil {
		return *saved, false, nil
	}
	if a.high == int64(^uint64(0)>>1) {
		return out, false, fmt.Errorf("child capture failure sequence is exhausted")
	}
	out.Sequence = a.high + 1
	rec.CaptureRefusals = append(rec.CaptureRefusals, out)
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
