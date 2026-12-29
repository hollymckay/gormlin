package conversation

import (
	"encoding/json"

	"github.com/jeffpierce/gormlin/internal/seam"
)

// prepared builds the send of this dispatch: the origin's own input for its
// first invocation, else what waits in the conversation or the host's message
// that opens the next turn of a Jobs task.
func (w *WorkDispatch) prepared(origin dispatchOrigin) (seam.SendCommand, error) {
	raw, _ := json.Marshal(w.command.ClientCapabilities)
	var capabilities seam.ClientCapabilities
	if err := json.Unmarshal(raw, &capabilities); err != nil {
		return seam.SendCommand{}, err
	}
	target := w.command.Target
	input := origin.input
	if origin.kind == "child" && w.command.Sequence <= 1 {
		rec, err := w.store.readChildRecord(w.command.WorkOriginID)
		if err != nil {
			return seam.SendCommand{}, err
		}
		input = rec.Command.Input
	}
	var inboxIDs []seam.OpaqueID
	var inboxBatch []seam.InboxItem
	if w.command.Sequence > 1 {
		inboxIDs = append([]seam.OpaqueID(nil), w.command.InboxItems...)
		inboxBatch = w.inboxBatch()
		if input = seam.InboxContent(inboxBatch); w.command.HostInput != "" && len(inboxBatch) == 0 {
			input = seam.TextContent(w.command.HostInput)
		}
	}
	return seam.SendCommand{Envelope: seam.Envelope{SchemaVersion: seam.SchemaSendCommand, ConfigRevision: seam.ConfigRevisionInt(int64(w.command.ExpectedConfigRevision))},
		OperatorGrant: origin.operatorGrant.Clone(), CommandID: w.command.CommandID, StandingAgentID: target.StandingAgentID, ConversationID: target.ConversationID,
		ConversationHeadID: target.HeadID, ExpectedConversationGeneration: target.Generation, MessageID: w.messageID, MessageGeneration: seam.FirstMessageGeneration,
		ModelBindingID: origin.binding.ModelBindingID, ExecutionMode: workSelectionMode(origin), RouteModel: workRouteIntent(origin.routeModel), Input: input, InboxItems: inboxIDs, InboxBatch: inboxBatch, Stream: w.command.Stream, ClientCapabilities: capabilities,
		Origin: &seam.AcceptedOrigin{Kind: "work", AttachmentCoordinate: seam.AttachmentCoordinate{Endpoint: w.owner, ConversationID: target.ConversationID},
			Work: &seam.AcceptedWorkOrigin{WorkOriginID: w.command.WorkOriginID, OriginOperationID: origin.operationID, InvocationID: w.invocationID, OriginKind: origin.kind, Producer: w.producer.identity}}}, nil
}

// inboxBatch is what waited in the conversation, opened by what the turn carries
// of a cut one (carriedInput) and by the host's message when both go
// (NextTaskTurn.Answers, or only image notes waited). The message is an item of
// the batch like the rest, since a turn that carries a batch is read by its
// items: by the provider view, by the chat and in the transcript.
func (w *WorkDispatch) inboxBatch() []seam.InboxItem {
	batch, waited := append([]seam.InboxItem(nil), w.command.Carried...), w.command.InboxBatch
	if others := append(waited[:len(waited):len(waited)], batch...); w.command.HostInput != "" && len(others) != 0 {
		batch = append(batch, hostMessage(w.command.CommandID, w.command.Target.ConversationID, seam.TextContent(w.command.HostInput), others[0].CreatedAt))
	}
	return append(batch, waited...)
}

// claimed is the send as its inbox claim checks it: only what waited in the
// conversation, without what the host put in, which was never queued.
func (w *WorkDispatch) claimed(cmd seam.SendCommand) seam.SendCommand {
	if len(cmd.InboxItems) != 0 {
		cmd.InboxBatch, cmd.Input = w.command.InboxBatch, seam.InboxContent(w.command.InboxBatch)
	}
	return cmd
}
