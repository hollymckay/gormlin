package review

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"unicode/utf8"

	"github.com/jeffpierce/gormlin/internal/config"
	"github.com/jeffpierce/gormlin/internal/conversation"
	"github.com/jeffpierce/gormlin/internal/seam"
)

const maxFeedbackBytes = 64 << 10

type FeedbackResource struct {
	Worktree     *seam.WorktreeOrigin       `json:"worktree,omitempty"`
	RunReviewSet *RunFeedbackSource         `json:"run_review_set,omitempty"`
	Command      seam.ReviewCommand         `json:"command"`
	Identity     seam.DAGWorkerIdentity     `json:"identity"`
	RootIdentity seam.DAGWorkerIdentity     `json:"root_identity"`
	Target       seam.DAGWorkerTarget       `json:"target"`
	Binding      seam.WorkBindingIntent     `json:"binding"`
	RouteModel   *seam.RouteModelCoordinate `json:"route_model,omitempty"`
	Producer     seam.WorkProducerIdentity  `json:"producer"`
	Delivery     seam.ReviewFeedbackReceipt `json:"delivery"`
}

type FeedbackAuthority struct {
	store         *Store
	conversations *conversation.Store
	readConfig    func(context.Context) (config.Snapshot, error)
	lifetime      context.Context
}

func NewFeedbackAuthority(store *Store, conversations *conversation.Store,
	readConfig func(context.Context) (config.Snapshot, error), lifetime context.Context) *FeedbackAuthority {
	if store == nil || conversations == nil || readConfig == nil || lifetime == nil {
		return nil
	}
	return &FeedbackAuthority{store: store, conversations: conversations, readConfig: readConfig, lifetime: lifetime}
}

func (a *FeedbackAuthority) RequestChanges(ctx context.Context, endpoint seam.SurfaceEndpoint, command seam.ReviewCommand) (seam.ReviewActionReceipt, error) {
	if a == nil || a.store == nil || a.store.book == nil || a.conversations == nil || a.lifetime == nil || a.lifetime.Err() != nil {
		return seam.ReviewActionReceipt{}, errors.New("review: feedback authority unavailable")
	}
	if command.Action != "request_changes" || command.CommandID == "" || command.ProposalID == "" ||
		command.Revision < 1 || command.Digest == "" || command.Path != "" || command.LocationID != "" ||
		strings.TrimSpace(command.Feedback) == "" || !utf8.ValidString(command.Feedback) || len(command.Feedback) > maxFeedbackBytes {
		return seam.ReviewActionReceipt{}, invalidFeedbackCommand()
	}
	raw, err := json.Marshal(command)
	if err != nil {
		return seam.ReviewActionReceipt{}, err
	}
	// A failed configuration refresh must not prevent replay of an already
	// retained command.
	snapshot, configErr := a.readConfig(ctx)
	var replay seam.ReviewActionReceipt
	var replayed bool
	var row proposalRow
	err = a.store.book.with(func() error {
		if saved := a.store.book.actionByCommand(string(endpoint.PrincipalID), string(command.CommandID)); saved != nil {
			replayed = true
			var e error
			replay, e = a.replayFeedbackLocked(ctx, saved.Task, command, saved.State)
			return e
		}
		if configErr != nil {
			return configErr
		}
		found, e := a.store.book.proposal(string(command.ProposalID), string(endpoint.PrincipalID))
		if e != nil {
			return e
		}
		if row = *found; row.Proposal.Worktree != nil {
			row.Proposal, e = a.store.book.wholeProposal(found)
		}
		return e
	})
	if replayed || err != nil {
		return replay, err
	}
	if row.OriginKind == "run_review_set" {
		return a.requestRunChanges(ctx, endpoint, command, raw, snapshot.Revision)
	}
	proposal := row.Proposal
	if proposal.Worktree != nil {
		return a.requestWorktreeChanges(ctx, endpoint, command, raw, row, snapshot.Revision)
	}
	identity, err := a.store.book.identity(&row)
	if err != nil {
		return seam.ReviewActionReceipt{}, err
	}
	if proposal.Revision != command.Revision || proposal.Snapshot.Digest != command.Digest ||
		proposal.State != "proposed" || identity.OperationID == "" || identity.ToolCallID == "" {
		return seam.ReviewActionReceipt{}, errors.New("review: request-changes target is stale or no longer proposed")
	}
	var target seam.DAGWorkerTarget
	var root seam.DAGWorkerIdentity
	var binding seam.WorkBindingIntent
	var routeModel *seam.RouteModelCoordinate
	var parent *seam.OpaqueID
	chat := chatRun(proposal.RunID)
	if chat { // the wake runs as that conversation's own next turn, on its model
		target = chatTarget(identity)
		target.RunID, target.PrincipalID = proposal.RunID, endpoint.PrincipalID
	} else {
		if target, _, err = a.store.qualifyReviewOrigin(ctx, identity); err != nil {
			return seam.ReviewActionReceipt{}, err
		}
		if root, err = a.store.rootReviewIdentity(ctx, identity); err != nil {
			return seam.ReviewActionReceipt{}, err
		}
		if binding, routeModel, err = joinWorkOriginSelection(ctx, target.WorkOriginID); err != nil {
			return seam.ReviewActionReceipt{}, err
		}
		if (binding.ModelBindingID == "") == (routeModel == nil) {
			return seam.ReviewActionReceipt{}, errors.New("review: proposing model selection is unavailable")
		}
		parent = &target.WorkOriginID
	}
	if target.Child.ConversationID == "" {
		return seam.ReviewActionReceipt{}, errors.New("review: the proposing agent's conversation is unknown")
	}
	current, err := a.conversations.ReadConversationCoordinate(ctx, target.Child.ConversationID)
	if err != nil {
		return seam.ReviewActionReceipt{}, err
	}

	task := seam.NewOpaqueID()
	producerIdentity := seam.WorkProducerIdentity{Kind: "review.feedback", ResourceID: task, PrincipalID: target.PrincipalID, StandingAgentID: target.Child.StandingAgentID, ConversationID: target.Child.ConversationID}
	resource := FeedbackResource{Command: command, Identity: identity, RootIdentity: root, Target: target, Binding: binding, RouteModel: routeModel, Producer: producerIdentity}
	undo, replay, replayed, err := a.retainFeedbackRequest(endpoint, command, raw, task, resource)
	if replayed || err != nil {
		return replay, err
	}
	producer, err := a.openProducer(ctx, task, producerIdentity)
	if err != nil {
		undo()
		return seam.ReviewActionReceipt{}, err
	}
	input := seam.WakeCreateCommand{CommandID: command.CommandID, ProducerRevision: 1, InboxOrigin: "operator", InboxSourceRef: seam.InboxSourceReviewFeedback, ParentWorkOriginID: parent, Source: current, Destination: current, Binding: binding, RouteModel: routeModel, ExpectedConfigRevision: snapshot.Revision,
		Input: reviewFeedbackContent(command)}
	if chat {
		input.Input.Blocks[0].Text += "\n\nPropose the revised change with dag review_publish and feedback_item_id from this inbox item."
	}
	wake, err := a.conversations.AdmitInboxWake(ctx, producer, input)
	if err != nil {
		undo()
		return seam.ReviewActionReceipt{}, fmt.Errorf("review: admit feedback wake: %w", err)
	}
	resource.Delivery = seam.ReviewFeedbackReceipt{WorkOriginID: wake.WorkOriginID, OperationID: wake.OperationID, ReceiptID: wake.ReceiptID, WakeSequence: wake.WakeSequence, ExecutionState: "queued"}
	if err = a.settleFeedbackDelivery(task, resource); err != nil {
		return seam.ReviewActionReceipt{}, err
	}
	a.store.log.Info("review feedback queued", "module", "review", "receipt", true,
		"command_id", command.CommandID, "proposal_id", command.ProposalID, "task_id", task,
		"work_origin_id", wake.WorkOriginID, "operation_id", wake.OperationID, "receipt_id", wake.ReceiptID,
		"conversation_id", current.ConversationID, "generation", current.Generation,
		"wake_sequence", wake.WakeSequence, "config_revision", snapshot.Revision)
	return seam.ReviewActionReceipt{TaskID: task, CommandID: command.CommandID, ProposalID: command.ProposalID, Action: command.Action, State: "queued", Feedback: &resource.Delivery}, nil
}

func invalidFeedbackCommand() error {
	return seam.TypedError{Code: seam.Code("ERR-REVIEW-INVALID"), Phase: seam.PhaseValidation,
		Retryability: seam.RetryNever, Fallback: seam.FallbackNever, Resumption: seam.ResumptionNone,
		Presentation: seam.PresentationUserAction, Message: "The review request-changes command is invalid."}
}

func (a *FeedbackAuthority) replayFeedbackLocked(ctx context.Context, task string, command seam.ReviewCommand, state string) (seam.ReviewActionReceipt, error) {
	resource, err := a.store.feedbackResourceLocked(ctx, seam.OpaqueID(task))
	if err != nil {
		return seam.ReviewActionReceipt{}, err
	}
	if resource.Delivery.WorkOriginID == "" && state != "interrupted" {
		return seam.ReviewActionReceipt{}, errors.New("review: saved request-changes delivery is missing")
	}
	return seam.ReviewActionReceipt{TaskID: seam.OpaqueID(task), CommandID: command.CommandID, ProposalID: command.ProposalID, Action: command.Action, State: seam.ReviewActionState(state), Feedback: &resource.Delivery}, nil
}

func (a *FeedbackAuthority) openProducer(ctx context.Context, task seam.OpaqueID, identity seam.WorkProducerIdentity) (*conversation.WorkProducer, error) {
	validator := func(vctx context.Context, got seam.WorkProducerIdentity, revision int64) error {
		if revision != 1 || got != identity {
			return errors.New("review: feedback producer identity changed")
		}
		resource, err := a.store.readFeedbackResource(vctx, task)
		if err != nil {
			return err
		}
		if resource.Delivery.WorkOriginID != "" {
			return errors.New("review: feedback resource unavailable")
		}
		return nil
	}
	return a.conversations.NewWorkProducer(a.lifetime, identity, validator)
}

func (a *FeedbackAuthority) OpenProducer(ctx, lifetime context.Context, resourceID seam.OpaqueID) (*conversation.WorkProducer, seam.WorkProducerIdentity, error) {
	var zero seam.WorkProducerIdentity
	if a == nil || a.store == nil || a.store.book == nil || a.conversations == nil || lifetime == nil || lifetime.Err() != nil {
		return nil, zero, errors.New("review: feedback authority unavailable")
	}
	resource, err := a.store.readFeedbackResource(ctx, resourceID)
	if err != nil {
		return nil, zero, err
	}
	if resource.Delivery.WorkOriginID == "" || resource.Delivery.ExecutionState == "interrupted" {
		return nil, zero, errors.New("review: feedback delivery is not settled")
	}
	return a.producerForResource(lifetime, resource)
}

func (a *FeedbackAuthority) producerForResource(lifetime context.Context, resource FeedbackResource) (*conversation.WorkProducer, seam.WorkProducerIdentity, error) {
	if resource.Worktree != nil {
		producer, err := a.worktreeFeedbackProducer(lifetime, resource.Producer)
		return producer, resource.Producer, err
	}
	if resource.RunReviewSet != nil {
		producer, err := a.runFeedbackProducer(lifetime, resource.Producer)
		return producer, resource.Producer, err
	}
	identity := resource.Producer
	resourceID := identity.ResourceID
	validator := func(vctx context.Context, got seam.WorkProducerIdentity, revision int64) error {
		if revision != 1 || got != identity {
			return errors.New("review: feedback producer identity changed")
		}
		current, err := a.store.readFeedbackResource(vctx, resourceID)
		if err != nil {
			return err
		}
		if current.Delivery.WorkOriginID == "" {
			return errors.New("review: feedback resource unavailable")
		}
		return nil
	}
	producer, err := a.conversations.NewWorkProducer(lifetime, identity, validator)
	return producer, identity, err
}
