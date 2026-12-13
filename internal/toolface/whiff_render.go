// ported from the earlier implementation's MCP server.
// ported 2026-09-21
// seam adaptation: FormatWhiffs and provenanceTag now render
// palace.WhiffRenderedHit (internal/palace/whiff_contract.go, ported under
// this same package) instead of the earlier package-local
// MemoryWhiff/Recaller pair — MemoryWhiff and the Recaller interface do not
// port: Gormlin's admission engine is the internal/palace whiff pipeline
// (whiff_pipeline.go and its stages), not a caller-supplied Recaller, so
// there is exactly one whiff-candidate shape in this worktree rather than
// two. filterHabituated keeps its session+database+memory-id keying and its
// exact 20-minute-default semantics but is rehomed onto a self-contained
// sessionHabituation type rather than fields on the earlier *Server,
// because internal/toolface's HTTP/MCP server type (listener.go) is owned
// by a different leaf and this file
// owns none of its fields.
// divergences: whiff admission belongs to palace-tool-face; recall
// consumes candidates as an input stage. palace.WhiffRenderedHit now
// carries Arm and MatchedFields, filled from seam.PalaceRecallEvidence by the
// pipeline (internal/palace/whiff_arm_evidence.go), so provenanceTag names
// the arm the way the earlier MemoryWhiff did and "[?]" is reachable only
// for a hit whose arm was genuinely unobserved. Before the arm was carried this
// file rendered "[?]" for every hit, which asserted an unknown the pipeline
// was in fact holding. The arm vocabulary differs from the earlier one: the
// earlier code tagged its own semantic/keyword/hybrid strings, while Gormlin's arm is the
// arm the recall gate accepted by (dense, lexical or anchor), and
// no hybrid tag is minted because the gate accepts on exactly one arm.
// MatchedFields carries the lexical arm's matched FIELDS, the only per-arm list
// seam.PalaceRecallEvidence publishes, and the tag labels them as fields. The
// field was once named MatchedTerms although it has only ever held fields; the
// name was wrong, not the observation, so it is MatchedFields. A real per-term
// list would be a later recall amendment and is not anticipated here.
// The rendered block is arm-sorted; see FormatWhiffs.
package toolface

import (
	"fmt"
	"strings"

	"github.com/jeffpierce/gormlin/internal/palace"
)

// provenanceTag renders which retrieval arm produced a whiff, and — for
// the keyword arm — which word(s) from the prompt actually matched. The
// score is deliberately never rendered (earlier finding,
// 2026-07-27): its observed band carried almost no discriminating
// information and was anti-correlated with usefulness, while the arm alone
// tells the reader something actionable.
//
// The arm is the arm the recall gate accepted the candidate by,
// carried on the hit. "[?]" is therefore reachable for
// exactly one state — a hit whose Arm is empty, meaning recall published no
// per-arm evidence for it at all — which is the contract's own fallback for
// an arm that cannot be determined, and never a tag for state this process
// is holding.
//
// The lexical tag names the fields that arm matched in, labelled `fields:`
// because they are fields: seam.PalaceRecallEvidence carries
// BM25FMatchedFields and no per-term list, so the hit's own field is
// MatchedFields and the tag says fields (see the divergence header).
func provenanceTag(hit palace.WhiffRenderedHit) string {
	switch hit.Arm {
	case palace.WhiffArmDense:
		return "[sem]"
	case palace.WhiffArmLexical:
		if len(hit.MatchedFields) > 0 {
			return "[kw fields:" + strings.Join(hit.MatchedFields, ",") + "]"
		}
		return "[kw]"
	case palace.WhiffArmAnchor:
		return "[anchor]"
	default:
		return "[?]"
	}
}

// FormatWhiffs renders the injected block. Empty input renders empty —
// callers skip injection entirely when nothing stirred.
func FormatWhiffs(hits []palace.WhiffRenderedHit) string {
	if len(hits) == 0 {
		return ""
	}
	var b strings.Builder
	// The face lists one consolidated palace tool, so the hint names that tool
	// and the area and action that read one memory.
	b.WriteString("[palace] memories stirred by this prompt — use palace with area memory and request action get (database, memory_id) only if relevant:\n")
	// RULING 63 — the rendered order is arm-major (dense, lexical, anchor) and
	// then descending score within one arm, because one Score field carries two
	// scales and only a same-arm comparison means anything
	// (internal/palace/whiff_render_order.go states the whole rule). This is the
	// last step before the block is written, so it is the rendering order and not
	// a re-ranking of admission: the pack stage's quota was already applied
	// upstream over the admission order, and OrderWhiffHits copies rather than
	// reordering the payload the pipeline recorded.
	for _, hit := range palace.OrderWhiffHits(hits) {
		tag := provenanceTag(hit)
		if hit.MatchedVia != "" {
			// The hit is a ur-memory shown for the occurrences that matched it
			// (whiff_occurrence.go); name them after the arm tag.
			tag += " via " + hit.MatchedVia
		}
		// TASK #13 INVARIANT — DO NOT TRUNCATE hit.Subject, EVER, "for
		// tidiness" or otherwise (earlier finding, 2026-07-27): across
		// a full logged session, zero whiffs were ever chased with a
		// memory-get call — not from discipline, but because the subject
		// line alone was sufficient every time. Verbose, fact-carrying
		// subjects make a whiff self-sufficient; truncating them converts a
		// free hit into a mandatory tool call. If the line budget is ever a
		// problem, cut the NUMBER of hits (WhiffMaxHits), never the LENGTH
		// of a subject.
		fmt.Fprintf(&b, "- %s:%d %s %s\n", hit.Database, hit.MemoryID, tag, hit.Subject)
	}
	return strings.TrimRight(b.String(), "\n")
}
