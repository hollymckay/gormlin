package seam

// palace_recall.go — the wire contract for Palace recall.
//
// Gormlin-native file, owned by the recall leaf: RecallOptions lives
// in internal/seam/palace_recall.go. This is the
// sole declaration; no other file may declare a second RecallOptions.
//
// The canonical port is this file, consumed by the bridge query
// gormlin.palace.recall.query.v1, by the local agent tool palace_recall
// (actions single and many), and by the loopback HTTP/MCP face under its
// origin allowlist. No View, ViewSet or Generation
// crosses internal/palace: PalaceRecallGeneration below is this
// leaf's own serializable stamp, populated by the pipeline (recall.go, the
// opus join's top-level orchestration file — not part of this leaf) from the
// internal/palace Generation it read, never the type itself.
//
// Bundle placeholders. The authority bundle (authority maintenance)
// and the graph-expansion/graph-context bundles
// (crosslink) are two other contracts' wire
// shapes; this file reserves their page slots as opaque json.RawMessage
// rather than guessing a shape this leaf does not own. Request: the
// authority-maintenance and crosslink owners replace PalaceRecallItem's
// AuthorityBundle and GraphExpansion fields, and PalaceRecallPage's
// GraphContext field, with their own typed wire shapes when those contracts
// land; nothing here should be read as freezing that shape.

import (
	"context"
	"encoding/json"
)

// Bounds the wire shape enforces before any View is acquired
// (ERR-PROTOCOL-UNQUALIFIED otherwise) — contract "Wire shape" paragraph.
const (
	PalaceRecallMaxQueryBytes = 4096
	PalaceRecallDefaultLimit  = 20
	PalaceRecallMinLimit      = 1
	PalaceRecallMaxLimit      = 100
	PalaceRecallMaxDatabases  = 16
)

// Archive values for RecallOptions.Archive. The zero value is not a fourth
// option: an empty string defaults to PalaceRecallArchiveActive.
const (
	PalaceRecallArchiveActive   = "active"
	PalaceRecallArchiveArchived = "archived"
	PalaceRecallArchiveAll      = "all"
)

// Scope identity (contract "Identity and scope"): a single-database call is
// database_local_single_call; a multi-database call over an explicitly named
// ViewSet is database_global_multi_call. The scope string and its warning
// are repeated on every item as well as on the page, so a forwarded item
// cannot be detached from the warning.
const (
	PalaceRecallScopeSingle = "database_local_single_call"
	PalaceRecallScopeMulti  = "database_global_multi_call"
)

// Degradation modes a recall page may carry. RetrievalModeDegradedNoEmbedding
// and RetrievalModeDegradedEmptyCohort in internal/palace/recall_degraded.go
// are this leaf's own internal constants with the identical string values;
// they are declared twice deliberately, once on each side of the seam, so
// internal/palace never imports internal/seam's wire package for a bare
// string and internal/seam never imports internal/palace's projection types.
const (
	PalaceRecallDegradedNoEmbedding       = "degraded_no_embedding"
	PalaceRecallDegradedEmptyCohort       = "degraded_empty_cohort"
	PalaceRecallDegradedPartialCohort     = "degraded_partial_cohort"
	PalaceRecallDegradedUnqualifiedCohort = "degraded_unqualified_cohort"
)

// RecallOptions is the sole declaration of the recall request shape:
// every field a caller may set on a single- or multi-database call.
// Query is at most PalaceRecallMaxQueryBytes UTF-8 bytes, matching the
// semantic surface. Limit is PalaceRecallMinLimit..PalaceRecallMaxLimit and
// defaults to PalaceRecallDefaultLimit; a caller sending 0 gets the default,
// never an empty page. Archive defaults to PalaceRecallArchiveActive.
// AuthorityIntent defaults to current; historical includes superseded results
// and their lineage. An unrecognized intent uses current with a warning and
// cannot authorize graph expansion.
// GraphExpand and GraphContext are independently kill-gated, off by default
// (stage 8 and stage 9 of the contract); GraphTopN applies only to
// GraphContext and defaults to 5 at depth 1 when zero.
type RecallOptions struct {
	Query           string        `json:"query"`
	Archive         PalaceArchive `json:"archive,omitempty"`
	AuthorityIntent string        `json:"authority_intent,omitempty"`
	Limit           int           `json:"limit,omitempty"`
	GraphExpand     bool          `json:"graph_expand,omitempty"`
	GraphContext    bool          `json:"graph_context,omitempty"`
	GraphTopN       int           `json:"graph_top_n,omitempty"`
}

// PalaceRecallSingleRequest is the single-database call (action "single"):
// scope database_local_single_call.
type PalaceRecallSingleRequest struct {
	Database string `json:"database"`
	RecallOptions
}

// PalaceRecallManyRequest is the multi-database call (action "many"): scope
// database_global_multi_call. Databases are always explicitly named by the
// caller, at most PalaceRecallMaxDatabases; nothing enumerates the catalog.
type PalaceRecallManyRequest struct {
	Databases []string `json:"databases"`
	RecallOptions
}

// PalaceRecallGeneration is this leaf's serializable stamp of one
// internal/palace Generation the call read from. A cross-database page
// carries every Generation it was computed from.
type PalaceRecallGeneration struct {
	Database string `json:"database"`
	Sequence uint64 `json:"sequence"`
	Digest   string `json:"digest"`
}

// PalaceRecallEvidence is the optional per-arm evidence a page item may
// carry. Zero-valued fields are omitted; a present field means that arm ran
// and reported this value (never a synthesized default).
type PalaceRecallEvidence struct {
	BM25FScore         float64  `json:"bm25f_score,omitempty"`
	BM25FMatchedFields []string `json:"bm25f_matched_fields,omitempty"`
	DenseRawCosine     float64  `json:"dense_raw_cosine,omitempty"`
	DenseCohort        string   `json:"dense_cohort,omitempty"`
	// DensePiece is the byte range in the content of the piece the dense arm
	// matched, for a memory embedded as several pieces; absent, it matched
	// the whole memory.
	DensePiece *PalaceTextRange `json:"dense_piece,omitempty"`
	AnchorKind string           `json:"anchor_kind,omitempty"`

	// BM25FMatchedTerms is the distinct query terms the lexical arm matched,
	// across all fields, in query order. In-process only (json:"-"): the
	// automatic whiff's lexical admission rule reads it (gormlin_bugs:54); the
	// recall wire is unchanged.
	BM25FMatchedTerms []string `json:"-"`
}

// PalaceRecallDegradation mirrors internal/palace/recall_degraded.go's
// DegradationMarker across the seam: which honest relevance arms ran, and
// under which named degradation mode. Present only when the call degraded.
type PalaceRecallDegradation struct {
	Mode string   `json:"mode"`
	Arms []string `json:"arms"`
}

// PalaceRecallItem is one bounded result. No memory content beyond the
// bounded summary, and no vector, ever leaves the pipeline. Score is the
// reciprocal-rank-fusion artifact for this call only, never comparable
// across calls or persisted as a relevance judgment.
type PalaceRecallItem struct {
	Memory          PalaceMemorySummary   `json:"memory"`
	Database        string                `json:"database"`
	Score           float64               `json:"score"`
	Rank            int                   `json:"rank"`
	Scope           string                `json:"scope"`
	ScopeWarning    string                `json:"scope_warning,omitempty"`
	GateReasonCode  PalaceRecallGate      `json:"gate_reason_code"`
	Evidence        *PalaceRecallEvidence `json:"evidence,omitempty"`
	AuthorityBundle json.RawMessage       `json:"authority_bundle,omitempty"`
	GraphExpansion  json.RawMessage       `json:"graph_expansion,omitempty"`
}

// PalaceRecallPage is the bounded page shape the bridge query, the
// palace_recall tool and the HTTP/MCP face all return.
type PalaceRecallPage struct {
	Scope                  string                    `json:"scope"`
	LimitAdjustment        *PalaceLimitAdjustment    `json:"limit_adjustment,omitempty"`
	ScopeWarning           string                    `json:"scope_warning,omitempty"`
	Results                []PalaceRecallItem        `json:"results"`
	Count                  int                       `json:"count"`
	SearchMethod           string                    `json:"search_method"`
	GateReasonCode         PalaceRecallGate          `json:"gate_reason_code"`
	AuthorityIntent        string                    `json:"authority_intent,omitempty"`
	AuthorityIntentWarning string                    `json:"authority_intent_warning,omitempty"`
	Degradation            *PalaceRecallDegradation  `json:"degradation,omitempty"`
	Coverage               []PalaceRecallCoverage    `json:"coverage"`
	GraphBundles           []PalaceRecallGraphBundle `json:"graph_bundles,omitempty"`
	GraphContext           json.RawMessage           `json:"graph_context,omitempty"`
	Profile                PalaceEmbeddingProfile    `json:"profile"`
	Generations            []PalaceRecallGeneration  `json:"generations"`
	ObservedAt             string                    `json:"observed_at"`
}

// PalaceRecallService is the recall leaf's consumer surface. Its
// implementation is the top-level orchestration file (recall.go) that
// composes this leaf's stage functions (recall_bm25f.go, recall_dense.go,
// recall_fusion.go, recall_gate.go, recall_degraded.go, the recall_graph_*
// files) with the pool build and authority stage owned elsewhere; that
// composition is not part of this leaf.
type PalaceRecallService interface {
	RecallSingle(context.Context, PalaceRecallSingleRequest) (PalaceRecallPage, error)
	RecallMany(context.Context, PalaceRecallManyRequest) (PalaceRecallPage, error)
}
