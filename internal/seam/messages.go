package seam

import (
	"encoding/json"
)

const (
	SchemaSendCommand        = "gormlin.message.send.v1"
	SchemaAccepted           = "gormlin.message.accepted.v1"
	SchemaStreamEvent        = "gormlin.message.stream.v1"
	SchemaResult             = "gormlin.message.result.v1"
	SchemaHostPromptMetadata = "gormlin.conversation.host-prompt-metadata.v1"
	SchemaReceipt            = "gormlin.message.receipt.v1"
	SchemaErrorEvent         = "gormlin.message.error.v1"
)

// Outcome is the terminal result and receipt state.
type Outcome string

const (
	OutcomeCompleted   Outcome = "completed"
	OutcomeFailed      Outcome = "failed"
	OutcomeCancelled   Outcome = "cancelled"
	OutcomeHeld        Outcome = "held"
	OutcomeInterrupted Outcome = "interrupted"
)

// AcceptanceState is the acceptance event's state enum.
type AcceptanceState string

const (
	AcceptanceAccepted AcceptanceState = "accepted"
	AcceptanceRejected AcceptanceState = "rejected"
	AcceptanceHeld     AcceptanceState = "held"
)

// SendCommand is gormlin.message.send.v1.
//
// The command is rejected before provider dispatch unless every required
// coordinate is present. Historical sends resolve a model binding; v2 sends
// resolve an observed account/route/model choice. It may not carry an API key,
// an OAuth value, a credential-file body, or an arbitrary transcript body.
type SendCommand struct {
	Envelope
	// InboxItems is host-owned context, claimed atomically with admission.
	InboxItems []OpaqueID  `json:"-"`
	InboxBatch []InboxItem `json:"-"`
	// InboxScope is which of the conversation's pending items the batch is
	// drawn from; the claim compares the batch against exactly those.
	InboxScope InboxScope `json:"-"`
	// Origin is supplied by trusted host ingress, never decoded from page JSON.
	Origin *AcceptedOrigin `json:"-"`
	// OperatorGrant is stamped by the trusted work owner, never a page.
	OperatorGrant *OperatorGrantSnapshot `json:"-"`
	// ExpectedCredentialReference is host-only provenance for a queued legacy
	// job result. A saved conversation choice may replace that selection.
	ExpectedCredentialReference CredentialReferenceID `json:"-"`

	// CommandID is unique command identity, never reused after
	// acknowledgement.
	//
	CommandID       OpaqueID `json:"command_id"`
	StandingAgentID OpaqueID `json:"standing_agent_id"`
	ConversationID  OpaqueID `json:"conversation_id"`
	// ConversationHeadID is the exact head observed by the caller. A stale
	// head is a typed conflict, not an implicit merge.
	ConversationHeadID OpaqueID `json:"conversation_head_id"`
	// ExpectedConversationGeneration is the generation read by the caller and
	// the value MessageStore compares against on commit.
	ExpectedConversationGeneration int      `json:"expected_conversation_generation"`
	MessageID                      OpaqueID `json:"message_id"`
	MessageGeneration              int      `json:"message_generation"`
	// ModelBindingID is the historical selection path. V2 uses RouteModel.
	ModelBindingID  OpaqueID       `json:"model_binding_id"`
	ExecutionMode   ExecutionMode  `json:"execution_mode"`
	ExpectedBinding *BindingIntent `json:"expected_binding,omitempty"` // page-observed identity; required at page ingress.
	// RouteModel is the v2 choice; it excludes a binding.
	RouteModel *RouteModelIntent `json:"route_model,omitempty"`
	// ChosenFromPool is the pool reference RouteModel was resolved from, set by
	// the message authority when it replaces a pool choice with the member it
	// picked (internal/message/route_pool.go). In-process only: the conversation
	// keeps the pool as its choice, while the member is this turn's coordinate.
	ChosenFromPool *RouteModelIntent `json:"-"`

	// ModelChoiceRevision is the observed conversation choice at selection.
	// It only guards the later preference write; it never gates accepted work.
	ModelChoiceRevision *int64 `json:"model_choice_revision,omitempty"`
	// Input is canonical user content; adapters do not change identity coordinates.
	Input                Content               `json:"input"`
	BrowserAnswerForward *BrowserAnswerForward `json:"browser_answer_forward,omitempty"`
	// Stream records whether the caller requires stream events.
	Stream             bool               `json:"stream"`
	ClientCapabilities ClientCapabilities `json:"client_capabilities"`
	// PolicyReference is the optional explicit retry/resumption policy
	// reference.
	//
	// The wire contract permits the reference but does not name the field, so
	// this name is a proposal.
	PolicyReference *PolicyReference `json:"policy_reference,omitempty"`
}

// PolicyReference names an explicit retry or resumption policy. No fallback
// edge is registered, so a reference here is a retry or resumption policy
// only.
type PolicyReference struct {
	PolicyID string `json:"policy_id"`
	Kind     string `json:"kind"`
}

// ClientCapabilities is the command's explicit presentation/tool needs.
// Absent capabilities are false, not inferred, which
// is exactly the zero behavior of a map lookup; use Has rather than indexing
// so that intent stays readable at call sites.
type ClientCapabilities map[string]bool

// Has reports whether the named capability was explicitly declared true.
func (c ClientCapabilities) Has(name string) bool { return c[name] }

// Content is the canonical structured content used for input, stream deltas,
// and the assistant response.
//
// Not a frozen contract shape: the wire contract types these fields as
// "structured content" without freezing an inner schema. Ordered typed blocks
// are the shape carried here so a provider adapter can translate without
// touching identity coordinates. The block names below are proposals.
type Content struct {
	Blocks []ContentBlock `json:"blocks"`
}

// ContentBlock is one ordered piece of canonical content. This is the only
// shape the runner, bridge, and transcript see: provider shaping
// happens only inside adapters, which translate to/from this block at the
// boundary.
type ContentBlock struct {
	Type ContentBlockType `json:"type"`
	// ProviderItemID preserves an actual provider item boundary for report
	// selection. Empty means unavailable; never synthesize it from ordering.
	ProviderItemID string `json:"provider_item_id,omitempty"`
	// ProviderPhase is an actual provider item phase when observed. Empty means
	// unavailable; consumers must not infer it from text or ordering.
	ProviderPhase           string             `json:"provider_phase,omitempty"`
	HostPromptMetadata      bool               `json:"-"` // Transient host note; cache prefixes end before it.
	HostGoalControlMetadata bool               `json:"-"` // Detached lifecycle projection, never saved content.
	InboxOrigin             InboxOrigin        `json:"-"` // Who wrote this inbox block; set on a detached prompt view, never saved.
	ProviderPart            *ProviderPartState `json:"provider_part,omitempty"`
	Text                    string             `json:"text,omitempty"`
	// Data carries the bytes in-process (e.g. a decoded image payload) for an
	// image block, or provider-neutral structured payload for tool blocks not
	// yet covered by ToolCall/ToolResult. It is never a raw provider response
	// body and never enters diagnostics by default. Once Size exceeds the
	// inline threshold the tools contract names, the transcript persists URI in
	// place of Data rather than the bytes themselves; an adapter that needs
	// base64 does that encoding at the provider edge so this canonical shape
	// stays provider-neutral.
	Data json.RawMessage `json:"data,omitempty"`
	// ToolCall is populated when Type is ContentBlockToolUse. It carries the
	// canonical tool-call shape of tools.go directly, rather than smuggling it
	// through Data.
	ToolCall *ToolCall `json:"tool_call,omitempty"`
	// ToolResult is populated when Type is ContentBlockToolResult. It carries
	// the canonical tool-result shape of tools.go directly, rather than
	// smuggling it through Data.
	ToolResult *ToolResult `json:"tool_result,omitempty"`
	// MediaType is the IANA media type (e.g. "image/png") for an image block.
	// Empty for text/reasoning/tool blocks.
	MediaType string `json:"media_type,omitempty"`
	// URI is the immutable object reference for bytes stored out of band, scheme
	// gormlin-objects://. Populated once Size exceeds the inline threshold
	// the tools contract names; see the Data comment above.
	URI string `json:"uri,omitempty"`
	// Filename is the original or suggested filename, when known.
	Filename string `json:"filename,omitempty"`
	// Size is the byte length of the underlying content, known even when Data
	// is empty and only URI is populated.
	Size int64 `json:"size,omitempty"`
	// Generated is present only on media a model produced (an assistant image
	// from hosted image generation, an image-output model, or a native harness
	// image tool): its provenance, or the named failure when no image was
	// stored (URI empty). See generated_media.go. Never secrets or bytes.
	Generated *GeneratedMedia `json:"generated,omitempty"`
}

// Accepted is gormlin.message.accepted.v1.
// MessageAuthority emits it only after coordinate and generation validation
// and before provider dispatch. Acceptance does not claim that the provider
// authenticated, billed, or completed the message.
type Accepted struct {
	InboxItems []InboxItem `json:"inbox_items,omitempty"`
	Envelope
	RequestSettings      *ModelRequestSettings    `json:"request_settings,omitempty"`
	PermissionTier       ResolvedPermissionTier   `json:"permission_tier"`
	OperatorGrant        *OperatorGrantSnapshot   `json:"-"`
	Workspace            *AcceptedWorkspace       `json:"workspace,omitempty"`
	NativeCatalogRefresh *NativeCatalogRefreshRef `json:"native_catalog_refresh,omitempty"`
	AgentDefinition      *AcceptedAgentDefinition `json:"accepted_agent_definition,omitempty"`
	// ProviderSnapshot is present when acceptance pins an authority-qualified
	// runtime credential generation. Absence denotes the legacy resolver path.
	ProviderSnapshot *AcceptedProviderSnapshot `json:"provider_snapshot,omitempty"`
	// Input is the immutable accepted user content retained for frame replay.
	// Rejected acceptances may omit it. It is never diagnostic log content.
	Input                          *Content              `json:"input,omitempty"`
	CommandID                      OpaqueID              `json:"command_id"`
	StandingAgentID                OpaqueID              `json:"standing_agent_id"`
	ConversationID                 OpaqueID              `json:"conversation_id"`
	ConversationHeadID             OpaqueID              `json:"conversation_head_id"`
	ExpectedConversationGeneration int                   `json:"expected_conversation_generation"`
	MessageID                      OpaqueID              `json:"message_id"`
	MessageGeneration              int                   `json:"message_generation"`
	SelectedBinding                BindingCoordinate     `json:"selected_binding"`
	SelectedRouteModel             *RouteModelCoordinate `json:"selected_route_model,omitempty"`
	State                          AcceptanceState       `json:"state"`
	// ReceiptID is reserved here for the terminal receipt so the caller can
	// correlate before any receipt row exists.
	ReceiptID OpaqueID `json:"receipt_id"`
	// Hold is required when State is AcceptanceHeld; Error when it is
	// AcceptanceRejected. Both are null on acceptance.
	Hold       *Hold                 `json:"hold"`
	Error      *TypedError           `json:"error"`
	Provenance *TranscriptProvenance `json:"provenance,omitempty"`
}

// Hold is a named operator hold, e.g. HOLD-MODEL-SELECTION-001.
//
// The field names are a proposal: the wire contract requires a hold object
// without freezing its shape. hold_id matches the hold_id key the
// provider catalogs already use.
type Hold struct {
	HoldID string `json:"hold_id"`
	Reason string `json:"reason"`
}

// StreamEventType is the stream event enum.
type StreamEventType string

const (
	StreamMessageStarted StreamEventType = "message.started"
	StreamContentDelta   StreamEventType = "content.delta"
	StreamReasoningDelta StreamEventType = "reasoning.delta"
	StreamToolStarted    StreamEventType = "tool.started"
	// StreamToolProgress is an optional intermediate event a long-running tool
	// may emit between tool.started and tool.completed. Not every tool call
	// produces one.
	StreamToolProgress     StreamEventType = "tool.progress"
	StreamToolCompleted    StreamEventType = "tool.completed"
	StreamMessageCompleted StreamEventType = "message.completed"
	StreamMessageFailed    StreamEventType = "message.failed"
	StreamMessageCancelled StreamEventType = "message.cancelled"
)

// Terminal reports whether t is one of the three terminal event types. It
// describes the type only: the Terminal field on the event is what the wire
// contract requires to be true on exactly one event, and an adapter that never
// sets it produces a terminal-framing-lost outcome, not a success.
func (t StreamEventType) Terminal() bool {
	switch t {
	case StreamMessageCompleted, StreamMessageFailed, StreamMessageCancelled:
		return true
	}
	return false
}

// StreamEvent is gormlin.message.stream.v1.
type StreamEvent struct {
	Envelope

	// StreamID is one stream for one operation generation.
	StreamID OpaqueID `json:"stream_id"`
	// Sequence starts at 0 and increases by exactly one.
	Sequence  int64           `json:"sequence"`
	EventType StreamEventType `json:"event_type"`
	MessageID OpaqueID        `json:"message_id"`
	// Delta is present for delta events. Provider content is not copied into
	// diagnostics by default.
	Delta *Content `json:"delta"`
	// ProviderItemID is the provider's own item identity when available. It is
	// never synthesized from order.
	ProviderItemID *string `json:"provider_item_id"`
	// ProviderPhase is an actual provider item phase when observed. Empty means
	// unavailable; consumers must not infer it from text or ordering.
	ProviderPhase *string `json:"provider_phase,omitempty"`
	// Terminal is true only on the one terminal event.
	Terminal bool `json:"terminal"`
	// UnderlyingCause is required for failed/cancelled outcomes when a cause
	// exists.
	UnderlyingCause *UnderlyingCause `json:"underlying_cause"`
	// ToolEvent carries the typed payload for the three tool.* event types
	// (StreamToolStarted, StreamToolProgress, StreamToolCompleted) and is nil
	// for every other event type.
	ToolEvent *ToolStreamPayload `json:"tool_event,omitempty"`
}
