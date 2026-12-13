// Package palacerecall exposes the Palace recall pipeline as one tool family:
// the two read actions `single` (one explicitly named database) and `many` (an
// explicitly named set of at most 16).
//
// Gormlin-native; nothing ported. Behavioral reference only, nothing
// transplanted: the earlier implementation
// exposed recall as a `map[string]interface{}` action on one big palace family,
// resolved its engine from an implicit default (`resolveEngine`), had no multi-database action at
// all, and published no per-arm evidence. Each of those is a thing v1 does not
// do: every scope stays explicit, the shape is the strict typed one in
// internal/seam/palace_recall.go, and evidence is required per candidate.
//
// The recall contract is the authority. It names this family: "The canonical port is
// internal/seam/palace_recall.go, consumed by the bridge query
// gormlin.palace.recall.query.v1, by the local agent tool palace_recall (actions
// single and many), and by the loopback HTTP/MCP face under its origin
// allowlist. Strict JSON decoding, bounded payloads, no implicit default
// database." It lists this tool by name as a consumer.
//
// TWO RULES DECIDE EVERYTHING IN THIS PACKAGE.
//
//  1. Nothing semantic lives here. The query bound, the limit range and its
//     default, the archive vocabulary, the database-name rule and the at-most-16
//     set all have exactly one authority — stage 0 admission in
//     internal/palace/recall_options.go (`recallNormalize`) and
//     `recallNormalizeDatabases` in recall_page_many.go — and that stage's own
//     typed cause is what a caller gets. This leaf enforces the strict-decode
//     SHAPE and nothing else. Restating a bound here would create a second
//     definition that can drift and a refusal whose cause is this leaf's guess
//     rather than the stage's fact.
//  2. The reply is carried verbatim. No score, rank, count, scope warning, gate
//     reason or Generation is recomputed, renamed or summarised. The page's
//     scope warning says scores are comparable only inside the one call that
//     produced them; a second spelling of any of those numbers is how two
//     surfaces come to disagree about one call.
//
// A family leaf lives under internal/tools/<family>/ with that
// family's contract owner, which is why this package is here and why nothing in
// internal/tools' core (policy.go, registry.go) or the standingagent package is
// touched by it.
//
// Named splits for the 300-line file limit, each at a function boundary and
// each carrying this header by reference: request.go (strict decoding and the
// per-action field partition) and evidence.go (the per-candidate arm and matched
// fields the family requires).
package palacerecall

import (
	"context"
	"errors"
	"fmt"

	"github.com/jeffpierce/gormlin/internal/seam"
	"github.com/jeffpierce/gormlin/internal/tools"
)

const FamilyName = "palace_recall"

// resultBound is the same 256 KiB rendered-result bound the other Palace
// families apply. A page that would exceed it refuses rather than being trimmed:
// a trimmed page read as a complete one is exactly the failure the page's own
// Count exists to prevent.
const resultBound = 256 << 10

// maxArguments bounds the request itself, before any decode.
const maxArguments = 64 << 10

// schema is advisory shape for the caller. Every number in it restates a bound
// whose ONE authority is stage 0 (see rule 1 in the package header), so the
// decoder enforces none of them and a value that slips past the schema is
// refused by the stage with the stage's own cause. `limit` allows 0 because the
// seam documents 0 as "use the default" (20), not as an empty page; `query`'s
// maxLength is in runes here and in BYTES at the stage, which is the tighter of
// the two and the one that actually decides.
const schema = `{"type":"object","additionalProperties":false,"required":["action","query"],"properties":` +
	`{"action":{"type":"string","enum":["single","many"]},` +
	`"database":{"type":"string","maxLength":256},` +
	`"databases":{"type":"array","minItems":1,"maxItems":16,"items":{"type":"string","minLength":1,"maxLength":256}},` +
	`"query":{"type":"string","minLength":1,"maxLength":4096},` +
	`"archive":{"type":"string","enum":["active","archived","all"]},` +
	`"authority_intent":{"type":"string","enum":["current","historical"]},` +
	`"limit":{"type":"integer","minimum":0,"description":"Values above 100 are clamped to 100; the reply's limit_adjustment reports it."},` +
	`"graph_expand":{"type":"boolean"},"graph_context":{"type":"boolean"},` +
	`"graph_top_n":{"type":"integer","minimum":0}}}`

type Error struct {
	Code    seam.Code
	Message string
	Cause   error
}

func (e *Error) Error() string {
	if e == nil {
		return "<nil>"
	}
	if e.Message == "" {
		return string(e.Code)
	}
	return fmt.Sprintf("%s: %s", e.Code, e.Message)
}

func (e *Error) Unwrap() error { return e.Cause }

func Definition() tools.ToolDefinition {
	return tools.ToolDefinition{
		Name: FamilyName,
		Description: "Search Palace memories. Recall runs three searches (keyword BM25F, exact anchor, vector meaning), merges them by rank, and drops weak matches. " +
			"single searches one database (omit database to use your personal database, then the global default); many searches only the databases you list in databases (up to 16) and merges them. query is required. " +
			"limit 1-100 (0 = default 20); archive active (default), archived or all. authority_intent current (default) or historical, which adds superseded memories and their lineage. graph_expand and graph_context are off by default; graph_top_n applies to graph_context only. " +
			"An empty result with a gate_reason_code means nothing matched well enough; it is an answer, not an error. rejected_all_arms_weak: every match was weak. " +
			"A degradation block means one search could not run (for example no vectors yet), so the results came from the others. " +
			"candidate_evidence says which search admitted each result and which fields matched. Scores rank results within this call only. Results are summaries; use memory get for the full text.",
		InputSchema: []byte(schema),
	}
}

// Register mounts the family. service may be nil, and every action then refuses
// with ERR-ROUTE-UNAVAILABLE and a named cause rather than returning an empty
// page: "this host cannot recall" and "nothing relevant exists" are opposite
// facts, and the contract refuses "never an empty page" for an unavailable
// projection.
func Register(registry *tools.Registry, service seam.PalaceRecallService) {
	if registry != nil {
		registry.RegisterRich(Definition(), Handler(service))
	}
}

func Handler(service seam.PalaceRecallService) tools.RichHandler {
	return func(ctx context.Context, call tools.ToolCall) (tools.ToolResult, error) {
		action, err := decodeAction(call.Arguments)
		if err != nil {
			return tools.ToolResult{}, err
		}
		if ctxErr := ctx.Err(); ctxErr != nil {
			return tools.ToolResult{}, &Error{Code: seam.CodeCancelled,
				Message: "Palace recall operation was cancelled", Cause: ctxErr}
		}
		workCtx := ctx // no time limit: the call runs until it finishes or is stopped
		switch action {
		case actionSingle:
			p, decodeErr := decodeSingle(call.Arguments)
			if decodeErr != nil {
				return tools.ToolResult{}, decodeErr
			}
			p.Database = tools.ResolvePalaceDatabase(workCtx, p.Database)
			if p.Database == "" {
				return tools.ToolResult{}, invalid("database is required when neither a captured personal database nor a configured global default is available")
			}
			req, describeErr := describeSingle(p)
			if err := authorize(workCtx, req, describeErr); err != nil {
				return tools.ToolResult{}, err
			}
			if service == nil {
				return tools.ToolResult{}, unavailable("Palace recall is unavailable on this host")
			}
			page, callErr := service.RecallSingle(workCtx, p.request())
			if callErr != nil {
				return tools.ToolResult{}, serviceError(callErr)
			}
			return boundedJSON(pageResult(page))
		case actionMany:
			p, decodeErr := decodeMany(call.Arguments)
			if decodeErr != nil {
				return tools.ToolResult{}, decodeErr
			}
			req, describeErr := describeMany(p)
			if err := authorize(workCtx, req, describeErr); err != nil {
				return tools.ToolResult{}, err
			}
			if service == nil {
				return tools.ToolResult{}, unavailable("Palace recall is unavailable on this host")
			}
			page, callErr := service.RecallMany(workCtx, p.request())
			if callErr != nil {
				return tools.ToolResult{}, serviceError(callErr)
			}
			return boundedJSON(pageResult(page))
		default:
			return tools.ToolResult{}, invalid("action must be single or many")
		}
	}
}

// recallResult is what a caller reads: the seam page exactly as recall published
// it, plus the per-candidate evidence block the family requires. Nothing
// in Page is touched — see rule 2 in the package header — and CandidateEvidence
// copies rather than recomputes (evidence.go).
type recallResult struct {
	Page              seam.PalaceRecallPage `json:"page"`
	CandidateEvidence []candidateEvidence   `json:"candidate_evidence"`
}

func pageResult(page seam.PalaceRecallPage) recallResult {
	return recallResult{Page: page, CandidateEvidence: candidateEvidenceOf(page)}
}

func boundedJSON(value any) (tools.ToolResult, error) {
	raw, err := tools.MarshalResult(value)
	if err != nil {
		return tools.ToolResult{}, &Error{Code: seam.CodeProtocolUnqualified,
			Message: "Palace recall result could not be encoded", Cause: err}
	}
	if len(raw) > resultBound {
		return tools.ToolResult{}, &Error{Code: seam.CodeProtocolUnqualified,
			Message: "Palace recall result exceeds the tool bound"}
	}
	return tools.JSONResult(value)
}

func invalid(message string) error {
	return &Error{Code: seam.CodeProtocolUnqualified, Message: message}
}

func unavailable(message string) error {
	return &Error{Code: seam.CodeRouteUnavailable, Message: message}
}

// serviceError preserves the pipeline's OWN typed code and cause. Stage 0's
// ERR-PROTOCOL-UNQUALIFIED, an unreadable database's ERR-ROUTE-UNAVAILABLE with
// cause projection_unavailable and a failed current-freshness rebuild's
// ERR-GENERATION-STALE all reach the caller as themselves; this leaf classifies
// nothing it did not decide. A cancelled context is reported as cancelled, not
// as a route failure.
func serviceError(err error) error {
	if errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded) {
		return &Error{Code: seam.CodeCancelled, Message: "Palace recall operation was cancelled", Cause: err}
	}
	var typed seam.TypedError
	if errors.As(err, &typed) && typed.Code != "" {
		return &Error{Code: typed.Code, Message: serviceMessage(typed.Message), Cause: err}
	}
	var typedPtr *seam.TypedError
	if errors.As(err, &typedPtr) && typedPtr != nil && typedPtr.Code != "" {
		return &Error{Code: typedPtr.Code, Message: serviceMessage(typedPtr.Message), Cause: err}
	}
	return &Error{Code: seam.CodeRouteUnavailable, Message: "Palace recall operation failed", Cause: err}
}

func serviceMessage(message string) string {
	if message == "" {
		return "Palace recall operation failed"
	}
	return message
}
