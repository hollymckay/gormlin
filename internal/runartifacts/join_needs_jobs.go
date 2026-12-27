package runartifacts

import (
	"context"
	"encoding/json"
	"errors"
	"log/slog"

	"github.com/jeffpierce/gormlin/internal/dag"
	"github.com/jeffpierce/gormlin/internal/review"
	"github.com/jeffpierce/gormlin/internal/seam"
)

// errRunSourcesMissing is what every read fails with before composition has
// called SetRunSources.
var errRunSourcesMissing = errors.New("run artifacts: RunSources not connected at composition (Store.SetRunSources)")

type unavailableSources struct{}

func (unavailableSources) ReadRun(context.Context, seam.OpaqueID) (RunInfo, error) {
	return RunInfo{}, errRunSourcesMissing
}
func (unavailableSources) ReviewProposals(context.Context, string, seam.OpaqueID) ([]ProposalRow, error) {
	return nil, errRunSourcesMissing
}
func (unavailableSources) ReviewProposalFile(context.Context, seam.OpaqueID, string, seam.OpaqueID, string) (ProposalRow, error) {
	return ProposalRow{}, errRunSourcesMissing
}
func (unavailableSources) LatestReviewAction(context.Context, seam.OpaqueID, ...string) (ReviewActionRow, bool, error) {
	return ReviewActionRow{}, false, errRunSourcesMissing
}
func (unavailableSources) LogExports(context.Context, string, seam.OpaqueID) ([]LogExportRow, error) {
	return nil, errRunSourcesMissing
}

func (unavailableSources) AppendPublication(context.Context, seam.OpaqueID, json.RawMessage) error {
	return errRunSourcesMissing
}
func (unavailableSources) Publications(context.Context, seam.OpaqueID) ([]json.RawMessage, error) {
	return nil, errRunSourcesMissing
}

func (o OwnedRunSources) AppendPublication(ctx context.Context, run seam.OpaqueID, record json.RawMessage) error {
	return o.Runs.AppendRunPublication(ctx, run, record)
}

func (o OwnedRunSources) Publications(ctx context.Context, run seam.OpaqueID) ([]json.RawMessage, error) {
	return o.Runs.RunPublications(ctx, run)
}

// OwnedRunSources reads a run from its owners: the DAG run job
// (jobs/dag/<run>.json) and the review book's per-run file (review/<run>.json).
type OwnedRunSources struct {
	Runs    *dag.Store
	Reviews *review.Store
	Log     *slog.Logger
}

func (o OwnedRunSources) ReadRun(ctx context.Context, run seam.OpaqueID) (RunInfo, error) {
	info, err := o.Runs.ReadRunArtifactInfo(ctx, run)
	if err != nil {
		return RunInfo{}, err
	}
	return RunInfo{State: info.State, Principal: info.Principal, Revision: info.Revision, CreatedAt: info.CreatedAt,
		ParentConversationID: string(info.Parent.ConversationID), ParentStandingAgentID: string(info.Parent.StandingAgentID),
		ParentHeadID: string(info.Parent.HeadID), ParentGeneration: int64(info.Parent.Generation), ParentBindingJSON: info.ParentBindingJSON}, nil
}

func (o OwnedRunSources) ReviewProposals(ctx context.Context, principal string, run seam.OpaqueID) ([]ProposalRow, error) {
	rows, err := o.RunReview(ctx, principal, run)
	return rows.Proposals, err
}

func (o OwnedRunSources) ReviewProposalFile(ctx context.Context, proposal seam.OpaqueID, principal string, run seam.OpaqueID, path string) (ProposalRow, error) {
	r, err := o.Reviews.RunProposalFile(ctx, proposal, principal, run, path)
	if err != nil {
		return ProposalRow{}, err
	}
	return ProposalRow{ID: r.ID, SnapshotJSON: r.SnapshotJSON, State: r.State, Revision: r.Revision, CreatedAt: r.CreatedAt}, nil
}

// RunReview reads the run's changesets (manifests, no file bytes) and actions
// in one review book read.
func (o OwnedRunSources) RunReview(ctx context.Context, principal string, run seam.OpaqueID) (RunReviewRows, error) {
	rows, err := o.Reviews.RunReview(ctx, principal, run)
	out := RunReviewRows{Proposals: make([]ProposalRow, 0, len(rows.Proposals)), Actions: make([]RunReviewAction, 0, len(rows.Actions)), Changes: rows.Changes}
	for _, r := range rows.Proposals {
		out.Proposals = append(out.Proposals, ProposalRow{ID: r.ID, SnapshotJSON: r.SnapshotJSON, State: r.State, Revision: r.Revision, CreatedAt: r.CreatedAt})
	}
	for _, a := range rows.Actions {
		out.Actions = append(out.Actions, RunReviewAction{ProposalID: a.ProposalID, ReviewActionRow: ReviewActionRow{TaskID: a.TaskID, Action: a.Action,
			State: a.State, ReceiptJSON: a.ReceiptJSON, CreatedAt: a.CreatedAt}})
	}
	return out, err
}

// ReviewChanges is the review book's change count (review.Store.ReviewChanges).
func (o OwnedRunSources) ReviewChanges() uint64 { return o.Reviews.ReviewChanges() }

func (o OwnedRunSources) LatestReviewAction(ctx context.Context, proposal seam.OpaqueID, actions ...string) (ReviewActionRow, bool, error) {
	r, found, err := o.Reviews.LatestRunAction(ctx, proposal, actions...)
	if err != nil || !found {
		return ReviewActionRow{}, found, err
	}
	return ReviewActionRow{TaskID: r.TaskID, Action: r.Action, State: r.State, ReceiptJSON: r.ReceiptJSON, CreatedAt: r.CreatedAt}, true, nil
}

// LogExports lists legacy and indexed transition-log exports, oldest first.
// Retained rows survive an incomplete-history error so exact Open still works.
func (o OwnedRunSources) LogExports(ctx context.Context, _ string, run seam.OpaqueID) ([]LogExportRow, error) {
	receipts, err := o.Runs.RunLogExports(ctx, run)
	out := make([]LogExportRow, 0, len(receipts))
	for _, r := range receipts {
		out = append(out, LogExportRow{CommandID: string(r.CommandID), ReceiptID: string(r.ReceiptID), Path: r.Path, Digest: r.Digest,
			MediaType: r.MediaType, Size: r.Size, CreatedAt: r.CreatedAt, RunRevision: r.RunRevision})
	}
	if o.Log != nil {
		o.Log.Debug("run artifacts: log export records read", "module", "runartifacts", "run_id", run, "records", len(out))
	}
	return out, err
}
