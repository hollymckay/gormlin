package conversation

import (
	"context"
	"path/filepath"
	"unicode/utf8"

	"github.com/jeffpierce/gormlin/internal/seam"
)

// InheritChildWorkspace seeds only a fresh producer-owned child's existing
// selector. It never copies the parent's selector or reads General/boot again.
// Filesystem availability remains normal message admission's observation.
func (s *Store) InheritChildWorkspace(ctx context.Context, producer *WorkProducer, originID seam.OpaqueID, frozen seam.AcceptedWorkspace) error {
	if s == nil || s.homes == nil {
		return admissionProtocol("workspace_store", "Workspace inheritance requires the conversation store.")
	}
	if err := producer.validFor(s); err != nil {
		return err
	}
	evidence, err := s.readChildOriginEvidence(ctx, producer, originID)
	if err != nil {
		return err
	}
	if s.childLoadedAtStart(originID) {
		return admissionConflict("workspace_child_not_fresh", "Workspace inheritance cannot change a retained child assignment.")
	}
	if err = producer.validator(ctx, producer.identity, evidence.Receipt.ProducerRevision); err != nil {
		return err
	}
	if frozen.Path == "" {
		return nil // No actual root was recorded; an empty selector would inherit a later default.
	}
	if !filepath.IsAbs(frozen.Path) || !utf8.ValidString(frozen.Path) || utf8.RuneCountInString(frozen.Path) > 32767 {
		return admissionProtocol("workspace_inheritance_path", "The recorded workspace path is invalid.")
	}
	child := evidence.Receipt.Child.ConversationID
	current, err := readWorkspace(ctx, child)
	if err != nil {
		return err
	}
	_, invocationErr := readWorkInvocation(ctx, originID)
	if invocationErr == nil || !isWorkInvocationMissing(invocationErr) {
		if invocationErr == nil {
			return admissionConflict("workspace_child_not_fresh", "Workspace inheritance cannot replace an existing child selection or accepted invocation.")
		}
		return invocationErr
	}
	if current.Revision != 0 {
		return admissionConflict("workspace_child_not_fresh", "Workspace inheritance cannot replace an existing child selection or accepted invocation.")
	}
	return joinSetChildWorkspace(ctx, child, frozen.Path)
}
