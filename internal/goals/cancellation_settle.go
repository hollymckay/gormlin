package goals

import (
	"context"

	"github.com/jeffpierce/gormlin/internal/seam"
)

func cancellationPending(state string) bool {
	return state == "dispatch_pending" || state == "requested"
}

// PendingGoalCancellations lists, from the goal files in their append order,
// every stop cancellation still dispatch_pending or requested that a previous
// process recorded (a boot epoch other than this one, or none; boot_epoch.go):
// that process ended before it observed the cancel. A Stop made by this
// process is still being observed by it and is not listed.
func (s *Store) PendingGoalCancellations(ctx context.Context) ([]seam.GoalCancellationObservation, error) {
	goals, err := s.recovering(ctx, oweCancellation, "cancellations")
	if err != nil {
		return nil, err
	}
	var out []seam.GoalCancellationObservation
	thisProcess, unstamped := 0, 0
	for _, g := range goals {
		for _, c := range g.body.Cancellations {
			switch {
			case !cancellationPending(c.State):
			case !s.fromPreviousProcess(c.BootEpoch):
				thisProcess++
			default:
				if c.BootEpoch == "" {
					unstamped++
				}
				out = append(out, c)
			}
		}
	}
	s.logEvent("goal pending stop cancellations ordered by boot epoch", "receipt", true, "boot_epoch", s.epoch, "ordered_by", "boot_epoch",
		"previous_process_pending", len(out), "previous_process_pending_without_epoch", unstamped, "this_process_pending_skipped", thisProcess,
		"rule", unstampedRule, "effect", "previous-process cancellations are settled now; this process's own Stops settle when their operations end")
	return out, nil
}

// settleReceiptCancellations moves a stop receipt's cancellation label from
// pending to observed once every cancellation recorded for its operations has
// a result. It never touches a receipt that still has one pending.
func settleReceiptCancellations(g *goal) {
	for i := range g.body.Receipts {
		r := &g.body.Receipts[i]
		if r.Cancellation != "cancellation_dispatch_pending" {
			continue
		}
		pending := false
		for _, ref := range r.OperationRefs {
			for _, c := range g.body.Cancellations {
				pending = pending || c.OperationID == ref.OperationID && cancellationPending(c.State)
			}
		}
		if !pending {
			r.Cancellation = "cancellation_observed"
		}
	}
}
