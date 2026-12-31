package review

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"time"

	"github.com/jeffpierce/gormlin/internal/seam"
)

func (s *Store) CaptureRunReview(ctx context.Context, endpoint seam.SurfaceEndpoint, command seam.RunReviewCaptureCommand) (seam.RunReviewCaptureReply, error) {
	var out seam.RunReviewCaptureReply
	if s == nil || s.book == nil || command.CommandID == "" || len(command.CommandID) > 512 || !validRunSetRef(command.SourceSet) {
		return out, errors.New("review: invalid run review capture command")
	}
	// A capture is a command: it refuses at the short command bound and the page
	// retries by command_id, instead of holding the lane for the 15 s read wait.
	if err := s.readyCommand(ctx, "Store.CaptureRunReview"); err != nil {
		return out, err
	}
	var found bool
	if err := s.book.with(func() (e error) {
		if e = s.book.loadKey("capture:" + string(command.CommandID)); e != nil {
			return e
		}
		out, found, e = s.book.replayCapture(endpoint.PrincipalID, command)
		return
	}); found || err != nil {
		return out, err
	}
	if s.runCatalog == nil {
		return out, errors.New("review: complete run source-set authority is unavailable")
	}
	source, err := s.runCatalog.ResolveRunReviewSet(ctx, endpoint, command.SourceSet)
	if err != nil {
		return out, err
	}
	// The catalog answers with the run's current source set when the one the
	// operator saw moved on (runartifacts logs decision=snapshot_moved); the
	// proposal records the set it actually captured. Approval checks currency.
	if source.Reference.RunID != command.SourceSet.RunID {
		return out, runSetAuthorityError("run_set_reference", "The review source set belongs to a different job run.")
	}
	if err = validateRunSetSource(source, endpoint, source.Reference); err != nil {
		return out, err
	}
	captured, err := captureRunSet(ctx, source)
	if err != nil {
		return out, err
	}
	created := time.Now().UTC()
	origin := &seam.ReviewOrigin{Kind: "run_review_set", RunReviewSet: &seam.RunReviewSetOrigin{Operator: endpoint, Parent: source.Parent, SourceSet: source.Reference, CapturedAt: created}}
	proposal := Proposal{ID: seam.NewOpaqueID(), RunID: source.Reference.RunID, Origin: origin, RunSet: &captured,
		Intent: "Review job changes", State: "proposed", Revision: 1, CreatedAt: created}
	if err = s.revalidateRunSet(ctx, endpoint, source); err != nil {
		return out, err
	}
	err = s.book.admitTo(string(proposal.RunID), func() error {
		var e error
		if out, found, e = s.book.replayCapture(endpoint.PrincipalID, command); e != nil || found {
			return e
		}
		s.book.addProposal(&proposalRow{Principal: string(endpoint.PrincipalID), Identity: json.RawMessage("{}"),
			OriginKind: "run_review_set", Proposal: proposal})
		out = seam.RunReviewCaptureReply{CommandID: command.CommandID, Proposal: project(proposal)}
		receipt, e := json.Marshal(out)
		if e != nil {
			return e
		}
		s.book.addCapture(captureRow{Principal: string(endpoint.PrincipalID), Command: string(command.CommandID),
			ProposalID: string(proposal.ID), Receipt: string(receipt), RunID: string(proposal.RunID)})
		return nil
	})
	if err == nil && !found {
		s.log.InfoContext(ctx, "review run set captured", "module", "review", "proposal_id", proposal.ID, "run_id", proposal.RunID,
			"source_set_id", source.Reference.SourceSetID, "source_set_digest", source.Reference.Digest, "digest", captured.Digest, "repositories", len(captured.Repositories))
	}
	return out, err
}

func (b *book) replayCapture(principal seam.OpaqueID, command seam.RunReviewCaptureCommand) (seam.RunReviewCaptureReply, bool, error) {
	var out seam.RunReviewCaptureReply
	row := b.capture(string(principal), string(command.CommandID))
	if row == nil {
		return out, false, nil
	}
	if err := json.Unmarshal([]byte(row.Receipt), &out); err != nil {
		return out, true, fmt.Errorf("review: retained run capture receipt is not decodable: %w", err)
	}
	return out, true, nil
}
