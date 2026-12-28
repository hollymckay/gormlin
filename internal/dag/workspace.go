package dag

import (
	"context"
	"path/filepath"
	"strconv"

	"github.com/jeffpierce/gormlin/internal/seam"
	"github.com/jeffpierce/gormlin/internal/workspace"
)

type WorkspaceResolver func(context.Context, seam.OpaqueID) (seam.ConfigRevision, seam.AcceptedWorkspace, error)

func (s *Store) prepareGUIWorkspace(ctx context.Context, cmd seam.DAGCreateCommand) (*seam.DAGRunWorkspace, error) {
	if cmd.Agent != nil || s.resolveWorkspace == nil {
		return nil, nil // Historical/isolated hosts may have no workspace authority.
	}
	revision, selected, err := s.resolveWorkspace(ctx, cmd.ConversationID)
	if err != nil {
		return nil, err
	}
	// Settings saved between the create's configuration read and this one only
	// mean the workspace was read a moment later; the run keeps what was read.
	if revision.String() != strconv.FormatUint(cmd.ExpectedConfigRevision, 10) {
		s.log.Info("DAG create read the workspace at a newer configuration revision", "module", "dag", "command_id", cmd.CommandID,
			"conversation_id", cmd.ConversationID, "create_config_revision", cmd.ExpectedConfigRevision, "workspace_config_revision", revision.String(),
			"workspace_source", selected.Source, "effect", "the run uses the workspace as read now")
	}
	return &seam.DAGRunWorkspace{Selection: selected, ConfigRevision: revision}, nil
}

func (s *Store) createWorkspace(ctx context.Context, cmd seam.DAGCreateCommand, prepared *seam.DAGRunWorkspace) (*seam.DAGRunWorkspace, error) {
	if cmd.Agent != nil {
		caller, err := s.conversations.ReadAcceptedToolCaller(ctx, cmd.Agent.Actor)
		if err != nil || caller.Workspace == nil {
			return nil, err
		}
		// The run starts in the folder this tool call has: the accepted one, or
		// the one the person has chosen since. Do not filesystem-check it here.
		selection := *caller.Workspace
		if pinned, ok := workspace.PinnedRoot(ctx); ok && pinned.Path != selection.Path {
			selection.Path, selection.Source = pinned.Path, "operation"
		}
		prepared = &seam.DAGRunWorkspace{Selection: selection, ConfigRevision: caller.ConfigRevision}
	}

	if prepared != nil {
		if err := validateRunWorkspace(*prepared, cmd.ConversationID); err != nil {
			return nil, err
		}
	}
	return prepared, nil
}

func validateRunWorkspace(value seam.DAGRunWorkspace, parent seam.OpaqueID) error {
	selection := value.Selection
	if selection.ConversationID != parent || selection.Revision < 0 || value.ConfigRevision.IsZero() ||
		(selection.Source != "operation" && selection.Source != "conversation" && selection.Source != "general" && selection.Source != "boot") ||
		(selection.Path != "" && !filepath.IsAbs(selection.Path)) {
		return invalid("workspace_snapshot", "The retained job workspace snapshot is inconsistent.")
	}
	return nil
}

// taskWorkspace freezes the effective child root before executable enrollment.
func taskWorkspace(run *runDoc, wt *worktreeDoc) *seam.AcceptedWorkspace {
	var selected seam.AcceptedWorkspace
	if run.Workspace != nil {
		selected = run.Workspace.Selection
	}
	if wt != nil {
		selected.Path = wt.Path
	}
	if selected.Path == "" {
		return nil
	}
	return &selected
}
