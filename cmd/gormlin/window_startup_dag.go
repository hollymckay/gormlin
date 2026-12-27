package main

import (
	"context"

	"github.com/jeffpierce/gormlin/internal/dag"
	"github.com/jeffpierce/gormlin/internal/dagcontrol"
	"github.com/jeffpierce/gormlin/internal/goalruntime"
	"github.com/jeffpierce/gormlin/internal/seam"
	toolsdag "github.com/jeffpierce/gormlin/internal/tools/dag"
)

// Construct the retained owner before either surface can post Ready. The
// executor, evidence reads and their late dependencies wait for publishedCh.
func (w *windowStartup) prepareStartupDAG() error {
	d := w.d
	store, err := dag.NewStore(dag.StoreConfig{
		Homes: d.homes, Conversations: w.store, Configuration: d.configAuthority,
		Lifetime: w.ctx, Logger: w.log, Objects: w.objects, ReviewPools: composeRoutePools(d, w.log),
		CaptureOperatorGrant: captureOperatorGrantFor(w.registry),
		CheckOperatorGrant:   checkOperatorGrantFor(d.configAuthority, w.store, d.workspaceRoot),
		WorkerWaiting: func(operation seam.OpaqueID, call string) bool {
			a := w.messageOwner.Load()
			return a != nil && a.IsOperatorWaiting(operation, call)
		},
		ResolveWorkspace: func(ctx context.Context, id seam.OpaqueID) (seam.ConfigRevision, seam.AcceptedWorkspace, error) {
			return w.messageOwner.Load().ResolveWorkspaceSelection(ctx, id)
		},
	})
	if err != nil {
		return err
	}
	w.store.SetTaskTurnOwner(store)
	w.store.SetDAGNoticeOwner(store.ParentNoticeLost, store.ParentNoticeOver)
	service, err := dagcontrol.New(w.ctx, dagcontrol.Config{
		Store: store, Conversations: w.store, Messages: dagMessageCancel{w}, Logger: w.log,
		CancelCommands: func(ctx context.Context, attempt seam.OpaqueID) error {
			return w.jobs.CancelForAttempt(ctx, w.surface.Endpoint, attempt)
		},
		MessageRegistryReady: func() bool { return w.messageOwner.Load() != nil },
		Ready:                w.publishedCh, RunChanges: d.homes.Jobs.ObserveChanges, SubscribeConfig: d.configAuthority.Subscribe,
		RefreshRunEvidence: func(ctx context.Context, runID seam.OpaqueID) (dagcontrol.RunEvidenceOutcome, error) {
			out, err := w.composition.normal.runArtifacts.RefreshRunEvidence(ctx, runID)
			return dagcontrol.RunEvidenceOutcome{Unchanged: out.Unchanged, Bytes: out.Bytes, Recorded: out.Recorded, Pending: out.Pending, JobsNotReached: out.JobsNotReached}, err
		},
		AwaitEvidenceSources: func(ctx context.Context) (int, int, error) {
			return w.composition.normal.runArtifacts.AwaitJobHistory(ctx)
		},
		MergeConflictWake: &dagcontrol.MergeConflictWakeConfig{
			Principal:      w.surface.Endpoint.PrincipalID,
			ConfigRevision: func() uint64 { return d.configAuthority.Current().Revision },
			OwnerTargets:   goalruntime.NewTargetResolver(w.store),
			ReadGoalTarget: func(ctx context.Context, owner dag.MergeConflictOwner, active bool) (seam.GoalTarget, error) {
				return toolsdag.ReadMergeGoalTarget(ctx, w.composition.goalAuthority, owner, active)
			},
		},
	})
	if err != nil {
		return err
	}
	w.dagStore, w.startupDAG = store, service
	w.log.Info("retained DAG control ready", "module", "dag", "receipt", true,
		"endpoint_id", w.surface.Endpoint.EndpointID, "phase", "before_chat_ready")
	return nil
}

func (w *windowStartup) startupDAGOwner() seam.DAGControl {
	if w.startupDAG == nil {
		return nil
	}
	return w.startupDAG
}

type dagMessageCancel struct{ w *windowStartup }

func (c dagMessageCancel) Cancel(ctx context.Context, operation seam.OpaqueID) (seam.CancelOutcome, error) {
	if a := c.w.messageOwner.Load(); a != nil {
		return a.Cancel(ctx, operation)
	}
	// A saved invocation can require recovery, but this process has no live
	// message registry yet. Leave its exact delivery pending in the run.
	return "", seam.TypedError{Code: seam.CodeRouteUnavailable,
		Message:         "The exact child operation is awaiting message recovery.",
		UnderlyingCause: seam.UnderlyingCause{Source: "window.dag", Type: "message_registry_not_started"}}
}
