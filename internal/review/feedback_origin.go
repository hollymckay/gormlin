package review

import (
	"context"
	"encoding/json"
	"errors"
	"strconv"

	"github.com/jeffpierce/gormlin/internal/seam"
)

type reviewOriginQualifier interface {
	QualifyReviewOrigin(context.Context, seam.DAGWorkerIdentity) (seam.DAGWorkerTarget, error)
}

// feedbackResourceID finds the retained request-changes resource whose
// delivered inbox item this worker identity is executing. The delivery receipt
// the resource already retains names the shared operation and the work origin.
func (s *Store) feedbackResourceID(_ context.Context, id seam.DAGWorkerIdentity, selectedItem seam.OpaqueID) (seam.OpaqueID, error) {
	if id.Origin.Work != nil && id.Origin.Work.Producer.Kind == "review.feedback" {
		return id.Origin.Work.Producer.ResourceID, nil
	}
	var matches []seam.OpaqueID
	err := s.book.with(func() error {
		key := "operation:" + string(id.OperationID)
		if selectedItem != "" {
			key = "item:" + string(selectedItem)
		}
		if err := s.book.loadKey(key); err != nil {
			return err
		}
		for _, a := range s.book.actions {
			if a.Action != "request_changes" {
				continue
			}
			var resource FeedbackResource
			if json.Unmarshal([]byte(a.Receipt), &resource) != nil || resource.Delivery.WorkOriginID == "" {
				continue
			}
			if (selectedItem == "" && resource.Delivery.OperationID != id.OperationID) || resource.Producer.ConversationID != id.Origin.ConversationID ||
				(selectedItem != "" && resource.Delivery.WorkOriginID != selectedItem) {
				continue
			}
			matches = append(matches, seam.OpaqueID(a.Task))
		}
		return nil
	})
	if err != nil {
		return "", err
	}
	if len(matches) == 0 {
		return "", errNotFound
	}
	if len(matches) > 1 {
		return "", errors.New("review: shared inbox operation contains multiple feedback items; supply feedback_item_id")
	}
	return matches[0], nil
}

func (s *Store) isFeedbackOrigin(ctx context.Context, id seam.DAGWorkerIdentity, selectedItem seam.OpaqueID) (bool, error) {
	_, err := s.feedbackResourceID(ctx, id, selectedItem)
	if errors.Is(err, errNotFound) {
		return false, nil
	}
	return err == nil, err
}

func (s *Store) qualifyPublication(ctx context.Context, id seam.DAGWorkerIdentity, selectedItem seam.OpaqueID) (seam.DAGWorkerTarget, seam.OpaqueID, error) {
	if selectedItem != "" {
		return s.qualifyReviewOriginForItem(ctx, id, selectedItem)
	}
	isFeedback, err := s.isFeedbackOrigin(ctx, id, selectedItem)
	if err != nil {
		return seam.DAGWorkerTarget{}, "", err
	}
	if isFeedback {
		return s.qualifyReviewOriginForItem(ctx, id, selectedItem)
	}
	if !jobsWorker(id) {
		return chatTarget(id), "", nil
	}
	target, err := s.qualifyDAGOrigin(ctx, id, false)
	return target, "", err
}

// jobsWorker reports a call made by a DAG task's own work.
func jobsWorker(id seam.DAGWorkerIdentity) bool {
	return id.Origin.Kind == "work" && id.Origin.Work != nil && id.Origin.Work.Producer.Kind == seam.DAGRunWorkProducerKind
}

// chatTarget is where a change proposed from a conversation comes from: that
// conversation, with no run or task.
func chatTarget(id seam.DAGWorkerIdentity) seam.DAGWorkerTarget {
	return seam.DAGWorkerTarget{OperationID: id.OperationID, PrincipalID: id.Origin.Endpoint.PrincipalID, StandingAgentID: id.StandingAgentID,
		Child: seam.ConversationCoordinate{ConversationID: id.Origin.ConversationID, StandingAgentID: id.StandingAgentID}}
}

func (s *Store) rootReviewIdentity(ctx context.Context, id seam.DAGWorkerIdentity) (seam.DAGWorkerIdentity, error) {
	resourceID, err := s.feedbackResourceID(ctx, id, "")
	if err != nil {
		if !errors.Is(err, errNotFound) {
			return seam.DAGWorkerIdentity{}, err
		}
		return restoreWorkerEndpoint(ctx, id)
	}
	resource, err := s.readFeedbackResource(ctx, resourceID)
	if err != nil {
		return seam.DAGWorkerIdentity{}, err
	}
	root := resource.RootIdentity
	if root.Origin.Kind != "work" || root.Origin.Work == nil || root.Origin.Work.Producer.Kind != "dag.run" {
		return seam.DAGWorkerIdentity{}, errors.New("review: feedback root is not an accepted DAG origin")
	}
	return restoreWorkerEndpoint(ctx, root)
}

func restoreWorkerEndpoint(ctx context.Context, id seam.DAGWorkerIdentity) (seam.DAGWorkerIdentity, error) {
	if id.OperationID == "" || id.Origin.Kind != "work" || id.Origin.Work == nil {
		return seam.DAGWorkerIdentity{}, errors.New("review: retained worker endpoint identity is unavailable")
	}
	_, savedOrigin, savedEndpoint, err := joinDispatchEvidence(ctx, id.OperationID)
	if isProcessMiss(err) {
		// The endpoint is process memory; the DAG record qualifies the identity
		// without it once the accepting process is gone.
		return id, nil
	}
	if err != nil {
		return seam.DAGWorkerIdentity{}, err
	}
	if savedOrigin != nil && savedOrigin.Work != nil {
		id.Origin.Endpoint = savedEndpoint
	}
	return id, nil
}

func (s *Store) qualifyReviewOrigin(ctx context.Context, id seam.DAGWorkerIdentity) (seam.DAGWorkerTarget, seam.OpaqueID, error) {
	return s.qualifyReviewOriginForItem(ctx, id, "")
}

func (s *Store) qualifyReviewOriginForItem(ctx context.Context, id seam.DAGWorkerIdentity, selectedItem seam.OpaqueID) (seam.DAGWorkerTarget, seam.OpaqueID, error) {
	var target seam.DAGWorkerTarget
	if s == nil || s.book == nil {
		return target, "", errors.New("review: missing origin authority")
	}
	resourceID, err := s.feedbackResourceID(ctx, id, selectedItem)
	if err != nil {
		if errors.Is(err, errNotFound) && selectedItem == "" {
			id, err = restoreWorkerEndpoint(ctx, id)
			if err != nil {
				return target, "", err
			}
			target, err = s.qualifyDAGOrigin(ctx, id, true)
			return target, "", err
		}
		return target, "", err
	}
	resource, err := s.readFeedbackResource(ctx, resourceID)
	if err != nil {
		return target, "", err
	}
	if resource.Delivery.ExecutionState == "interrupted" {
		return target, "", errors.New("review: interrupted feedback cannot authorize a new publication; request changes again")
	}
	if resource.Worktree != nil {
		target, err = s.qualifyWorktreeFeedback(ctx, resource)
		if err != nil {
			return target, "", err
		}
		return qualifyFeedbackAcceptance(ctx, s, id, selectedItem, resource, target)
	}
	if chatRun(resource.Target.RunID) {
		if err = s.changesRequested(resource, resource.Target); err != nil {
			return target, "", err
		}
		return qualifyFeedbackAcceptance(ctx, s, id, selectedItem, resource, resource.Target)
	}
	root := resource.RootIdentity
	if root.Origin.Kind != "work" || root.Origin.Work == nil || root.Origin.Work.Producer.Kind != "dag.run" {
		return target, "", errors.New("review: feedback root is not an accepted DAG origin")
	}
	root, err = restoreWorkerEndpoint(ctx, root)
	if err != nil {
		return target, "", err
	}
	target, err = s.qualifyDAGOrigin(ctx, root, true)
	if err != nil {
		return target, "", err
	}
	if err = s.changesRequested(resource, target); err != nil {
		return target, "", err
	}
	if !s.operationLive(ctx, id.OperationID) {
		// The feedback turn's acceptance and inbox item were process memory;
		// the retained resource and the DAG record above are the target.
		return target, resource.Command.ProposalID, nil
	}
	return qualifyFeedbackAcceptance(ctx, s, id, selectedItem, resource, target)
}

// changesRequested checks that the change this feedback answers still waits for
// its replacement.
func (s *Store) changesRequested(resource FeedbackResource, target seam.DAGWorkerTarget) error {
	return s.book.with(func() error {
		parent, err := s.book.proposal(string(resource.Command.ProposalID), string(target.PrincipalID))
		if err == nil && parent.Proposal.State != "changes_requested" {
			err = errors.New("review: feedback proposal has no retained request for changes")
		}
		return err
	})
}

func qualifyFeedbackAcceptance(ctx context.Context, store *Store, id seam.DAGWorkerIdentity, selectedItem seam.OpaqueID, resource FeedbackResource, target seam.DAGWorkerTarget) (seam.DAGWorkerTarget, seam.OpaqueID, error) {
	if store == nil || store.conversations == nil || resource.Delivery.WorkOriginID == "" {
		return target, resource.Command.ProposalID, nil
	}
	producer, err := store.conversations.NewWorkProducer(ctx, resource.Producer, func(vctx context.Context, got seam.WorkProducerIdentity, revision int64) error {
		if got != resource.Producer || revision != 1 {
			return errors.New("review: feedback producer identity changed")
		}
		return nil
	})
	if err != nil {
		return target, "", err
	}
	delivery, err := store.conversations.ReadInboxWake(ctx, producer, resource.Delivery.WorkOriginID)
	if err != nil {
		return target, "", err
	}
	accepted := delivery.Accepted
	if accepted == nil {
		return target, resource.Command.ProposalID, nil
	}
	target.WorkOriginID = resource.Delivery.WorkOriginID
	target.InvocationID = ""
	target.OperationID = accepted.OperationID
	if revision, parseErr := strconv.ParseUint(accepted.ConfigRevision.String(), 10, 64); parseErr == nil && revision != 0 {
		target.ConfigRevision = revision
	}
	target.Child = seam.ConversationCoordinate{ConversationID: accepted.ConversationID, StandingAgentID: accepted.StandingAgentID,
		HeadID: accepted.ConversationHeadID, Generation: accepted.ExpectedConversationGeneration}
	return target, resource.Command.ProposalID, nil
}
