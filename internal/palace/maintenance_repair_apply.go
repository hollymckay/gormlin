package palace

// maintenance_repair_apply.go — the one atomic write of RepairPalace: clone the
// snapshot, apply every eligible add-only change together, swap the pointer,
// persist, and invalidate the cache if persistence needs reconciliation. The live
// snapshot is never mutated before persistence. A target whose updated_at moved
// since the plan is a NAMED stale skip inside an otherwise successful command,
// never a silent overwrite.

import (
	"context"
	"fmt"
	"time"

	"github.com/jeffpierce/gormlin/internal/seam"
)

func (m *MaintenanceService) repairApply(ctx context.Context, in seam.PalaceMaintenanceRepairRequest,
	plan maintenanceRepairPlan, generation Generation, writer seam.WriterStamp) (seam.PalaceMaintenanceRepairReceipt, error) {
	if err := ctx.Err(); err != nil {
		return seam.PalaceMaintenanceRepairReceipt{}, err
	}
	receipt := plan.receipt(in)
	now := time.Now().UTC()

	hold := m.store.lockFor("maintenance_repair", in.Database)
	engine, err := m.store.readExistingEngineLocked(in.Database)
	if err != nil {
		hold.unlock()
		m.log.Warn("palace maintenance repair: database unreadable", "module", "palace", "effect", "no repair was applied", "op", "maintenance_repair",
			"db", in.Database, "error", err)
		return seam.PalaceMaintenanceRepairReceipt{}, projectionUnavailable(
			"The named Palace database is unavailable.", CauseProjectionUnavailable)
	}
	if engine.GraphRevision != generation.GraphRevision {
		m.log.Info("palace maintenance repair snapshot moved; checking planned targets", "module", "palace",
			"op", "maintenance_repair", "db", in.Database, "planned_graph_revision", generation.GraphRevision,
			"current_graph_revision", engine.GraphRevision, "cause", "snapshot_graph_revision_changed",
			"effect", "each target is rechecked before any change", "receipt", true)
	}
	candidate := cloneSnapshot(engine)
	repaired := []int64{}
	targets := make([]seam.PalaceMaintenanceRepairTarget, 0, len(plan.targets))
	for _, planned := range plan.targets {
		target := planned
		if target.Disposition != seam.PalaceMaintenanceDispositionWouldRepair {
			targets = append(targets, target)
			continue
		}
		current := candidate.Memories[target.MemoryID]
		switch {
		case current == nil:
			target.Disposition, target.Reason = seam.PalaceMaintenanceDispositionNotFound,
				"the memory is no longer in the database"
			receipt.Skipped++
		case current.UpdatedAt.UTC().Format(time.RFC3339Nano) != target.ObservedUpdated:
			target.Disposition, target.Reason = seam.PalaceMaintenanceDispositionStale,
				"the memory changed while the repair was planned; nothing was overwritten"
			receipt.Stale++
		case current.Subject != "":
			target.Disposition, target.Reason = seam.PalaceMaintenanceDispositionSkipped,
				"subject is not empty — repair_subjects only fills an empty subject, never overwrites one"
			receipt.Skipped++
		default:
			updated := detached(*current)
			updated.Subject = target.ProposedSubject
			updated.SourceContext = maintenanceRepairMarker(updated.SourceContext, now)
			updated.UpdatedAt, updated.UpdatedBy = now, stampPtr(writer)
			// The old vector described the old text; clear it (and its model
			// stamp) rather than leave it claiming to describe the new subject.
			// Admit the new revision to the durable automatic index queue.
			updated.Vector, updated.PieceVectors = nil, nil
			updated.EmbedModel, updated.EmbedModelVersion, updated.EmbedModelDigest = "", "", ""
			candidate.Memories[updated.ID] = &updated
			queueAutoEmbed(candidate, in.Database, updated)
			target.Reason = "subject repaired; automatic embedding queued"
			target.Disposition = seam.PalaceMaintenanceDispositionRepaired
			receipt.Repaired++
			repaired = append(repaired, updated.ID)
		}
		targets = append(targets, target)
	}
	receipt.Targets = targets
	cite, err := m.store.stageCitationSnapshotLocked(in.Database, engine, candidate, repaired, now, writer)
	if err != nil {
		hold.unlock()
		return seam.PalaceMaintenanceRepairReceipt{}, err
	}

	m.store.engines[in.Database] = candidate
	if err := m.store.checkpointLocked(in.Database, "maintenance_repair"); err != nil {
		delete(m.store.engines, in.Database)
		owner := m.store.autoIndex
		hold.unlock()
		if owner != nil {
			owner.wakeAuto(in.Database)
		}
		m.authority.Discard(in.Database)
		m.log.Error("palace maintenance repair: persist failed", "module", "palace", "effect", "save failed; cached state discarded so the next read loads the file", "op", "maintenance_repair",
			"db", in.Database, "error", err)
		return seam.PalaceMaintenanceRepairReceipt{}, projectionError(seam.CodeCommitConflict,
			seam.PhaseCommit, seam.RetrySafeNow,
			"Check which Palace changes were saved before retrying the repair: "+err.Error(), "snapshot_save_failed")
	}
	m.store.settleCitationSnapshotLocked("repair_subjects", cite, writer, now)
	owner := m.store.autoIndex
	hold.unlock()
	if receipt.Repaired > 0 && owner != nil {
		owner.wakeAuto(in.Database)
	}

	receipt.Outcome, receipt.SavedAt = seam.PalaceMaintenanceOutcomeApplied, now.Format(time.RFC3339Nano)
	next, err := m.source.CurrentGeneration(ctx, in.Database)
	if err == nil {
		wire := maintenanceGenerationWire(next)
		receipt.NextGeneration = &wire
	}
	// A repair changes memory rows, so every projection built on this database's
	// previous Generation is discarded rather than left answering as ready.
	m.authority.Discard(in.Database)

	m.log.Info("palace maintenance repair applied", "module", "palace", "op", "maintenance_repair",
		"db", in.Database, "action", in.Action, "gen_seq", generation.Sequence, "next_gen_seq", next.Sequence,
		"planned", receipt.Planned, "writer_kind", writer.Kind, "principal", receiptPrincipal(writer),
		"operation_id", writer.OperationID, "repaired", receipt.Repaired, "skipped", receipt.Skipped,
		"stale", receipt.Stale, "outcome", "ok")
	return receipt, nil
}

// maintenanceRepairMarker appends the timestamped repair marker to an existing
// SourceContext. Appending, never replacing: the memory's own provenance text is
// not this command's to remove.
func maintenanceRepairMarker(existing string, at time.Time) string {
	marker := fmt.Sprintf("[palace_maintenance repair_subjects %s]", at.Format(time.RFC3339))
	if existing == "" {
		return marker
	}
	return existing + " " + marker
}

// maintenanceValidRepair refuses an invalid request before anything is acquired.
func maintenanceValidRepair(in seam.PalaceMaintenanceRepairRequest) error {
	if in.Database == "" || !validName(in.Database) {
		return projectionRefused("The Palace repair requires an explicitly named database.", "database_unqualified")
	}
	switch in.Action {
	case seam.PalaceMaintenanceActionRepairSubjects, seam.PalaceMaintenanceActionPruneEdges:
	default:
		return projectionRefused("The Palace repair action is unknown.", "action_unknown")
	}
	if len(in.IDs) > seam.PalaceMaintenanceAuditFindingPageBound {
		return projectionRefused("The Palace repair id list exceeds its bound.", "ids_out_of_range")
	}
	return nil
}
