package review

import (
	"context"
	"encoding/json"
	"errors"
	"path/filepath"

	"github.com/jeffpierce/gormlin/internal/seam"
)

func (s *Store) proposedTarget(ctx context.Context, endpoint seam.SurfaceEndpoint, command seam.ReviewCommand) (proposalRow, error) {
	return s.reviewTarget(ctx, endpoint, command, false)
}

// reviewTarget checks the command names the exact current proposal, then
// outside the book lock that its worktree or run source set still holds the
// reviewed content.
func (s *Store) reviewTarget(ctx context.Context, endpoint seam.SurfaceEndpoint, command seam.ReviewCommand, retry bool) (proposalRow, error) {
	var target proposalRow
	err := s.book.with(func() error {
		row, _, e := s.reviewTargetLocked(endpoint, command, retry)
		if e == nil {
			target = *row
			target.Proposal, e = s.book.wholeProposal(row)
		}
		return e
	})
	if err != nil {
		return target, err
	}
	if target.Proposal.RunSet == nil {
		return target, target.Proposal.checkWorktreeCurrent(ctx)
	}
	if s.runCatalog == nil {
		return target, errors.New("review: aggregate origin authority is unavailable or inconsistent")
	}
	return target, s.revalidateRunSet(ctx, endpoint, target.Proposal.RunSet.Source)
}

// reviewTargetLocked is the book-only half of reviewTarget; the caller holds
// the book lock.
func (s *Store) reviewTargetLocked(endpoint seam.SurfaceEndpoint, command seam.ReviewCommand, retry bool) (*proposalRow, Proposal, error) {
	row, err := s.book.proposal(string(command.ProposalID), string(endpoint.PrincipalID))
	if err != nil {
		return nil, Proposal{}, err
	}
	proposal, state := row.Proposal, row.Proposal.State
	allowed := state == "proposed" || (retry && proposal.RunSet != nil && (state == "partially_landed" || state == "failed" || state == "interrupted"))
	if proposal.Revision != command.Revision || proposal.reviewDigest() != command.Digest || !allowed {
		return nil, proposal, errors.New("review: target is stale or no longer proposed")
	}
	if retry && proposal.RunSet != nil && s.book.countActions(string(proposal.ID), activeEffectStates...) != 0 {
		return nil, proposal, errors.New("review: a repository change or recovery is still running")
	}
	if proposal.RunSet == nil {
		if row.OriginKind != "worker_proposal" {
			return nil, proposal, errors.New("review: proposing worker attempt changed")
		}
		return row, proposal, nil
	}
	if row.OriginKind != "run_review_set" || proposal.Origin == nil || proposal.Origin.Kind != "run_review_set" {
		return nil, proposal, errors.New("review: aggregate origin receipt is invalid")
	}
	return row, proposal, nil
}

// replayAction answers a command whose id was already admitted.
func (s *Store) replayAction(endpoint seam.SurfaceEndpoint, command seam.ReviewCommand) (seam.ReviewActionReceipt, bool, error) {
	var reply seam.ReviewActionReceipt
	var found bool
	err := s.book.with(func() (e error) {
		reply, found, e = s.book.replayLocked(endpoint, command)
		return
	})
	return reply, found, err
}

func (b *book) replayLocked(endpoint seam.SurfaceEndpoint, command seam.ReviewCommand) (seam.ReviewActionReceipt, bool, error) {
	reply := seam.ReviewActionReceipt{CommandID: command.CommandID, ProposalID: command.ProposalID, Action: command.Action}
	a := b.actionByCommand(string(endpoint.PrincipalID), string(command.CommandID))
	if a == nil {
		return reply, false, nil
	}
	reply.TaskID, reply.State, reply.Error = seam.OpaqueID(a.Task), seam.ReviewActionState(a.State), a.Error
	var receipt RunEffectReceipt
	if err := json.Unmarshal([]byte(a.Receipt), &receipt); err != nil {
		return reply, true, err
	}
	reply.RepositoryResults = receipt.project()
	return reply, true, nil
}

func reviewEditorPath(proposal Proposal, location, path string) (string, error) {
	snapshot := proposal.Snapshot
	if proposal.RunSet != nil {
		found := false
		for _, repository := range proposal.RunSet.Repositories {
			if repository.LocationID == location {
				snapshot, found = repository.Snapshot, true
				break
			}
		}
		if !found {
			return "", errors.New("review: editor target needs its exact captured repository/location")
		}
	} else if location != "" {
		return "", errors.New("review: worker proposal has no aggregate location selector")
	}
	if path == "" {
		return snapshot.Repository, nil
	}
	for _, file := range snapshot.Files {
		if file.Path == path {
			if _, err := literalPath(snapshot.Repository, path); err != nil {
				return "", err
			}
			return filepath.Join(snapshot.Repository, filepath.FromSlash(path)), nil
		}
	}
	return "", errors.New("review: editor file is not in the retained manifest")
}
