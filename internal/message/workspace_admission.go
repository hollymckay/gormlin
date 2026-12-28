package message

import (
	"context"
	"fmt"

	"github.com/jeffpierce/gormlin/internal/seam"
	"github.com/jeffpierce/gormlin/internal/workspace"
)

// admittedWorkspace is the folder the conversation has. When that folder cannot
// be used, the selection still names it beside the error.
func admittedWorkspace(ctx context.Context, settings seam.GeneralSettings, fallback string, reader seam.ConversationWorkspaceReader, conversationID seam.OpaqueID) (seam.AcceptedWorkspace, error) {
	selection := seam.AcceptedWorkspace{ConversationID: conversationID, Source: "boot"}
	if pinned, ok := workspace.PinnedRoot(ctx); ok && pinned.Source == workspace.SourceOverride {
		selection.Path, selection.Source = pinned.Path, "operation"
		if err := workspace.ValidatePath(pinned.Path); err != nil {
			return selection, fmt.Errorf("explicit workspace root: %w", err)
		}
		return selection, nil
	}
	if reader != nil {
		selected, err := reader.ReadConversationWorkspace(ctx, conversationID)
		if err != nil {
			return selection, err
		}
		selection.Revision, selection.Path = selected.Revision, selected.Path
	}
	if selection.Path != "" {
		selection.Source = "conversation"
		if err := workspace.ValidatePath(selection.Path); err != nil {
			return selection, fmt.Errorf("conversation workspace root: %w", err)
		}
		return selection, nil
	}
	path, source := settings.WorkspaceRoot, "general"
	if path == "" {
		path, source = fallback, "boot"
	}
	if path == "" {
		return selection, nil
	}
	selection.Path, selection.Source = path, source
	if err := workspace.ValidatePath(path); err != nil {
		return selection, fmt.Errorf("configured workspace root: %w", err)
	}
	return selection, nil
}

func workspaceFailure(err error) seam.TypedError {
	return seam.TypedError{Code: seam.CodeConfigInvalid, Phase: seam.PhaseValidation,
		Retryability: seam.RetryExplicitPolicyOnly, Fallback: seam.FallbackNever,
		Resumption: seam.ResumptionManual, Presentation: seam.PresentationUserAction,
		Message:         "The selected workspace is unavailable. Choose an existing directory before sending work.",
		UnderlyingCause: seam.UnderlyingCause{Source: "message.workspace", Type: "workspace_unavailable", Message: err.Error()}}
}
