package conversation

import (
	"context"
	"encoding/json"
	"strings"
	"time"

	"github.com/jeffpierce/gormlin/internal/config"
	"github.com/jeffpierce/gormlin/internal/seam"
)

type canonicalChildAdmission struct {
	cmd           seam.ChildCreateCommand
	acceptedJSON  []byte
	agent         *config.PreparedStandingAgent
	agentErr      error
	agentRecovery PreparedAgentRecovery
	owner         *ChildAdmissionOwner
	hook          *ChildAdmissionCommitHook
}

// PreparedChildAdmission may cross a caller-owned writer boundary. Its
// Palace definition is resolved before that writer and verified inside it.
type PreparedChildAdmission struct{ inner canonicalChildAdmission }

func (s *Store) PrepareChildAdmission(ctx context.Context, input seam.ChildCreateCommand) (PreparedChildAdmission, error) {
	prepared, err := prepareChildAdmission(input)
	if err != nil {
		return PreparedChildAdmission{}, err
	}
	prepared.agent, prepared.agentErr = s.prepareAgentDefinition(ctx, prepared.cmd.ExpectedConfigRevision, prepared.cmd.ChildStandingAgentID)
	prepared.agentRecovery = summarizePreparedAgentFailure(prepared.agentErr)
	return PreparedChildAdmission{inner: prepared}, nil
}

func prepareChildAdmission(input seam.ChildCreateCommand) (canonicalChildAdmission, error) {
	cmd, acceptedJSON, err := canonicalizeChildCommand(input)
	if err != nil {
		return canonicalChildAdmission{}, err
	}
	return canonicalChildAdmission{cmd: cmd, acceptedJSON: acceptedJSON}, nil
}

func (s *Store) admitChildCore(ctx context.Context, producer *WorkProducer, input seam.ChildCreateCommand, parentBinding *seam.WorkBindingIntent) (seam.ChildAdmission, error) {
	if s == nil || s.homes == nil {
		return seam.ChildAdmission{}, admissionProtocol("store_unavailable", "The conversation store is unavailable.")
	}
	prepared, err := prepareChildAdmission(input)
	if err != nil {
		return seam.ChildAdmission{}, err
	}
	return s.admitChildPrepared(ctx, producer, prepared, parentBinding, nil)
}

func (s *Store) admitChildPrepared(ctx context.Context, producer *WorkProducer, prepared canonicalChildAdmission, parentBinding *seam.WorkBindingIntent, parentRouteModel *seam.RouteModelCoordinate) (out seam.ChildAdmission, err error) {
	ctx, flushNotifications := stateNotificationScope(ctx)
	defer flushNotifications()
	if s == nil || s.homes == nil {
		return out, admissionProtocol("store_unavailable", "The conversation store is unavailable.")
	}
	if err = producer.validFor(s); err != nil {
		return out, err
	}
	cmd, acceptedJSON := prepared.cmd, prepared.acceptedJSON
	if cmd.RouteModel == nil && s.workBindingValidator == nil {
		return out, configAdmissionError("binding_validator_missing", "The work binding authority is not configured.")
	}
	if err = producer.lifetime.Err(); err != nil {
		return out, producerUnavailable("producer_capability_ended")
	}
	if err = producer.validator(ctx, producer.identity, cmd.ProducerRevision); err != nil {
		return out, typedAdmissionError(err, seam.CodeRouteUnavailable, seam.PhaseRouting, "producer_resource_refused", "The producer resource is unavailable.")
	}
	if err = producer.lifetime.Err(); err != nil {
		return out, producerUnavailable("producer_capability_ended")
	}
	parent, err := validateProducerParent(ctx, producer.identity, cmd)
	if err != nil {
		return out, err
	}
	var accepted canonicalChildCommand
	if err = json.Unmarshal(acceptedJSON, &accepted); err != nil {
		return out, admissionProtocol("command_encoding", "The accepted child command could not be read back.")
	}
	claim, err := reserveOwnedCommand(commandOwnerChild, cmd.CommandID, accepted)
	if err != nil {
		return out, err
	}
	// The child creation owner and retained job carry any possible effect.
	defer claim.finish(true)
	origin := childAdmissionOrigin(cmd.CommandID)
	prior, err := s.replayChildAdmission(ctx, producer.identity, origin, accepted, parentBinding, parentRouteModel)
	if err != nil || prior.WorkOriginID != "" {
		return prior, err
	}
	operatorGrant, grantErr := childAdmissionGrant(producer, cmd)
	if grantErr != nil {
		return out, grantErr
	}
	if err = s.freezeChildOperatorCeiling(operatorGrant, cmd.ChildStandingAgentID, cmd.ExpectedConfigRevision); err != nil {
		return out, err
	}
	if err = validateStandingAgent(ctx, cmd.ChildStandingAgentID); err != nil {
		return out, err
	}
	if cmd.ParentWorkOriginID != nil {
		finishParent, parentErr := s.beginParentChildOperation(ctx, *cmd.ParentWorkOriginID, cmd.Destination)
		if parentErr != nil {
			return out, parentErr
		}
		finishAfterStateNotifications(ctx, finishParent)
	}
	if err = validateParentOrigin(ctx, cmd.ParentWorkOriginID, cmd.Destination); err != nil {
		return out, err
	}
	if cmd.OriginalAttachment != nil {
		attachment := cmd.OriginalAttachment
		if _, err = validateAttachment(ctx, attachment.AttachmentID); err != nil {
			return out, err
		}
	}
	if err = s.validateWorkSelection(ctx, cmd.ExpectedConfigRevision, cmd.Binding, cmd.RouteModel); err != nil {
		return out, typedAdmissionError(err, seam.CodeConfigInvalid, seam.PhaseValidation, "selection_refused", "The requested work route and model are not available.")
	}
	if err = producer.lifetime.Err(); err != nil {
		return out, producerUnavailable("producer_capability_ended")
	}
	if prepared.agentErr != nil {
		if prepared.owner != nil && prepared.owner.AgentFailureSelection != nil {
			prepared.owner.AgentFailureSelection.selectFailure(prepared.agentRecovery)
		}
		return out, prepared.agentErr
	}
	if err = s.validateChildDefinition(ctx, cmd.ExpectedConfigRevision, cmd.ChildStandingAgentID, prepared.agent); err != nil {
		return out, err
	}
	rootID, err := parentRoot(ctx, cmd.Source.ConversationID)
	if err != nil {
		return out, err
	}
	// The request remains canonical for replay. The receipt and lineage record
	// the observed parent, as result publication uses that exact owner's inbox.
	if parent != cmd.Source {
		childLog(s).InfoContext(ctx, "conversation.child.parent_advanced", "module", "conversation",
			"command_id", cmd.CommandID, "work_origin_id", origin, "producer_kind", producer.identity.Kind, "producer_resource_id", producer.identity.ResourceID,
			"parent_conversation_id", parent.ConversationID, "parent_standing_agent_id", parent.StandingAgentID,
			"requested_head_id", cmd.Source.HeadID, "requested_generation", cmd.Source.Generation,
			"observed_head_id", parent.HeadID, "observed_generation", parent.Generation,
			"cause", "same parent owner advanced", "effect", "use the observed parent for the child admission and result provenance")
	}
	title := strings.TrimSpace(cmd.Title)
	source := "explicit"
	if title == "" {
		title = "New conversation"
		source = "pending"
	}
	child := seam.ConversationCoordinate{ConversationID: seam.NewOpaqueID(), StandingAgentID: cmd.ChildStandingAgentID, HeadID: seam.NewOpaqueID()}
	creation, err := beginChildCreation(s.homes, child.ConversationID)
	if err != nil {
		return out, err
	}
	defer creation.finish()
	child, err = createRootWithTitleSourceAt(ctx, child, title, source, conversationChildAuthority{WorkOriginID: origin, Grant: operatorGrant.Clone()})
	if err != nil {
		return out, err
	}
	if cmd.Effort != "" {
		_, _, _, err = mutateConversationChoice(ctx, child.ConversationID, func(prior liveModelChoice, _ bool) (liveModelChoice, bool) {
			prior.effort = cmd.Effort
			return prior, true
		})
		if err != nil {
			return out, err
		}
		childLog(s).Info("child.effort_set", "module", "conversation", "conversation_id", child.ConversationID, "effort", cmd.Effort, "upstream", cmd.Upstream != nil)
	}
	if source == "pending" {
		if _, err = setPendingInputTitle(ctx, child.ConversationID, cmd.Input); err != nil {
			return out, err
		}
	}
	if err = joinSetChildLineage(ctx, child.ConversationID, rootID, parent.ConversationID, parent.HeadID); err != nil {
		return out, err
	}
	var childAttachment *seam.ConversationAttachment
	if cmd.OriginalAttachment != nil {
		a, openErr := openAttachment(ctx, cmd.OriginalAttachment.Endpoint, child.ConversationID)
		if openErr != nil {
			return out, openErr
		}
		childAttachment = &a
	}
	created := time.Now().UTC()
	traceID, parentUnitID := spawnTraceParent(ctx)
	out = seam.ChildAdmission{SchemaVersion: seam.ChildAdmissionSchema, WorkOriginID: origin,
		CommandID: cmd.CommandID, OperationID: seam.NewOpaqueID(), TraceID: traceID, ParentUnitID: parentUnitID, ReceiptID: seam.NewOpaqueID(),
		Producer: producer.identity, ProducerRevision: cmd.ProducerRevision, ParentWorkOriginID: cmd.ParentWorkOriginID, OperatorGrant: operatorGrant,
		Source: parent, Destination: parent, Child: child, RootConversationID: rootID,
		Binding: cmd.Binding, RouteModel: cmd.RouteModel, ConfigRevision: cmd.ExpectedConfigRevision, Attachment: childAttachment,
		Upstream: cmd.Upstream, CreatedAt: created}
	finishChild, err := s.beginFreshChildOperation(ctx, out.WorkOriginID)
	if err != nil {
		return out, err
	}
	finishAfterStateNotifications(ctx, finishChild)
	if prepared.owner != nil {
		if err = creation.markPossible(out); err != nil {
			return out, err
		}
		if err = s.finishOwnedChild(ctx, producer, cmd, out, *prepared.owner, parentBinding, parentRouteModel); err != nil {
			return out, err
		}
		creation.complete()
		return out, nil
	}
	var enroll []seam.WorkExecutionEnroll
	if parentBinding != nil {
		enroll = append(enroll, seam.WorkExecutionEnroll{WorkOriginID: out.WorkOriginID, ProducerRevision: cmd.ProducerRevision, ExpectedConfigRevision: cmd.ExpectedConfigRevision, ParentBinding: parentBinding})
	}
	if parentRouteModel != nil {
		enroll = append(enroll, seam.WorkExecutionEnroll{WorkOriginID: out.WorkOriginID, ProducerRevision: cmd.ProducerRevision, ExpectedConfigRevision: cmd.ExpectedConfigRevision, ParentRouteModel: parentRouteModel})
	}
	record := childOriginRecord{Admission: out, Command: accepted}
	if len(enroll) > 0 {
		// The parent selection is kept with the assignment so a child that ends
		// with the host can still be delivered to its parent after a restart.
		record.Delivery = &enroll[0]
	}
	if err = creation.markPossible(out); err != nil {
		return out, err
	}
	if err = s.saveChildOriginContext(ctx, record); err != nil {
		return out, err
	}
	creation.complete()
	if err = s.finishOrdinaryChildAdmission(ctx, producer, out, enroll, prepared.hook); err != nil {
		return out, err
	}

	return out, nil
}

func (s *Store) AdmitExecutableSelectionPreparedChild(ctx context.Context, producer *WorkProducer, prepared PreparedChildAdmission, parentBinding *seam.WorkBindingIntent, parentRouteModel *seam.RouteModelCoordinate) (seam.ChildAdmission, error) {
	if (parentBinding == nil) == (parentRouteModel == nil) {
		return seam.ChildAdmission{}, admissionProtocol("parent_selection", "Exactly one parent result selection is required.")
	}
	return s.admitChildPrepared(ctx, producer, prepared.inner, parentBinding, parentRouteModel)
}

// AdmitExecutableRouteModelChild is the binding-free counterpart used by
// DAG route/model choices. The parent-result target is preserved separately
// from the child route, since a child may execute through another account.
func (s *Store) AdmitExecutableRouteModelChild(ctx context.Context, producer *WorkProducer, input seam.ChildCreateCommand, parent seam.RouteModelCoordinate) (seam.ChildAdmission, error) {
	if input.RouteModel == nil || !validWorkRouteSelection(parent.RouteModelIntent) || !parent.ProvenanceValid() {
		return seam.ChildAdmission{}, admissionProtocol("route_model_parent", "Child dispatch and parent result choices must both be explicit.")
	}
	if s == nil || s.homes == nil {
		return seam.ChildAdmission{}, admissionProtocol("store_unavailable", "The conversation store is unavailable.")
	}
	prepared, err := prepareChildAdmission(input)
	if err != nil {
		return seam.ChildAdmission{}, err
	}
	return s.admitChildPrepared(ctx, producer, prepared, nil, &parent)
}

// AdmitExecutableChildCore joins child admission and enrollment to the store.
func (s *Store) AdmitExecutableChildCore(ctx context.Context, producer *WorkProducer, input seam.ChildCreateCommand, parentBinding seam.WorkBindingIntent) (seam.ChildAdmission, error) {
	if s == nil || s.homes == nil {
		return seam.ChildAdmission{}, admissionProtocol("store_unavailable", "The conversation store is unavailable.")
	}
	return s.admitChildCore(ctx, producer, input, &parentBinding)
}

// AdmitExecutableSelectionChildCore admits any explicit child selection and joins its
// execution enrollment to either a legacy binding or a route/model parent target.
func (s *Store) AdmitExecutableSelectionChildCore(ctx context.Context, producer *WorkProducer, input seam.ChildCreateCommand, parentBinding *seam.WorkBindingIntent, parentRouteModel *seam.RouteModelCoordinate) (seam.ChildAdmission, error) {
	if (parentBinding == nil) == (parentRouteModel == nil) {
		return seam.ChildAdmission{}, admissionProtocol("parent_selection", "Exactly one parent result selection is required.")
	}
	if s == nil || s.homes == nil {
		return seam.ChildAdmission{}, admissionProtocol("store_unavailable", "The conversation store is unavailable.")
	}
	prepared, err := prepareChildAdmission(input)
	if err != nil {
		return seam.ChildAdmission{}, err
	}
	return s.admitChildPrepared(ctx, producer, prepared, parentBinding, parentRouteModel)
}
