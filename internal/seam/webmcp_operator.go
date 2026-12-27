// webmcp_operator.go is the operator surface of WebMCP: what the operator sees
// and answers. internal/webmcp (the host service) implements WebMCPOperator;
// internal/bridge/route_webmcp.go is its only caller and the frontend
// (useWebMCPState, WebMCPConsentDialog, WebMCPInteractionNotice,
// WebMCPSiteTools) is the only reader of these JSON shapes. The audit line is
// in webmcp_audit.go and the error codes in webmcp_codes.go.
package seam

import (
	"context"
	"time"
)

// Bridge schema names. State is a query whose payload is the empty object {};
// the other three are commands. Inbound payloads are at most
// WebMCPMaxBridgePayloadBytes. Each reply uses its request's schema name.
const (
	SchemaWebMCPState             = "gormlin.webmcp.state.v1"
	SchemaWebMCPConsentAnswer     = "gormlin.webmcp.consent.answer.v1"
	SchemaWebMCPInteractionAnswer = "gormlin.webmcp.interaction.answer.v1"
	SchemaWebMCPGrantForget       = "gormlin.webmcp.grant.forget.v1"

	WebMCPMaxBridgePayloadBytes = 16 << 10
)

// WriterKindWebMCPDiscovery stamps every Palace write of the WebMCP discovery
// index (database "webmcp"), through WithWriter.
const WriterKindWebMCPDiscovery = "webmcp-discovery"

// WebMCPOperator is the host service's operator surface. Every method returns
// at once (none waits on a page or a person) and fails only with *WebMCPError.
//
// Answers are idempotent by command_id: the same command_id for the same
// consent, interaction or grant returns the first reply again, for as long as
// the service retains it (its last 64 settled answers).
type WebMCPOperator interface {
	State(ctx context.Context) (WebMCPState, error)
	AnswerConsent(ctx context.Context, answer WebMCPConsentAnswer) (WebMCPConsentReply, error)
	AnswerInteraction(ctx context.Context, answer WebMCPInteractionAnswer) (WebMCPInteractionReply, error)
	ForgetGrant(ctx context.Context, request WebMCPGrantForget) (WebMCPGrantForgetReply, error)
}

// WebMCPRegistryState is the host registry's view of one tab.
type WebMCPRegistryState string

const (
	// WebMCPRegistryNone: no polyfill is reporting for the tab's live context.
	// Cause is scheme_unsupported, not_installed, registry_full, renderer_gone
	// or origin_too_long.
	WebMCPRegistryNone WebMCPRegistryState = "none"
	// WebMCPRegistryInsecure: the page said hello with secure=false; cause
	// insecure_context.
	WebMCPRegistryInsecure WebMCPRegistryState = "insecure"
	// WebMCPRegistryReady: the tools are the page's latest snapshot.
	WebMCPRegistryReady WebMCPRegistryState = "ready"
	// WebMCPRegistryDegraded: the inbound queue dropped a message for this
	// context, so the tool list may be wrong; cause degraded. Calls are refused
	// until the next hello resets the entry.
	WebMCPRegistryDegraded WebMCPRegistryState = "degraded"
)

// WebMCPGrant is a stored grant's decision (allow, deny) or a tool's grant
// state as consent would see it now (all four).
type WebMCPGrant string

const (
	WebMCPGrantAsk        WebMCPGrant = "ask"         // no stored grant: consent prompts
	WebMCPGrantAllow      WebMCPGrant = "allow"       // stored allow, digest matches
	WebMCPGrantAllowStale WebMCPGrant = "allow_stale" // stored allow, the tool changed since
	WebMCPGrantDeny       WebMCPGrant = "deny"        // stored deny: refused without a prompt
)

// WebMCPState is the whole operator view, polled every 2 s. Consents holds at
// most 8 (one per tab), Interactions at most 16 (one per in-flight call).
// Active is null when the browser has no active tab.
type WebMCPState struct {
	Consents     []WebMCPPendingConsent  `json:"consents"`
	Interactions []WebMCPOpenInteraction `json:"interactions"`
	Active       *WebMCPActiveTab        `json:"active"`
	ObservedAt   time.Time               `json:"observed_at"`
}

// WebMCPActiveTab is the active tab's registry entry and the stored grants for
// its origin, for the Site tools popover. Origin is host-computed from the
// native frame URL (scheme://host[:port], or file:// plus the absolute path;
// at most 1024 bytes) and absent when the scheme has none. URL is redacted (no
// query, fragment or user info) and at most 1024 bytes. Cause is set whenever
// RegistryState is not ready. Tools holds at most 64, Grants at most 64.
// GrantsOverridden means gormlin.json supplies this origin's whole grant entry,
// so Forget cannot remove it.
type WebMCPActiveTab struct {
	TabID            string              `json:"tab_id"`
	Origin           string              `json:"origin,omitempty"`
	URL              string              `json:"url"`
	RegistryState    WebMCPRegistryState `json:"registry_state"`
	Cause            string              `json:"cause,omitempty"`
	Tools            []WebMCPSiteTool    `json:"tools"`
	Grants           []WebMCPGrantView   `json:"grants"`
	GrantsOverridden bool                `json:"grants_overridden_by_gormlin_json"`
}

// WebMCPSiteTool is one registered tool without its description or schema.
// Name and Title are page-authored. Digest is "sha256:" plus 64 hex digits
// over the canonical JSON of the tool's name, title, description,
// input_schema, annotations, kind and autosubmit; internal/webmcp/digest.go is
// its one implementation, and stored grants, the Palace index and the agent's
// list all carry the same value.
type WebMCPSiteTool struct {
	Name        string                `json:"name"`
	Title       string                `json:"title,omitempty"`
	Kind        WebMCPToolKind        `json:"kind"`
	Annotations WebMCPToolAnnotations `json:"annotations"`
	Autosubmit  bool                  `json:"autosubmit,omitempty"`
	Digest      string                `json:"digest"`
	Grant       WebMCPGrant           `json:"grant"`
}

// WebMCPGrantView is one stored grant for the active origin, whether or not
// the tool is registered right now. Decision is allow or deny.
type WebMCPGrantView struct {
	Tool      string      `json:"tool"`
	Decision  WebMCPGrant `json:"decision"`
	Digest    string      `json:"digest"`
	DecidedAt time.Time   `json:"decided_at"`
	// HandEdited is true when this decision was written outside AnswerConsent
	// and ForgetGrant: a hand edit of settings.json or gormlin.json, or a file
	// write by an agent.
	HandEdited bool `json:"hand_edited"`
}

// WebMCPConsentTool is the tool a consent asks about. Description is the
// site's text clipped to 1024 units (DescriptionClipped says so); the UI shows
// it, the title and the page title only inside "Written by the site".
type WebMCPConsentTool struct {
	Name               string                `json:"name"`
	Title              string                `json:"title,omitempty"`
	Description        string                `json:"description"`
	DescriptionClipped bool                  `json:"description_clipped"`
	Kind               WebMCPToolKind        `json:"kind"`
	Annotations        WebMCPToolAnnotations `json:"annotations"`
	Autosubmit         bool                  `json:"autosubmit,omitempty"`
	Digest             string                `json:"digest"`
}

// WebMCPPendingConsent is one open consent prompt. It closes when answered or
// when the agent operation ends; it has no time limit.
//   - URL: redacted, ≤1024 bytes. PageTitle: the tab's title, ≤256 units.
//   - InputPreview: the agent's input pretty-printed, cut at 2048 bytes
//     (InputPreviewClipped says so); InputBytes is the whole input's size.
//   - ChangedFields: digest field names (description, input_schema, ...) that
//     differ from a stored allow; empty unless that is why it prompts.
//   - AlwaysOffered: false when the tool claims consequential, so the UI hides
//     Always allow and AnswerConsent refuses allow_always.
type WebMCPPendingConsent struct {
	ConsentID           OpaqueID          `json:"consent_id"`
	OperationID         OpaqueID          `json:"operation_id"`
	ConversationID      OpaqueID          `json:"conversation_id"`
	ToolCallID          string            `json:"tool_call_id"`
	TabID               string            `json:"tab_id"`
	Origin              string            `json:"origin"`
	URL                 string            `json:"url"`
	PageTitle           string            `json:"page_title"`
	Tool                WebMCPConsentTool `json:"tool"`
	InputPreview        string            `json:"input_preview"`
	InputPreviewClipped bool              `json:"input_preview_clipped"`
	InputBytes          int               `json:"input_bytes"`
	ChangedFields       []string          `json:"changed_fields"`
	AlwaysOffered       bool              `json:"always_offered"`
	CreatedAt           time.Time         `json:"created_at"`
}

// WebMCPOpenInteraction is a page waiting for the operator in the Browser
// (options.requestUserInteraction). InteractionID is minted by the host for
// the operator surface; it is not the page's interaction_id. It closes when
// the page's callback settles, on Decline, or when the call is stopped; it has
// no time limit.
type WebMCPOpenInteraction struct {
	InteractionID  OpaqueID  `json:"interaction_id"`
	OperationID    OpaqueID  `json:"operation_id"`
	ConversationID OpaqueID  `json:"conversation_id"`
	ToolCallID     string    `json:"tool_call_id"`
	TabID          string    `json:"tab_id"`
	Origin         string    `json:"origin"`
	Tool           string    `json:"tool"`
	OpenedAt       time.Time `json:"opened_at"`
}

// WebMCPConsentDecision is the operator's answer to a consent, or the stored
// grant's decision that stood in for one (allow, deny).
type WebMCPConsentDecision string

const (
	WebMCPConsentAllowOnce   WebMCPConsentDecision = "allow_once"
	WebMCPConsentAllowAlways WebMCPConsentDecision = "allow_always" // writes an allow grant first
	WebMCPConsentDenyOnce    WebMCPConsentDecision = "deny_once"    // refuses this call, writes no grant
	WebMCPConsentDeny        WebMCPConsentDecision = "deny"         // writes a deny grant
	WebMCPConsentAllow       WebMCPConsentDecision = "allow"        // stored allow only
)

// WebMCPConsentSource says who decided a call's consent.
type WebMCPConsentSource string

const (
	WebMCPConsentOperator    WebMCPConsentSource = "operator"
	WebMCPConsentStoredAllow WebMCPConsentSource = "stored_allow"
	WebMCPConsentStoredDeny  WebMCPConsentSource = "stored_deny"
)

// WebMCPConsentAnswer answers one pending consent with allow_once,
// allow_always, deny_once or deny. When writing the grant fails, the answer is refused
// with ERR-WEBMCP-GRANTS-UNAVAILABLE and the consent stays open.
type WebMCPConsentAnswer struct {
	ConsentID OpaqueID              `json:"consent_id"`
	CommandID OpaqueID              `json:"command_id"`
	Decision  WebMCPConsentDecision `json:"decision"`
}

// WebMCPConsentReply confirms the decision; GrantWritten is true when
// settings.json now holds the matching allow or deny grant.
type WebMCPConsentReply struct {
	ConsentID    OpaqueID              `json:"consent_id"`
	CommandID    OpaqueID              `json:"command_id"`
	Decision     WebMCPConsentDecision `json:"decision"`
	GrantWritten bool                  `json:"grant_written"`
}

// WebMCPInteractionDecline is the one operator answer to an open interaction.
// Show browser is a frontend stage switch and sends nothing.
type WebMCPInteractionDecision string

const WebMCPInteractionDecline WebMCPInteractionDecision = "decline"

// WebMCPInteractionAnswer declines one open interaction; the page's promise
// rejects with NotAllowedError.
type WebMCPInteractionAnswer struct {
	InteractionID OpaqueID                  `json:"interaction_id"`
	CommandID     OpaqueID                  `json:"command_id"`
	Decision      WebMCPInteractionDecision `json:"decision"`
}

// WebMCPInteractionReply confirms the decline.
type WebMCPInteractionReply struct {
	InteractionID OpaqueID                  `json:"interaction_id"`
	CommandID     OpaqueID                  `json:"command_id"`
	Decision      WebMCPInteractionDecision `json:"decision"`
}

// WebMCPGrantForget removes one stored grant. Origin and Tool are exactly the
// values State reported for it.
type WebMCPGrantForget struct {
	Origin    string   `json:"origin"`
	Tool      string   `json:"tool"`
	CommandID OpaqueID `json:"command_id"`
}

// WebMCPForgetOutcome is what a forget did.
type WebMCPForgetOutcome string

// Outcomes of a forget.
const (
	WebMCPForgetRemoved    WebMCPForgetOutcome = "removed"                    // settings.json no longer holds it
	WebMCPForgetOverridden WebMCPForgetOutcome = "overridden_by_gormlin_json" // gormlin.json still supplies it
)

// WebMCPGrantForgetReply reports what the forget did. An overridden origin is
// reported, never treated as removed.
type WebMCPGrantForgetReply struct {
	Origin    string              `json:"origin"`
	Tool      string              `json:"tool"`
	CommandID OpaqueID            `json:"command_id"`
	Outcome   WebMCPForgetOutcome `json:"outcome"`
}
