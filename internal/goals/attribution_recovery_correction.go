package goals

import (
	"time"

	"github.com/jeffpierce/gormlin/internal/seam"
)

// qualifyPriorAttribution preserves memberships and prior receipts. A later
// independently justified link can be deduplicated without a durable source
// record, so even a disproved attribution cannot prove that its membership is
// unsupported. Mark it unallocated and record exact supersession when proven.
//
// An attribution recovery made is read from the membership itself: OriginID and
// SourceOperationID name the child origin and the child operation whose usage
// it took the attempt to be (repairGoalUsageMembership). A membership with no
// source operation was attributed some other way and is not a recovery claim.
func qualifyPriorAttribution(g *goal, verified seam.GoalUsageAttributionRepair) bool {
	changed := false
	for _, m := range g.body.Memberships {
		if m.OriginID != verified.Candidate.WorkOriginID || m.SourceOperationID == "" || m.SourceOperationID == verified.Source.OperationID {
			continue
		}
		correction := seam.GoalUsageAttributionRepair{Candidate: verified.Candidate, Source: verified.Source, AttemptID: m.AttemptID,
			Disposition: "superseded", Cause: "previous recovery selected a different child operation", ObservedAt: verified.ObservedAt}
		if !hasRepairObservation(g, correction) {
			g.body.Repairs = append(g.body.Repairs, correction)
			changed = true
		}
		if markAttributionUnallocated(g, m.AttemptID, "previous recovery selected a different child operation; independent attribution is unproven", verified.ObservedAt) {
			changed = true
		}
	}
	return changed
}

func markAttributionUnallocated(g *goal, attempt seam.OpaqueID, reason string, at time.Time) bool {
	for _, item := range g.body.Unallocated {
		if item.AttemptID == attempt {
			return false
		}
	}
	g.body.Unallocated = append(g.body.Unallocated, unallocatedRecord{AttemptID: attempt, Reason: reason, ObservedAt: at})
	return true
}
