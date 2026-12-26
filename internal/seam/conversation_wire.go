package seam

// Schema names of the conversation catalog, journal and inbox exchanges.
const (
	SchemaConversationCatalog       = "gormlin.conversation.catalog.v1"
	SchemaConversationNew           = "gormlin.conversation.new.v1"
	SchemaConversationRename        = "gormlin.conversation.rename.v1"
	SchemaAgentConversationNew      = "gormlin.conversation.agent_new.v1"
	SchemaConversationResume        = "gormlin.conversation.resume.v1"
	SchemaConversationPromote       = "gormlin.conversation.promote.v1"
	SchemaConversationDetach        = "gormlin.conversation.detach.v1"
	SchemaConversationDuplicate     = "gormlin.conversation.duplicate.v1"
	SchemaConversationTabPreference = "gormlin.conversation.tab-preference.v1"
	SchemaConversationHydrate       = "gormlin.conversation.hydrate.v1"
	SchemaConversationHistory       = "gormlin.conversation.history.v1"
	SchemaConversationFrames        = "gormlin.conversation.frames.v1"
	SchemaViewerFramePage           = "gormlin.conversation.viewer-frame-page.v1"
	SchemaConversationAck           = "gormlin.conversation.ack.v1"

	SchemaInboxSubmit      = "gormlin.conversation.inbox.submit.v1"
	SchemaInboxEdit        = "gormlin.conversation.inbox.edit.v1"
	SchemaInboxRemove      = "gormlin.conversation.inbox.remove.v1"
	SchemaInboxList        = "gormlin.conversation.inbox.list.v1"
	SchemaConversationStop = "gormlin.conversation.stop.v1"
)

// ConversationHydrateRequest reads the transcript and pending frames of one
// open attachment.
type ConversationHydrateRequest struct {
	AttachmentCoordinate
	PagedHistory    bool `json:"paged_history,omitempty"`
	SkipModelChoice bool `json:"-"` // Host-owned while the live model projection starts.
}

// ConversationFramesRequest reads the public frames after a sequence.
type ConversationFramesRequest struct {
	AttachmentCoordinate
	AfterSequence int64 `json:"after_sequence"`
	Limit         int   `json:"limit"`
}

// ConversationAckRequest acknowledges delivered frames through a sequence.
type ConversationAckRequest struct {
	AttachmentCoordinate
	ThroughSequence int64 `json:"through_sequence"`
}

// ConversationAckReply echoes the acknowledged sequence.
type ConversationAckReply struct {
	AcknowledgedSequence int64 `json:"acknowledged_sequence"`
}

// TranscriptPage is the committed transcript of one conversation at its exact
// head. Messages keep TranscriptEntry's own field names.
type TranscriptPage struct {
	ConversationID  OpaqueID          `json:"conversation_id"`
	StandingAgentID OpaqueID          `json:"standing_agent_id"`
	HeadID          OpaqueID          `json:"head_id"`
	Generation      int               `json:"generation"`
	Messages        []TranscriptEntry `json:"messages"`
}

// ConversationHydrationReply is the hydrate exchange reply.
type ConversationHydrationReply struct {
	Attachment ConversationAttachment   `json:"attachment"`
	Transcript TranscriptPage           `json:"transcript"`
	History    *ConversationHistoryPage `json:"history,omitempty"`
	// SnapshotSequence fences subsequent frame replay.
	SnapshotSequence         int64                    `json:"snapshot_sequence"`
	PendingFrames            []ConversationFrame      `json:"pending_frames"`
	Dispatches               []DispatchStateView      `json:"dispatches"`
	LegacyTranscriptCoverage bool                     `json:"legacy_transcript_coverage"`
	ModelChoice              *ConversationModelChoice `json:"model_choice"`
}

// InboxSubmitRequest addresses an explicit conversation on the host endpoint.
type InboxSubmitRequest struct {
	ConversationID OpaqueID          `json:"conversation_id"`
	ItemID         OpaqueID          `json:"item_id"`
	Content        Content           `json:"content"`
	Mode           string            `json:"mode"`
	RouteModel     *RouteModelIntent `json:"route_model,omitempty"`
}

// InboxRemoveRequest withdraws one inbox item by identity.
type InboxRemoveRequest struct {
	ConversationID OpaqueID `json:"conversation_id"`
	ItemID         OpaqueID `json:"item_id"`
}

// InboxListRequest lists the inbox of one open attachment.
type InboxListRequest struct {
	AttachmentCoordinate
}

// InboxItemReply is the submit, edit and remove reply.
type InboxItemReply struct {
	Item InboxItem `json:"item"`
}

// InboxListReply is the inbox list reply.
type InboxListReply struct {
	Items []InboxItem `json:"items"`
}

// ConversationStopRequest stops or interrupts the running turn. A Stop is
// addressed by conversation alone: it takes no attachment id or revision, so it
// reaches the host whether or not the page holds an attachment. OperationID is
// the turn the person saw running: only that turn is stopped, so a repeated
// request never reaches the next one. Empty means whatever runs.
type ConversationStopRequest struct {
	Endpoint       SurfaceEndpoint `json:"-"`
	ConversationID OpaqueID        `json:"conversation_id"`
	Intent         InboxStopIntent `json:"intent,omitempty"`
	OperationID    OpaqueID        `json:"operation_id,omitempty"`
}

// ConversationStopReply reports what the stop reached. OperationID is the turn
// it stopped, empty when it stopped none.
type ConversationStopReply struct {
	Outcome     CancelOutcome `json:"outcome"`
	OperationID OpaqueID      `json:"operation_id,omitempty"`
}

// Schema names of the legacy single-conversation transcript read and the
// message cancel exchange.
const (
	SchemaTranscriptLoad = "gormlin.transcript.load.v1"
	SchemaMessageCancel  = "gormlin.message.cancel.v1"
)

// TranscriptLoadRequest reads one conversation's transcript; a null or empty
// conversation_id resolves the standing main first.
type TranscriptLoadRequest struct {
	ConversationID *OpaqueID `json:"conversation_id"`
}

// MessageCancelRequest names the operation to cancel. Attachment fields the
// page may add are ignored by the host.
type MessageCancelRequest struct {
	TargetOperationID OpaqueID `json:"target_operation_id"`
}

// MessageCancelReply is the honest outcome of a cancel: what was reached, never
// a promise that an effect in flight stopped.
type MessageCancelReply struct {
	TargetOperationID OpaqueID      `json:"target_operation_id"`
	Outcome           CancelOutcome `json:"outcome"`
}
