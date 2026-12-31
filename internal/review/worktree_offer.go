package review

import (
	"context"
	"fmt"
	"time"

	"github.com/jeffpierce/gormlin/internal/gitworktree"
	"github.com/jeffpierce/gormlin/internal/seam"
)

var _ seam.WorktreeOfferer = (*Store)(nil)

// SetWorktreeResolver installs the DAG answer to which worktree an attempt
// edits in, so a proposal the worker publishes itself carries the origin it
// must be merged from.
func (s *Store) SetWorktreeResolver(r seam.WorktreeResolver) { s.worktrees = r }

// OfferWorktree makes the finished attempt worktree that task one changeset.
// If the worker already published a proposal for the attempt, that proposal is
// the changeset only while it still covers the full current worktree. Otherwise a
// new immutable changeset supersedes it. If the worktree has no changes it
// returns an empty ID: there is nothing to review.
func (s *Store) OfferWorktree(ctx context.Context, offer seam.WorktreeOffer) (seam.OpaqueID, error) {
	if s == nil || s.book == nil {
		return "", fmt.Errorf("review: worktree offer authority unavailable")
	}
	var existing Proposal
	if err := s.book.with(func() (e error) {
		if e = s.book.ensureRun(string(offer.RunID)); e != nil {
			return e
		}
		var last *proposalRow
		for _, p := range s.book.proposals {
			if p.Proposal.AttemptID == offer.AttemptID && p.Proposal.RunID == offer.RunID {
				last = p
			}
		}
		if last != nil {
			existing, e = s.book.wholeProposal(last)
		}
		return e
	}); err != nil {
		return "", err
	}
	if existing.ID != "" {
		if existing.State != "proposed" || (existing.Worktree != nil && *existing.Worktree == offer.Worktree && existing.checkWorktreeCurrent(ctx) == nil) {
			s.log.InfoContext(ctx, "review worktree offer: retained publication remains authoritative", "module", "review", "run_id", offer.RunID, "proposal_id", existing.ID, "state", existing.State)
			return existing.ID, nil
		}
		s.log.InfoContext(ctx, "review worktree offer: refreshing stale publication with a new changeset", "module", "review", "run_id", offer.RunID, "proposal_id", existing.ID)
	}
	// Everything since the run base commit is the worker's: what it committed
	// on its branch and what it left uncommitted or untracked.
	base := offer.Worktree.BaseCommit
	paths, head, err := gitworktree.ChangedPaths(ctx, s.log, offer.Worktree.Path, base)
	if err != nil {
		return "", err
	}
	if len(paths) == 0 {
		s.log.InfoContext(ctx, "review worktree offer: no changes", "module", "review", "run_id", offer.RunID, "task_id", offer.TaskID, "attempt_id", offer.AttemptID,
			"branch", offer.Worktree.Branch, "base_commit", base, "branch_tip", head)
		return "", nil
	}
	snapshot, err := s.captureWorktreePublication(ctx, offer.Worktree.Path, offer.Worktree)
	if err != nil {
		return "", err
	}
	origin := offer.Worktree
	proposal := Proposal{ID: seam.NewOpaqueID(), SupersedesProposalID: existing.ID, RunID: offer.RunID, TaskID: offer.TaskID, AttemptID: offer.AttemptID, StandingAgentID: offer.StandingAgentID,
		Intent: offer.Intent, State: "proposed", Revision: 1, CreatedAt: time.Now().UTC(), Snapshot: snapshot, Worktree: &origin}
	err = s.book.admitTo(string(offer.RunID), func() error {
		if existing.ID != "" {
			prior, e := s.book.proposal(string(existing.ID), string(offer.Principal))
			if e != nil {
				return e
			}
			if prior.Proposal.Revision != existing.Revision || prior.Proposal.State != "proposed" {
				return fmt.Errorf("review: earlier publication changed during worktree offer")
			}
		}
		s.book.addProposal(&proposalRow{Principal: string(offer.Principal), OriginKind: "worker_proposal", Proposal: proposal})
		return nil
	})
	if err != nil {
		return "", err
	}
	s.log.InfoContext(ctx, "review worktree offer: changeset published", "module", "review", "proposal_id", proposal.ID, "run_id", offer.RunID,
		"task_id", offer.TaskID, "attempt_id", offer.AttemptID, "branch", origin.Branch, "base_commit", base, "branch_tip", head, "digest", snapshot.Digest, "files", len(snapshot.Files))
	return proposal.ID, nil
}
