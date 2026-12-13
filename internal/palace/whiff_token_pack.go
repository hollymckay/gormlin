// ported from the earlier implementation's whiff_token_pack.go
// ported 2026-09-21
// seam adaptation: none; pure over an already-ranked WhiffCandidate stream.
// divergences: whiff admission belongs to palace-tool-face; recall
// consumes candidates.
package palace

import "strings"

// whiffBodySnippetMaxRunes bounds the body context carried by one pointer.
// This is deliberately a presentation bound, not a model-token accounting
// scheme: the hit count is the contract's hard result cap.
const whiffBodySnippetMaxRunes = 280

const whiffPackStageName = "whiff_pack"

// WhiffPackStage applies the live admission floor and the result-count cap.
// It is stateful by design: use one stage for one already-ranked candidate
// stream, then discard it. Keeping the quota here makes an omitted
// qualified candidate an explicit WhiffReasonOverQuota decision instead of a
// silent slice truncation.
type WhiffPackStage struct {
	admitted int
	limit    int // 0 means WhiffMaxHits; the pipeline passes its run's cap (whiff_hit_budget.go)
}

var _ WhiffStage = (*WhiffPackStage)(nil)

// NewWhiffPackStage starts a fresh pack-stage decision stream.
func NewWhiffPackStage() *WhiffPackStage {
	return &WhiffPackStage{}
}

// Name identifies this stage in decision receipts.
func (*WhiffPackStage) Name() string { return whiffPackStageName }

// Evaluate admits exact anchors independently of the score floor and admits
// broad-retrieval candidates only when they clear the current admission
// threshold. Once WhiffMaxHits qualified candidates have been admitted,
// later qualified candidates are rejected as over quota.
func (s *WhiffPackStage) Evaluate(c *WhiffCandidate) WhiffDecision {
	threshold := WhiffAdmissionThreshold()
	decision := WhiffDecision{
		Stage:   s.Name(),
		Applied: threshold,
		Reason:  WhiffReasonBelowThreshold,
	}
	if c == nil {
		return decision
	}

	switch {
	case c.ExactAnchor:
		decision.Admit = true
		decision.Reason = WhiffReasonAdmittedExactAnchor
	case c.Score >= threshold:
		decision.Admit = true
		decision.Reason = WhiffReasonAdmittedThreshold
	default:
		return decision
	}

	limit := WhiffMaxHits
	if s != nil && s.limit > 0 {
		limit = s.limit
	}
	if s == nil || s.admitted >= limit {
		decision.Admit = false
		decision.Reason = WhiffReasonOverQuota
		return decision
	}
	s.admitted++
	return decision
}

// PackWhiffPayload assembles the model-facing whiff from an already-ranked
// candidate stream. Candidate order is authoritative; this function does
// not re-rank. It keeps the subject intact, carries only a bounded body
// snippet, and announces every qualified candidate that falls beyond
// WhiffMaxHits.
//
// The graph-walk invitation is set whenever at least one hit is rendered. A
// caller normally omits an empty payload from the model request, so an
// empty candidate stream does not advertise a walk with no seed to follow.
func PackWhiffPayload(candidates []WhiffCandidate) WhiffPayload {
	return packWhiffPayloadLimit(candidates, WhiffMaxHits)
}

// packWhiffPayloadLimit is PackWhiffPayload under a run's own hit cap.
func packWhiffPayloadLimit(candidates []WhiffCandidate, limit int) WhiffPayload {
	stage := &WhiffPackStage{limit: limit}
	payload := WhiffPayload{
		Hits: make([]WhiffRenderedHit, 0, whiffMinInt(len(candidates), max(limit, WhiffMaxHits))),
	}

	for i := range candidates {
		candidate := &candidates[i]
		decision := stage.Evaluate(candidate)
		if decision.Admit {
			payload.Hits = append(payload.Hits, WhiffRenderedHit{
				Database:   candidate.Database,
				MemoryID:   candidate.MemoryID,
				Subject:    candidate.Subject,
				Snippet:    whiffBodySnippet(candidate.Body),
				Score:      candidate.Score,
				AdmittedBy: decision.Reason,
				// Retrieval provenance travels to the rendered hit unchanged:
				// the arm recall's gate accepted by and that arm's own
				// match list. An empty Arm here means the candidate carried no
				// per-arm evidence, which is the one unknown the face may render.
				Arm:           candidate.Arm,
				MatchedFields: candidate.MatchedFields,
				MatchedVia:    candidate.MatchedVia,
			})
			continue
		}
		if decision.Reason == WhiffReasonOverQuota {
			payload.Truncated = true
			payload.TruncatedCount++
		}
	}

	payload.GraphWalkInvite = len(payload.Hits) > 0
	return payload
}

// whiffBodySnippet returns the beginning of a body without splitting a
// UTF-8 code point. The ellipsis is presentation metadata for the snippet
// itself; it is unrelated to the payload's qualified-hit truncation
// markers.
func whiffBodySnippet(body string) string {
	body = strings.TrimSpace(body)
	if body == "" {
		return ""
	}

	runes := []rune(body)
	if len(runes) <= whiffBodySnippetMaxRunes {
		return body
	}
	return strings.TrimRight(string(runes[:whiffBodySnippetMaxRunes]), " \t\r\n") + "…"
}

func whiffMinInt(a, b int) int {
	if a < b {
		return a
	}
	return b
}
