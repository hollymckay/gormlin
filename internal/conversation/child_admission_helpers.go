package conversation

import (
	"context"
	"errors"

	"github.com/jeffpierce/gormlin/internal/seam"
)

func validateProducerParent(ctx context.Context, identity seam.WorkProducerIdentity, cmd seam.ChildCreateCommand) (seam.ConversationCoordinate, error) {
	if cmd.Source != cmd.Destination || !childParentMatches(identity, cmd.Source) {
		return seam.ConversationCoordinate{}, admissionProtocol("child_parent_scope", "The child command names a different parent conversation or owner.")
	}
	current, err := readCoordinate(ctx, identity.ConversationID)
	if err != nil {
		return current, err
	}
	if !childParentMatches(identity, current) {
		return current, conversationMissing("parent_standing_changed")
	}
	return current, nil
}

func childParentMatches(identity seam.WorkProducerIdentity, parent seam.ConversationCoordinate) bool {
	return parent.ConversationID == identity.ConversationID && parent.StandingAgentID == identity.StandingAgentID
}

func validateStandingAgent(ctx context.Context, id seam.OpaqueID) error {
	if err := joinStandingAgentExists(ctx, id); err != nil {
		return err
	}
	return nil
}

// validateParentOrigin accepts a parent work origin that is a child admitted
// to, or running in, the parent conversation.
func (s *Store) validateParentOrigin(_ context.Context, id *seam.OpaqueID, parent seam.ConversationCoordinate) error {
	if id == nil {
		return nil
	}
	root, err := s.childCapturePendingRoot()
	if err != nil {
		return err
	}
	if err = checkPendingChildCaptureOrigin(root, *id); err != nil {
		return err
	}
	rec, ok, err := s.coldChild(*id, false)
	if err != nil {
		return err
	}
	if ok {
		adm := rec.Admission
		if err := checkPendingChildCaptureOrigin(root, *id); err != nil {
			return err
		}
		if (adm.Destination.ConversationID == parent.ConversationID && adm.Destination.StandingAgentID == parent.StandingAgentID) ||
			(adm.Child.ConversationID == parent.ConversationID && adm.Child.StandingAgentID == parent.StandingAgentID) {
			return nil
		}
		return conversationMissing("parent_work_origin_scope")
	}
	return conversationMissing("parent_work_origin_missing")
}

func parentRoot(ctx context.Context, id seam.OpaqueID) (seam.OpaqueID, error) {
	return joinConversationRoot(ctx, id)
}

func admissionProtocol(reason, message string) error {
	return seam.TypedError{Code: seam.CodeProtocolUnqualified, Phase: seam.PhaseValidation,
		Retryability: seam.RetryNever, Fallback: seam.FallbackNever, Resumption: seam.ResumptionNone,
		Presentation: seam.PresentationUserAction, Message: message,
		UnderlyingCause: seam.UnderlyingCause{Source: "internal/conversation", Type: reason}}
}

func admissionConflict(reason, message string) error {
	return seam.TypedError{Code: seam.CodeConversationActionConflict, Phase: seam.PhaseValidation,
		Retryability: seam.RetryNever, Fallback: seam.FallbackNever, Resumption: seam.ResumptionNone,
		Presentation: seam.PresentationUserAction, Message: message,
		UnderlyingCause: seam.UnderlyingCause{Source: "internal/conversation", Type: reason}}
}

func generationStale(reason string) error {
	return seam.TypedError{Code: seam.CodeGenerationStale, Phase: seam.PhaseValidation,
		Retryability: seam.RetryAfterUserAction, Fallback: seam.FallbackNever, Resumption: seam.ResumptionNone,
		Presentation: seam.PresentationUserAction, Message: "The parent conversation changed. Reload it and try again.",
		UnderlyingCause: seam.UnderlyingCause{Source: "internal/conversation", Type: reason}}
}

func conversationMissing(reason string) error {
	return seam.TypedError{Code: seam.CodeConversationMissing, Phase: seam.PhaseValidation,
		Retryability: seam.RetryNever, Fallback: seam.FallbackNever, Resumption: seam.ResumptionNone,
		Presentation: seam.PresentationUserAction, Message: "The requested conversation identity is unavailable.",
		UnderlyingCause: seam.UnderlyingCause{Source: "internal/conversation", Type: reason}}
}

func configAdmissionError(reason, message string) error {
	return seam.TypedError{Code: seam.CodeConfigInvalid, Phase: seam.PhaseValidation,
		Retryability: seam.RetryNever, Fallback: seam.FallbackNever, Resumption: seam.ResumptionNone,
		Presentation: seam.PresentationUserAction, Message: message,
		UnderlyingCause: seam.UnderlyingCause{Source: "internal/conversation", Type: reason}}
}

func admissionErrorCode(err error) seam.Code {
	var typed seam.TypedError
	if errors.As(err, &typed) {
		return typed.Code
	}
	return seam.CodeRouteUnavailable
}

func admissionErrorCause(err error) string {
	var typed seam.TypedError
	if errors.As(err, &typed) && typed.UnderlyingCause.Type != "" {
		return typed.UnderlyingCause.Type
	}
	return "storage_error"
}

func safeLogID(id seam.OpaqueID) string {
	if len(id) > 512 {
		return ""
	}
	return string(id)
}

// Child ownership belongs to its conversation, including later inbox
// operations. It does not disappear when a follow-up has no Work invocation.
func (s *Store) childConversation(_ context.Context, conversation seam.OpaqueID) (bool, error) {
	admissions, err := s.childChatAdmissions(conversation)
	if err != nil || len(admissions) == 0 {
		return false, err
	}
	root, err := s.childCapturePendingRoot()
	if err != nil {
		return false, err
	}
	return true, checkPendingChildCaptureOrigin(root, admissions[0].WorkOriginID)
}
