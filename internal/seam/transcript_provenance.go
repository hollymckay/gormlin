package seam

// TranscriptSourceKind says who sent an input: the operator, a heartbeat or
// other automated work.
type TranscriptSourceKind string

const (
	TranscriptSourceHuman     TranscriptSourceKind = "human"
	TranscriptSourceHeartbeat TranscriptSourceKind = "heartbeat"
	TranscriptSourceAutomated TranscriptSourceKind = "automated"
)

// ProvenanceOf is who sent an accepted input. Work origins are automated
// (heartbeat when a heartbeat occurrence produced them), an inbox item an
// agent wrote is automated, and everything else came from the operator.
func ProvenanceOf(origin *AcceptedOrigin) *TranscriptProvenance {
	if origin == nil {
		return &TranscriptProvenance{Kind: TranscriptSourceHuman}
	}
	if origin.Work != nil {
		p := origin.Work.Producer
		kind := TranscriptSourceAutomated
		if p.Kind == "heartbeat.occurrence" {
			kind = TranscriptSourceHeartbeat
		}
		return &TranscriptProvenance{Kind: kind, ProducerKind: p.Kind, ProducerResourceID: p.ResourceID,
			WorkOriginID: origin.Work.WorkOriginID, StandingAgentID: p.StandingAgentID, ConversationID: p.ConversationID}
	}
	if origin.InboxOperator != nil && !*origin.InboxOperator {
		return &TranscriptProvenance{Kind: TranscriptSourceAutomated}
	}
	return &TranscriptProvenance{Kind: TranscriptSourceHuman, Transport: origin.Transport}
}

// HostInputLabel is the line the model reads above an input that came without
// an inbox item and that the operator did not write; empty for the operator's.
func HostInputLabel(p *TranscriptProvenance) string {
	switch {
	case p == nil || p.Kind == TranscriptSourceHuman:
		return ""
	case p.ProducerKind == DAGRunWorkProducerKind:
		return "Message from Jobs run " + string(p.ProducerResourceID) + ":\n"
	case p.ProducerKind == MessageWorkProducerKind:
		return "Message from " + string(p.StandingAgentID) + ", the agent that started this conversation:\n"
	}
	return "Message from Host:\n"
}

// TranscriptProvenance is the sanitized source projection exposed to the
// transcript surface. Raw origin JSON, endpoint details, and input bodies
// stay inside the conversation authority.
type TranscriptProvenance struct {
	Kind TranscriptSourceKind `json:"kind"`
	// Transport is the channel an operator input arrived on ("discord" for the
	// Discord DM bridge); empty for the local GUI.
	Transport          string   `json:"transport,omitempty"`
	ProducerKind       string   `json:"producer_kind,omitempty"`
	ProducerResourceID OpaqueID `json:"producer_resource_id,omitempty"`
	WorkOriginID       OpaqueID `json:"work_origin_id,omitempty"`
	StandingAgentID    OpaqueID `json:"standing_agent_id,omitempty"`
	ConversationID     OpaqueID `json:"conversation_id,omitempty"`
}
