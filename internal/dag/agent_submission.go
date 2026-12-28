package dag

import (
	"context"

	"github.com/jeffpierce/gormlin/internal/seam"
)

func (s *Store) createParent(ctx context.Context, cmd *seam.DAGCreateCommand) (seam.ConversationAttachment, seam.ConversationCoordinate, error) {
	var attachment seam.ConversationAttachment
	if cmd.Agent == nil {
		var err error
		attachment, err = s.conversations.ValidateAttachment(ctx, cmd.AttachmentCoordinate)
		if err != nil {
			return attachment, seam.ConversationCoordinate{}, err
		}
	} else {
		caller, err := s.conversations.ReadAcceptedToolCaller(ctx, cmd.Agent.Actor)
		if err != nil {
			return attachment, seam.ConversationCoordinate{}, err
		}
		// Only the conversation must agree (results are delivered there); its
		// head may move, and the current head is used below.
		if caller.ConversationID != cmd.ConversationID {
			return attachment, seam.ConversationCoordinate{}, invalid("agent_parent", "The Jobs system parent conversation differs from this accepted agent operation.")
		}
		if cmd.OperatorGrant == nil {
			cmd.OperatorGrant = caller.OperatorGrant.Clone()
		}
		if s.captureOperatorGrant != nil && (!cmd.OperatorGrant.Valid() || cmd.OperatorGrant.PrincipalID != cmd.Endpoint.PrincipalID) {
			return attachment, seam.ConversationCoordinate{}, held("operator_grant_missing", "The agent that submitted this run has no saved operator permissions. Start a new run.")
		}
		selectionChanged := false
		if caller.SelectedRouteModel != nil {
			selectionChanged = cmd.ParentRouteModel == nil || !seam.SameRouteModelSelection(caller.SelectedRouteModel.RouteModelIntent, cmd.ParentRouteModel.RouteModelIntent) || cmd.ParentBindingID != ""
			cmd.ParentRouteModel = seam.CloneRouteModelCoordinate(caller.SelectedRouteModel)
			cmd.ParentBindingID = ""
		} else {
			selectionChanged = cmd.ParentRouteModel != nil || caller.SelectedBinding.ModelBindingID != cmd.ParentBindingID
			cmd.ParentRouteModel = nil
			cmd.ParentBindingID = caller.SelectedBinding.ModelBindingID
		}
		if selectionChanged {
			s.log.Info("DAG parent selection derived from accepted caller", "module", "dag", "receipt", true,
				"command_id", cmd.CommandID, "operation_id", cmd.Agent.Actor.OperationID,
				"cause", "accepted_caller_selection_is_authoritative", "effect", "used accepted route or binding for the run parent")
		}
	}
	// The run's parent is the conversation as it is now. A head that moved since
	// the submitter looked (a message landed, a compaction) is not a reason to
	// refuse the run: results go to the conversation's current head either way.
	parent, err := s.conversations.ReadConversationCoordinate(ctx, cmd.ConversationID)
	if err == nil && (parent.HeadID != cmd.ExpectedHeadID || parent.Generation != cmd.ExpectedGeneration) {
		s.log.Info("DAG create uses the parent conversation's current head", "module", "dag", "command_id", cmd.CommandID,
			"conversation_id", cmd.ConversationID, "observed_head_id", cmd.ExpectedHeadID, "observed_generation", cmd.ExpectedGeneration,
			"current_head_id", parent.HeadID, "current_generation", parent.Generation, "agent", cmd.Agent != nil,
			"effect", "the run is created under the current head")
	}
	return attachment, parent, err
}

func validAgentSubmission(agent *seam.DAGAgentSubmission) bool {
	if agent == nil {
		return false
	}
	return agent.Actor.OperationID != "" && agent.Actor.ToolCallID != ""
}
