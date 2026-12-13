package palace

import (
	"context"
	"math"
	"time"

	"github.com/jeffpierce/gormlin/internal/seam"
)

// EstimateIndex answers what StartIndex with the same database, archive and
// mode would embed now, and what it would cost and take
// (seam.PalaceIndexEstimate). It selects records with StartIndex's own
// predicates (archiveIndexMatch, indexTargetEligible) under the same profile,
// so the count is the run's count as of this read. Nothing is embedded, sent
// or saved. Cost: the token count is estimated from bytes (remoteBytesPerToken,
// measured on one record), so the cost carries that estimate's error; the
// ledger records the billed tokens once the run sends.
func (s *IndexService) EstimateIndex(ctx context.Context, in seam.PalaceIndexEstimateQuery) (seam.PalaceIndexEstimate, error) {
	if ctx == nil {
		ctx = context.Background()
	}
	start, err := normalizeIndexStart(seam.PalaceIndexStart{CommandID: "estimate", Database: in.Database, Archive: in.Archive, Mode: in.Mode})
	if err != nil {
		return seam.PalaceIndexEstimate{}, indexError(seam.CodeProtocolUnqualified, seam.PhaseValidation, seam.RetryNever, "The index estimate request is invalid.", err.Error())
	}
	if err := memoryContext(ctx); err != nil {
		return seam.PalaceIndexEstimate{}, err
	}
	if s == nil || s.store == nil {
		return seam.PalaceIndexEstimate{}, indexError(seam.CodeRouteUnavailable, seam.PhaseRouting, seam.RetryExplicitPolicyOnly, "The Palace index service is unavailable.", "store_unavailable")
	}
	cfg, profile, err := s.store.configuredEmbeddingProfile(ctx)
	if err != nil {
		return seam.PalaceIndexEstimate{}, err
	}
	out := seam.PalaceIndexEstimate{Database: start.Database, Archive: start.Archive, Mode: start.Mode, Model: cfg.Model,
		Hosted: cfg.AccountID != "", BytesPerToken: remoteBytesPerToken, TimeBasis: "none"}
	hold := s.store.lockFor("EstimateIndex", start.Database)
	engine, err := s.store.readExistingEngineLocked(start.Database)
	if err != nil {
		hold.unlock()
		return seam.PalaceIndexEstimate{}, indexError(seam.CodeRouteUnavailable, seam.PhaseRouting, seam.RetryExplicitPolicyOnly, "The named Palace database is unavailable.", "snapshot_unavailable")
	}
	for _, memory := range engine.Memories {
		if memory != nil && archiveIndexMatch(*memory, string(start.Archive)) && indexTargetEligible(*memory, string(start.Mode), profile) {
			out.Records++
			out.InputBytes += int64(len(memory.Content))
			if memory.Subject != "" {
				out.InputBytes += int64(len(memory.Subject)) + 1
			}
		}
	}
	perRecord, priorRecords := priorRunRate(engine.IndexRuns, start.Database, cfg.Model)
	hold.unlock()
	out.EstimatedTokens = int64(math.Ceil(float64(out.InputBytes) / remoteBytesPerToken))
	if priorRecords > 0 {
		out.EstimatedSeconds, out.TimeBasis, out.TimeSamples = int64(math.Ceil(perRecord*float64(out.Records))), "prior_run", priorRecords
	}
	if !out.Hosted {
		out.CostCause = "local"
		return out, nil
	}
	s.store.mu.RLock()
	remote := s.store.remoteEmbedder
	s.store.mu.RUnlock()
	if remote == nil {
		out.CostCause = "embedding_remote_unavailable"
		return out, nil
	}
	quote, err := remote.QuoteRemote(ctx, seam.PalaceRemoteQuoteRequest{AccountID: cfg.AccountID, Model: cfg.Model, InputTokens: out.EstimatedTokens})
	if err != nil {
		return seam.PalaceIndexEstimate{}, err
	}
	out.Cost, out.Currency, out.CostCause = quote.Amount, quote.Currency, quote.Cause
	if out.TimeBasis == "none" && quote.RateSamples > 0 {
		out.EstimatedSeconds, out.TimeBasis, out.TimeSamples = int64(math.Ceil(quote.SecondsPerToken*float64(out.EstimatedTokens))), "request_rate", quote.RateSamples
	}
	return out, nil
}

// priorRunRate is the seconds per succeeded record of the database's newest
// completed run (by run sequence) of model with at least one batch
// (indexBatchRecords) succeeded, from its creation to its last update, and
// that run's succeeded count; 0, 0 when there is none. Time a run spent
// stopped is counted, so a run that was paused overstates the rate.
func priorRunRate(runs map[string]indexRun, database, model string) (float64, int) {
	var best *indexRun
	for id := range runs {
		run := runs[id]
		if run.Database != database || run.State != indexStateCompleted || run.Succeeded < indexBatchRecords || !sameEmbeddingModel(run.Profile.Model, model) {
			continue
		}
		if best == nil || run.Sequence > best.Sequence {
			best = &run
		}
	}
	if best == nil {
		return 0, 0
	}
	created, err1 := time.Parse(time.RFC3339Nano, best.CreatedAt)
	updated, err2 := time.Parse(time.RFC3339Nano, best.UpdatedAt)
	if err1 != nil || err2 != nil || !updated.After(created) {
		return 0, 0
	}
	return updated.Sub(created).Seconds() / float64(best.Succeeded), best.Succeeded
}
