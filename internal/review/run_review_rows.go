package review

import (
	"context"
	"encoding/json"
	"errors"

	"github.com/jeffpierce/gormlin/internal/seam"
)

// RunReviewRows is one read of a run's changesets and recorded actions, as the
// run's artifact catalog reads them: proposals carry their manifests without
// file bytes or diff lines, and actions are in the book's order (oldest first).
type RunReviewRows struct {
	Proposals []RunProposalRow
	Actions   []RunReviewAction
	// Changes is ReviewChanges as of these rows, taken under the same lock.
	Changes uint64
}

// RunReviewAction is one recorded action of a run's proposal.
type RunReviewAction struct {
	ProposalID seam.OpaqueID
	RunActionRow
}

// RunReview reads a run's proposals and actions under one book lock.
func (s *Store) RunReview(ctx context.Context, _ string, run seam.OpaqueID) (RunReviewRows, error) {
	var out RunReviewRows
	if s == nil || s.book == nil {
		return out, errors.New("review: proposal book unavailable")
	}
	if err := s.ready(ctx, "Store.RunReview"); err != nil {
		return out, err
	}
	err := s.book.with(func() error {
		if err := s.book.ensureRun(string(run)); err != nil {
			return err
		}
		for _, p := range s.book.proposals {
			if p.Proposal.RunID != run {
				continue
			}
			raw, err := json.Marshal(manifestOnly(p.Proposal))
			if err != nil {
				return err
			}
			out.Proposals = append(out.Proposals, RunProposalRow{ID: p.Proposal.ID, SnapshotJSON: string(raw), State: p.Proposal.State,
				Revision: p.Proposal.Revision, CreatedAt: p.Proposal.CreatedAt})
		}
		for _, a := range s.book.actions {
			if a.RunID != string(run) {
				continue
			}
			out.Actions = append(out.Actions, RunReviewAction{ProposalID: seam.OpaqueID(a.ProposalID),
				RunActionRow: RunActionRow{TaskID: a.Task, Action: a.Action, State: a.State, ReceiptJSON: a.Receipt, CreatedAt: a.CreatedAt}})
		}
		// The flush that ends this lock counts each run still waiting to be
		// written; the rows read here already hold those runs' changes.
		out.Changes = s.book.changes.Load() + uint64(len(s.book.dirty))
		return nil
	})
	return out, err
}

// ReviewChanges counts the book's changes in this process: every run whose
// review file was written (or whose write was attempted) and every run the
// book loaded or let go. A reader that kept a run's rows reads them again
// when this count has moved.
func (s *Store) ReviewChanges() uint64 {
	if s == nil || s.book == nil {
		return 0
	}
	return s.book.changes.Load()
}

// manifestOnly is a proposal without its captured file bytes and diff lines,
// with each file's size: what a listing needs, not what a diff or an Open reads.
func manifestOnly(p Proposal) Proposal {
	p.Snapshot = manifestSnapshot(p.Snapshot)
	if p.RunSet != nil {
		set := *p.RunSet
		set.Repositories = make([]RunRepositorySnapshot, len(p.RunSet.Repositories))
		for i, repository := range p.RunSet.Repositories {
			repository.Snapshot = manifestSnapshot(repository.Snapshot)
			set.Repositories[i] = repository
		}
		p.RunSet = &set
	}
	return p
}

func manifestSnapshot(s Snapshot) Snapshot {
	files := make([]FileChange, len(s.Files))
	for i, file := range s.Files {
		for _, image := range []*FileImage{&file.Before, &file.After, &file.Index} {
			image.Size, image.Content = image.size(), nil
		}
		file.Diff.Lines = nil
		files[i] = file
	}
	s.Files = files
	return s
}
