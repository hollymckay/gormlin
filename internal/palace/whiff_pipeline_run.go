// ported from the earlier implementation's whiff_pipeline.go
// ported 2026-09-21
// Named split of whiff_pipeline.go at a function boundary for the
// 300-line file limit: this file carries one run's private state and the ordered
// candidate gates (whiffRun, newRun, record, appendCandidateDecisions, evaluate,
// admit, authorityStages, claimsFor), and whiff_pipeline.go carries the order
// itself. Same header, same seam adaptation and same divergences: see
// whiff_pipeline.go. What is added here and stated nowhere else is the View
// lifetime: one ViewSet over the run's databases, acquired once per run and
// released by release() when Run returns, so nothing is held past its
// Generation and every segment of the prompt reads the same Generation.
package palace

import (
	"context"
	"log/slog"

	"github.com/jeffpierce/gormlin/internal/seam"
)

// whiffCandidateKey identifies one memory across a whole run. Memory ids are
// unique only inside one database, so the database is half of the identity — the
// same rule the cross-database recall page follows.
type whiffCandidateKey struct {
	database string
	memoryID int64
}

// whiffPinnedRecall is recall over Views the run already holds, with every
// segment's query embedded in one batch (recall_pinned.go,
// recall_query_batch.go). The in-package RecallService provides it; a recall
// service that does not is called per segment through the seam.
type whiffPinnedRecall interface {
	embedWhiffQueries(ctx context.Context, texts []string) (map[string][]float32, seam.PalaceEmbeddingProfile)
	recallOnViews(ctx context.Context, views ViewSet, databases []string, opts seam.RecallOptions,
		vector []float32, profile seam.PalaceEmbeddingProfile) (seam.PalaceRecallPage, error)
}

// whiffRun is one Run's private state. It is built on Run's stack and never
// escapes, so nothing in it needs a lock of its own; the only object it shares
// with anyone is the caller-owned habituation stage, which is internally
// synchronized, and the Views it borrows, which are immutable once published.
type whiffRun struct {
	// ctx is the caller's context. It is the run's only lifetime boundary: no
	// deadline of the run's own cuts an embedding or a retrieval short, so a
	// cancelled caller is the one thing that ends a run early.
	ctx         context.Context
	source      ProjectionSource
	log         *slog.Logger
	redundancy  *ContextRedundancyStage
	habituation *WhiffHabituationStage
	promptShape string
	observation *WhiffObservation
	report      *whiffReport

	// degraded is installed only when segmentation reported a dead or failed
	// embedder. Non-nil means broad retrieval is not trusted at all and only
	// exact anchors may be admitted.
	degraded *WhiffDegradedStage

	// set is the run's one ViewSet over its databases. Claims and candidate
	// bodies are resolved against it, and with pinned recall every segment is
	// ranked against it too, so the whole run reads one Generation per database.
	// viewsFailed records that the Store could not hand the set out at all.
	set           ViewSet
	viewsFailed   bool
	claims        map[string][]ClassedSemanticEdge
	claimFailures map[string]bool
	dbs           whiffDatabases // per-database trouble (whiff_pipeline_databases.go)

	// pinned, vectors and profile are set when recall ranks over set: the
	// query vectors are embedded once for the run, keyed by query text.
	pinned  whiffPinnedRecall
	vectors map[string][]float32
	profile seam.PalaceEmbeddingProfile

	// candidate holds the candidate-major decisions in evaluation order. They
	// are appended after the prompt-scoped ones so the receipt reads in the
	// order the pipeline actually ran, matching whiff_shadow.go's ordering.
	candidate []WhiffDecision

	// matchedTerms is the whiff unit's matched_terms fields so far, one entry
	// per admission decision, bounded (whiff_matched_terms.go).
	matchedTerms whiffMatchedTerms
	// sensitive is the terms the whole prompt's credential-shaped spans
	// produce, and those of the spans the caller handed over
	// (whiff_sensitive_source.go); nil when there are none. prompt and
	// masked are the prompt and its credential masking, so an anchor reads
	// its bytes' sensitivity off the prompt; uncertain means the caller
	// could not settle the prompt's sensitivity.
	sensitive      map[string]struct{}
	prompt, masked string
	uncertain      bool

	// ranks is every admitted candidate's pack-order evidence, the best over
	// the segments that reached it; weights is each segment's share of the
	// prompt; budget is what the final order kept and dropped
	// (whiff_rank.go, whiff_pipeline_finalize.go).
	ranks   map[whiffCandidateKey]whiffRankEvidence
	weights map[int]float64
	budget  whiffBudgetReport
	clock   whiffClock // the run's now; nil means time.Now (whiff_occurrence.go)
}

func (p *WhiffPipeline) newRun(ctx context.Context, observation *WhiffObservation, modelContext, prompt string) *whiffRun {
	run := &whiffRun{
		ctx:           ctx,
		source:        p.source,
		log:           p.log,
		redundancy:    NewWhiffRedundancyStage(modelContext, p.contextEmbedders()...),
		habituation:   p.Habituation,
		promptShape:   whiffPromptShape(prompt),
		observation:   observation,
		report:        &whiffReport{},
		claims:        make(map[string][]ClassedSemanticEdge, len(p.databases)),
		claimFailures: make(map[string]bool, len(p.databases)),
	}
	run.notePromptSensitivity(prompt)
	if run.habituation == nil {
		run.habituation = NewWhiffHabituationStage(run.promptShape)
	}
	if observation.Degraded {
		// The stage marks the observation degraded on construction, so the
		// marker survives even when every candidate is suppressed and no
		// decision of its own is ever produced.
		run.degraded = NewWhiffDegradedStage(observation)
	}
	return run
}

// release ends every borrow this run took. Run defers it, so a View is never
// held past the call that acquired it, whatever path Run returns by.
func (r *whiffRun) release() {
	if r.set != nil {
		r.set.Release()
	}
	r.set = nil
}

func (r *whiffRun) record(decision WhiffDecision) {
	r.candidate = append(r.candidate, decision)
}

// appendCandidateDecisions puts the candidate-major receipts after the
// prompt-scoped ones, so the stream reads in the order the pipeline ran.
func (r *whiffRun) appendCandidateDecisions(prompt []WhiffDecision) []WhiffDecision {
	return append(prompt, r.candidate...)
}

// evaluate runs one candidate through the ordered candidate gates and reports
// whether every gate it reached explicitly admitted it. Evaluation stops at the
// first suppression: later gates did not run, and recording them would claim a
// ruling nobody made.
func (r *whiffRun) evaluate(candidate *WhiffCandidate, margin *WhiffMarginStage, authority *AuthorityWhiffStage) bool {
	// Degraded first. When the embedder is gone, a high fused score is not
	// evidence of anything, so nothing but an exact anchor may proceed to a gate
	// that would weigh one.
	if degraded := r.degradedFor(candidate.Database); degraded != nil {
		if decision := degraded.Evaluate(candidate); !r.admit(decision) {
			return false
		}
	}

	// The score floor and its one bypass. Cheapest real admission rule, so it
	// runs before any gate that costs a graph snapshot or an embed.
	if decision := (ExactAnchorRescueStage{}).Evaluate(candidate); !r.admit(decision) {
		return false
	}

	// Context redundancy, now asked about the ANSWER rather than the query.
	if decision := r.redundancy.Evaluate(candidate); !r.admit(decision) {
		return false
	}

	// AUTHORITY RESOLVES BEFORE PACKING. A nil stage cannot happen for a
	// candidate that came out of this cohort, and the landed stage fails closed
	// on one anyway rather than admitting an unresolved record.
	if decision := authority.Evaluate(candidate); !r.admit(decision) {
		return false
	}

	// THE AMBIGUOUS-MARGIN GATE IS SCORE-SCOPED, AND EXACT ANCHORS BYPASS IT.
	//
	// RECALL FIRST (Jeff, 2026-12-01 12:46 PT: 'I would rather lean on
	// irrelevant whiffs hitting than relevant ones not hitting'). Admitting
	// only each arm's leader per segment dropped every runner-up that recall's
	// own gate had qualified, and was the largest single loss of expected
	// hits on the labeled set (tools/whiffeval). The gate's admission floor
	// still suppresses; its ambiguity ruling (not the leader, or an exact tie)
	// no longer does, and the one ranked pack order (whiff_rank.go) decides
	// what fits in WhiffMaxHits.
	//
	// WhiffMarginStage asks whether the score has a unique leader on its arm;
	// an exact tie is ambiguous. An exact anchor was never admitted on score —
	// whiff_anchor_rescue.go admits it without consulting one, whiff_degraded.go
	// records Applied=0 for it, and whiff_token_pack.go admits it in a branch
	// that never reads Score. Feeding it to a gate whose first act is
	// `c.Score < threshold` would suppress every rare identifier the anchor path
	// exists to surface, so anchors are skipped here, exactly as they are
	// skipped by every other score-reading gate in this family.
	//
	// The cohort the gate was built from is the segment's FULL retrieved set,
	// not the survivors: a runner-up removed by an earlier gate was still close
	// enough to confuse retrieval, and pretending otherwise would manufacture a
	// clear winner out of an ambiguous query. That is the fail-closed direction.
	if !candidate.ExactAnchor {
		if decision := margin.Evaluate(candidate); !decision.Admit && decision.Reason != WhiffReasonAmbiguousMargin {
			r.record(decision)
			return false
		}
	}

	// Habituation last, because it RECORDS what it admits. Anything earlier
	// would record candidates that a later gate then threw away. A candidate
	// suppressed only by the pack quota has already been recorded here as shown,
	// so an identical next prompt habituates it; that follows from the landed
	// stage's admission-is-shown semantics (whiff_habituation.go) and errs
	// toward silence, the direction this engine is required to err in.
	return r.admit(r.habituation.EvaluateWithContext(r.promptShape, "", candidate))
}

// admit records one ruling and reports whether it admitted.
func (r *whiffRun) admit(decision WhiffDecision) bool {
	r.record(decision)
	return decision.Admit
}

// authorityStages builds one database-local authority stage per database
// represented in the cohort. The authority projections are database-local by
// construction (see whiff_authority.go): a cohort mixing two databases would
// compare node refs minted from two different id spaces.
func (r *whiffRun) authorityStages(cohort []WhiffCandidate) map[string]*AuthorityWhiffStage {
	byDatabase := make(map[string][]WhiffCandidate)
	for _, candidate := range cohort {
		byDatabase[candidate.Database] = append(byDatabase[candidate.Database], candidate)
	}
	stages := make(map[string]*AuthorityWhiffStage, len(byDatabase))
	for database, candidates := range byDatabase {
		stages[database] = NewAuthorityWhiffStage(candidates, r.claimsFor(database))
	}
	return stages
}

// claimsFor snapshots one database's authored authority claims, at most once per
// run. Caching is not an optimization: it is what stops two segments of one
// prompt resolving the same supersession against two different graphs. A View
// the run does not hold, or an edge read that fails, yields no claims rather
// than a fabricated empty graph presented as authority; the candidates that
// needed them are counted under claims_unavailable in the run's report.
func (r *whiffRun) claimsFor(database string) []ClassedSemanticEdge {
	if claims, cached := r.claims[database]; cached {
		return claims
	}
	var claims []ClassedSemanticEdge
	view := r.viewFor(database)
	if view == nil {
		r.claimFailures[database] = true
	} else if authority, _, skipped, err := GraphAndAuthorityClaims(r.ctx, database, view); err != nil {
		r.claimFailures[database] = true
		r.log.Debug("whiff_claims", "module", string(seam.ModulePalaceToolFace), "db", database,
			"outcome", "failed", "cause", whiffRetrievalCause(err))
	} else {
		claims = authority
		if skipped > 0 {
			r.log.Debug("whiff_claims", "module", string(seam.ModulePalaceToolFace), "db", database,
				"claims", len(claims), "skipped", skipped)
		}
	}
	r.claims[database] = claims
	return claims
}

// viewFor is one database's member of the run's ViewSet, or nil when the run
// holds none for it.
func (r *whiffRun) viewFor(database string) View {
	if r.set == nil || database == "" {
		return nil
	}
	view, ok := r.set.View(database)
	if !ok {
		return nil
	}
	return view
}

// bodyFor reads one candidate's content out of the same View its claims came
// from. The recall wire carries a bounded summary and never content; an absent
// memory yields an empty body, which the redundancy gate already handles by
// falling back to the subject.
func (r *whiffRun) bodyFor(database string, id int64) string {
	view := r.viewFor(database)
	if view == nil {
		return ""
	}
	memory, ok := view.Memory(id)
	if !ok {
		return ""
	}
	return memory.Content
}
