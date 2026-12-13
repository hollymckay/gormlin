// ported from the earlier implementation
// ported 2026-09-21
// seam adaptation: moved from the earlier Engine-bound whiff engine to
// tool-face ownership; types and reserved names
// only, no behavior change to what was already type-only there.
// divergences: whiff admission belongs to the tool face; recall
// consumes candidates. Relevance floors are contract constants in v1:
// WhiffAdmissionThreshold no longer reads the earlier mutable
// AutoLinkThreshold package var and instead returns recall's own
// RelevanceDenseFloor (internal/palace/recall_gate.go) directly, per the
// tool-face contract's own instruction that the floor is "that gate's and
// not a second number." See WhiffAdmissionThreshold's comment for this
// leaf's earlier placeholder and why it was replaced once recall_gate.go
// landed. Admission is recall's gate by EITHER arm, so WhiffCandidate.Arm
// names which arm cleared it and the score a stage weighs is that arm's
// gate-normalised value (whiff_arm_evidence.go). WhiffMaxHits is 5;
// the earlier open note is closed below and no second cap exists.
// WhiffRenderedHit gains Arm and a match list filled from
// seam.PalaceRecallEvidence so provenance names the arm instead of asserting
// "[?]" about state the pipeline holds. The margin comparison is per arm and
// rendering is arm-major (whiff_gate_margin.go, whiff_render_order.go). The
// match list is MatchedFields (formerly MatchedTerms), on both the candidate and
// the rendered hit, because fields are the only list the seam publishes.
package palace

// whiff_contract.go — the tolerance sheet for the whiff engine, ported under
// the tool face. Every tool-face-hook file that touches
// whiff admission produces or consumes the declarations here and nothing
// else, carried forward from the earlier WAVE-6 contract discipline.
//
// ★ NAMES DECLARED HERE ARE RESERVED, exactly as the earlier code stated. A change
// to this file is a spec-level change and goes back to the operator,
// not into a leaf.
//
// ★★ THE GOVERNING DESIGN INTENT, from the operator, 2026-08-21 (earlier implementation):
//
//	"The whiff should be giving the subject and a snippet of the body with a
//	max of the top 5 hits shown, and a notification if the list of hits got
//	truncated, rather than a strict token budget. The return to the LLM
//	should encourage them to walk the graph edges if needed if the whiff
//	wasn't enough to go on by itself. Because then at least it acts as a
//	real reminder to check the palace to reconcile that, where before, the
//	palace would never be checked."
//
// A WHIFF IS A POINTER, NOT AN ANSWER. SILENCE IS SUCCESS: every stage fails
// closed, and returning nothing is a correct and common outcome, always
// explicable via a WhiffReason.
//
// ★★★ ONE EXCEPTION TO "NAMES DECLARED HERE ARE RESERVED": the three WhiffArm
// values below now REFERENCE internal/seam's arm vocabulary instead of
// respelling it. That is not a spec change — the strings are byte-identical and
// the arm work was the only edit to this file — it is
// the removal of a second declaration.

import "github.com/jeffpierce/gormlin/internal/seam"

// WhiffMaxHits is the hard ceiling on hits rendered into a single whiff.
// Decision 2026-08-21: a quota, deliberately, in place of a token
// budget. Ported unmodified: types only; WhiffMaxHits = 5 and the stage
// vocabulary.
//
// ★ CONTRADICTION CLOSED (2026-09-22): an
// earlier note reported that the tool-face prose said
// "at most 3 candidates rendered per prompt" while the earlier value
// is WhiffMaxHits = 5. The earlier value stands: one number, one stage.
// The contract's prose is amended to 5; this constant is
// the one number and whiff_token_pack.go's pack stage is the one stage that
// enforces it. No second cap exists anywhere: internal/toolface/hook.go's
// DefaultHookRecallLimit is a historical HookOptions knob name that applies
// no numeric cap, and the face renders exactly the WhiffPayload.Hits the
// pack already bounded.
//
// WHIFFS ROUND 2 (2026-12-01, brief item 1 under Jeff's recall-first ruling):
// 5 is now the routed roles' share of DIRECT hits. A run's cap adds room for
// cited neighbours and for each database a profile adds, within a ceiling;
// whiff_hit_budget.go is the one place that decides it, and the pack enforces
// the run's cap.
const WhiffMaxHits = 5

// WhiffArm names which retrieval arm's own evidence cleared
// recall's gate for one candidate. It is the arm the gate
// accepted by, in the gate's own precedence order (DecideRelevance in
// recall_gate.go: anchor, then dense, then lexical), never a guess and never
// a second classification of the same evidence.
//
// An empty WhiffArm means the candidate carried no per-arm evidence at all —
// a genuinely unobserved arm, which is the ONLY state the face may render as
// unknown.
type WhiffArm string

// The three values ARE internal/seam/palace_recall_arms.go's strings, referenced
// rather than respelled: that file is the one declaration of the arm vocabulary
// (its own header says these constants "are now the typed domain form OF these
// strings rather than a second spelling of them"), and a local literal here would
// be the second spelling it exists to remove. The typing is what this file adds.
const (
	WhiffArmDense   WhiffArm = seam.PalaceRecallArmDense
	WhiffArmLexical WhiffArm = seam.PalaceRecallArmLexical
	WhiffArmAnchor  WhiffArm = seam.PalaceRecallArmAnchor
)

// WhiffReason explains exactly one admission or rejection decision. Silence
// is never bare: every suppressed candidate carries the reason it was
// suppressed.
type WhiffReason string

const (
	// Admissions.
	WhiffReasonAdmittedThreshold   WhiffReason = "admitted_at_autolink_threshold"
	WhiffReasonAdmittedExactAnchor WhiffReason = "admitted_exact_anchor_rescue"

	// Suppressions, one per cause. Each is owned by exactly one tool-face-hook
	// stage file.
	WhiffReasonPromptIneligible   WhiffReason = "prompt_ineligible"
	WhiffReasonContextRedundant   WhiffReason = "context_already_contains"
	WhiffReasonBelowThreshold     WhiffReason = "below_autolink_threshold"
	WhiffReasonAmbiguousMargin    WhiffReason = "top_candidates_ambiguous"
	WhiffReasonSupersededAlone    WhiffReason = "superseded_would_inject_alone"
	WhiffReasonDuplicateCollapsed WhiffReason = "duplicate_of_canonical"
	WhiffReasonHabituated         WhiffReason = "unchanged_repeat_suppressed"
	WhiffReasonDegradedFailClosed WhiffReason = "degraded_embedder_fail_closed"
	WhiffReasonOverQuota          WhiffReason = "beyond_max_hits"

	// A prompt of bare acknowledgements ('nice', 'great job, thanks') says
	// nothing to look up (whiff_eligibility_ack.go).
	WhiffReasonPromptAcknowledgement WhiffReason = "prompt_acknowledgement"
)

// WhiffAdmissionThreshold reports the score floor a candidate must clear.
//
// The tool-face prose: a whiff candidate's floor "is that
// gate's [recall's] and not a second number." This file
// originally could not honor that literally — recall_gate.go had not
// landed in this worktree at the start of this port, so no importable
// recall constant existed yet — and carried a local placeholder equal to
// the same 0.60 that config-field-catalog.v1.json's
// palace.similarity.threshold default and the earlier DefaultAutoLinkThreshold
// already used. recall_gate.go has since landed with RelevanceDenseFloor =
// 0.60 (a contract constant in v1), a cosine floor exactly as
// the earlier AutoLinkThreshold was — so this now imports it directly
// rather than restating the number, which is what the contract's prose
// asked for. No second constant remains.
func WhiffAdmissionThreshold() float64 { return RelevanceDenseFloor }

// WhiffCandidate is one memory under consideration, before any stage has
// ruled.
type WhiffCandidate struct {
	Database string
	MemoryID int64
	Subject  string
	Body     string

	// Score is the GATE-NORMALISED score of the arm that admitted this
	// candidate, never recall's fused rank artifact: the raw cosine for
	// the dense arm, the BM25F score over its own floor for the lexical arm.
	// See whiff_arm_evidence.go for the derivation and for why one number has
	// to serve both arms here.
	Score float64

	// Arm is the arm whose evidence cleared recall's gate, and MatchedFields is
	// the lexical arm's own match list. Both come straight off
	// seam.PalaceRecallEvidence; an absent arm stays empty rather than being
	// filled in with a default.
	Arm           WhiffArm
	MatchedFields []string

	// MatchedVia names the occurrences that matched this memory, comma-joined
	// "<database>:<id>" best rank first. Empty when the memory matched on its
	// own; set only when the whiff shows a ur-memory for a matching occurrence
	// (whiff_occurrence.go).
	MatchedVia string

	// ExactAnchor is true when this candidate was reached by exact-identifier
	// evidence, which is independently qualifying and length-independent. It is
	// exactly Arm == WhiffArmAnchor; the bool is kept because every score-reading
	// stage already branches on it.
	ExactAnchor bool

	// SegmentIndex identifies which segment of the prompt produced this
	// candidate. A turn is segmented before retrieval; a blob is never
	// embedded whole.
	SegmentIndex int
}

// WhiffDecision is one stage's ruling on one candidate. Admit is never
// implied: a stage that does not explicitly admit has suppressed.
type WhiffDecision struct {
	Stage   string
	Admit   bool
	Reason  WhiffReason
	Applied float64 // the threshold actually applied, for receipts
}

// WhiffStage is a single admission gate. Stages compose in order; the
// pipeline does not need to know any stage's internals.
type WhiffStage interface {
	Name() string
	Evaluate(c *WhiffCandidate) WhiffDecision
}

// WhiffRenderedHit is one hit as presented to the model: subject plus a
// snippet, never the whole body.
//
// Arm and MatchedFields are the retrieval provenance the face renders (the
// field was named MatchedTerms until renamed to what it has always held).
// The tool face requires that provenance name "the arm that matched and,
// for the lexical arm, the fields the lexical arm matched (BM25FMatchedFields)"
// and that "an unknown arm renders as unknown, never fabricated". Before that the
// rendered hit carried neither, so internal/toolface/whiff_render.go's
// provenanceTag rendered "[?]" for every hit and asserted an unknown the pipeline
// was holding. Score stays on the struct for receipts and is still never
// rendered; the ORDER hits are rendered in is arm-major then score within arm
// (internal/palace/whiff_render_order.go), not the Score alone.
type WhiffRenderedHit struct {
	Database   string
	MemoryID   int64
	Subject    string
	Snippet    string
	Score      float64
	AdmittedBy WhiffReason

	// Arm is empty only when the candidate genuinely carried no per-arm
	// evidence; that is the one case the face may render as unknown.
	Arm           WhiffArm
	MatchedFields []string

	// MatchedVia names the occurrences a shown ur-memory was matched by,
	// comma-joined "<database>:<id>" best rank first; empty otherwise.
	MatchedVia string
}

// WhiffPayload is what reaches the model. An empty Hits slice is a normal,
// frequent, correct result.
type WhiffPayload struct {
	Hits []WhiffRenderedHit

	// Truncated reports that qualified hits existed beyond WhiffMaxHits.
	// Decision: truncation is ANNOUNCED, never silent.
	Truncated       bool
	TruncatedCount  int
	GraphWalkInvite bool
}

// WhiffObservation is the shadow-mode record: what WOULD have been
// injected, with every stage decision, without injecting anything.
type WhiffObservation struct {
	PromptSegments int
	Considered     int
	Decisions      []WhiffDecision
	Payload        WhiffPayload
	Degraded       bool
	// DegradedCause is a bounded, body-free classification for diagnostics.
	DegradedCause string
	// Budget and Candidates (per arm) are the run's account for the turn's
	// receipt: counts and database names only (whiff_hit_budget.go).
	Budget     WhiffBudget
	Candidates map[string]int
	// StageMillis is how long each stage held the message.
	StageMillis map[string]int64
	// DatabaseFailures names each database that lost context while others
	// read (database -> cause); DatabasesRead the ones read cleanly, an empty
	// one included (whiff_pipeline_databases.go).
	DatabaseFailures map[string]string
	DatabasesRead    []string
}
