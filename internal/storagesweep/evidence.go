package storagesweep

import (
	"context"
	"time"

	"github.com/jeffpierce/gormlin/internal/seam"
)

// KindRunEvidence is the sweep row for run evidence copies (Admin shows it as "Run evidence copies").
const KindRunEvidence = "run_evidence"

// EvidenceMinAge is how old a run transcript copy must be before the pass will touch it.
const EvidenceMinAge = 6 * time.Hour

// EvidenceReport is what one run evidence prune did (runartifacts.PruneReport, in this package's words).
type EvidenceReport struct {
	FilesConsidered, FilesRemoved, ObjectsRemoved, ViewsDeduped int
	KeptNewest, KeptReferenced, KeptRecent, KeptUnreadable      int
	KeptUnknownRun, KeptBusy, Failed                            int
	BytesConsidered, BytesFreed                                 int64
}

// EvidencePruner removes superseded run transcript copies. minAge is how old a copy must be; pause is the rest
// between deletions. It is nil when run evidence is not composed.
type EvidencePruner func(ctx context.Context, minAge, pause time.Duration) (EvidenceReport, error)

// pruneRunEvidence is the pass's run evidence step: with the setting on (the default) it deletes every
// superseded transcript copy of a run that has ended and writes one receipt line. Failures are WARNs inside the
// prune itself (one per file, with its cause); a failure of the whole step is counted and logged here.
func (p *pass) pruneRunEvidence(settings seam.StorageSettings) {
	prune := p.s.cfg.Evidence
	if prune == nil {
		return
	}
	if settings.KeepSupersededRunTranscripts {
		p.s.cfg.Log.Debug("storage sweep: run evidence prune is off", "module", "storage", "trigger", p.trigger, "setting", "keep_superseded_run_transcripts")
		return
	}
	t := p.tally(KindRunEvidence)
	began := time.Now()
	report, err := prune(p.ctx, EvidenceMinAge, p.s.cfg.Pause)
	t.considered, t.deleted, t.failed = report.FilesConsidered, report.FilesRemoved+report.ViewsDeduped, report.Failed
	t.before, t.after = report.BytesConsidered, report.BytesConsidered-report.BytesFreed
	if err != nil && p.ctx.Err() == nil {
		p.itemFailed(t, "prune", "run_evidence", err)
	}
	p.s.cfg.Log.Info("storage run evidence pruned", "module", "storage", "receipt", true, "trigger", p.trigger, "files_considered", report.FilesConsidered,
		"files_removed", report.FilesRemoved, "objects_removed", report.ObjectsRemoved, "views_deduped", report.ViewsDeduped, "bytes_freed", report.BytesFreed,
		"kept_referenced", report.KeptReferenced, "kept_newest", report.KeptNewest, "kept_recent", report.KeptRecent, "kept_unreadable", report.KeptUnreadable,
		"kept_unknown_run", report.KeptUnknownRun, "kept_busy", report.KeptBusy, "failed", report.Failed, "elapsed_ms", time.Since(began).Milliseconds())
}
