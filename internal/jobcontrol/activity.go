package jobcontrol

import (
	"context"
	"errors"
	"sort"
	"time"

	"github.com/jeffpierce/gormlin/internal/seam"
)

// ReadActiveCommandJobs snapshots the authority-owned live map. It deliberately
// avoids process/capture pointers; those are worker-owned and not synchronized
// for aggregate readers. Durable terminal rows are checked by the caller after
// this sample so settlement wins races with this observation.
func (a *Authority) ReadActiveCommandJobs(ctx context.Context) (seam.CommandJobActivitySnapshot, error) {
	if err := ctx.Err(); err != nil {
		return seam.CommandJobActivitySnapshot{}, err
	}
	now := time.Now().UTC()
	a.mu.Lock()
	closing := a.closing.Load()
	items := make([]seam.CommandJobActivity, 0, len(a.live))
	for _, e := range a.live {
		job := e.job
		items = append(items, seam.CommandJobActivity{
			JobTarget: job.JobTarget, Owner: job.Owner,
			HostID:      job.Producer.HostID,
			OperationID: job.Producer.OperationID, StandingAgentID: job.Producer.StandingAgentID,
			ConversationID:   job.Producer.ConversationID,
			WorkingDirectory: job.Command.ResolvedWorkdir,
			ProcessComplete:  e.processComplete.Load(), Shutdown: e.shutdown.Load(),
		})
	}
	a.mu.Unlock()
	sort.Slice(items, func(i, j int) bool {
		if items[i].JobID == items[j].JobID {
			return items[i].JobAttemptID < items[j].JobAttemptID
		}
		return items[i].JobID < items[j].JobID
	})
	return seam.CommandJobActivitySnapshot{
		Jobs: items, ObservedAt: now, Available: !closing,
		Closing: closing, Truncated: false,
	}, nil
}

var _ seam.CommandJobActivityReader = (*Authority)(nil)

// CancelForAttempt stops the commands a Jobs attempt's worker left running.
func (a *Authority) CancelForAttempt(ctx context.Context, endpoint seam.SurfaceEndpoint, attempt seam.OpaqueID) error {
	var left []seam.JobTarget
	a.mu.Lock()
	for target, e := range a.live {
		if up := e.job.Producer.Upstream; up != nil && up.AttemptID == attempt {
			left = append(left, target)
		}
	}
	a.mu.Unlock()
	var failed error
	for _, target := range left {
		_, err := a.Cancel(ctx, seam.JobCancelCommand{JobTarget: target, CommandID: seam.NewOpaqueID(), Actor: seam.JobControlActor{Endpoint: endpoint}})
		failed = errors.Join(failed, err)
	}
	return failed
}
