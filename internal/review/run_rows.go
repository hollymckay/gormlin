package review

import (
	"context"
	"encoding/json"
	"errors"
	"time"

	"github.com/jeffpierce/gormlin/internal/seam"
)

// RunProposalRow is one review proposal of a run as run artifacts read it;
// SnapshotJSON is the proposal document without what the read left out.
type RunProposalRow struct {
	ID           seam.OpaqueID
	SnapshotJSON string
	State        string
	Revision     int64
	CreatedAt    time.Time
}

// RunActionRow is one recorded review action of a proposal.
type RunActionRow struct {
	TaskID, Action, State, ReceiptJSON string
	CreatedAt                          time.Time
}

// RunProposalFile returns one proposal of a principal's run carrying only the
// files at path: their after bytes, with no before or index bytes and no diff
// lines, and with the run set's source and file lists cut to path. Revision and
// every digest are the stored ones, never recomputed. Opening one retained
// file reads this so it never re-encodes the whole proposal: capture bounds
// the raw images, not the diff rows, and a proposal of many short lines has a
// whole document far larger than its bytes (gormlin_bugs:640).
func (s *Store) RunProposalFile(ctx context.Context, proposal seam.OpaqueID, principal string, run seam.OpaqueID, path string) (RunProposalRow, error) {
	if s == nil || s.book == nil {
		return RunProposalRow{}, errors.New("review: proposal book unavailable")
	}
	if err := s.ready(ctx, "Store.RunProposalFile"); err != nil {
		return RunProposalRow{}, err
	}
	var out RunProposalRow
	err := s.book.with(func() error {
		if err := s.book.ensureRun(string(run)); err != nil {
			return err
		}
		p, err := s.book.proposal(string(proposal), principal)
		if err != nil {
			return err
		}
		if p.Proposal.RunID != run {
			return errNotFound
		}
		full, err := s.book.wholeProposal(p)
		if err != nil {
			return err
		}
		raw, err := json.Marshal(fileOnly(full, path))
		if err != nil {
			return err
		}
		out = RunProposalRow{ID: p.Proposal.ID, SnapshotJSON: string(raw), State: p.Proposal.State,
			Revision: p.Proposal.Revision, CreatedAt: p.Proposal.CreatedAt}
		return nil
	})
	return out, err
}

// fileOnly is a proposal reduced to the files at path, as one file's open
// reads it. Slices are copied, so the book's proposal is not changed.
func fileOnly(p Proposal, path string) Proposal {
	p.Snapshot = fileSnapshot(p.Snapshot, path)
	if p.RunSet != nil {
		set := *p.RunSet
		set.Source.Repositories = make([]seam.RunReviewRepositorySource, len(p.RunSet.Source.Repositories))
		for i, repository := range p.RunSet.Source.Repositories {
			repository.Files = filePaths(repository.Files, path)
			set.Source.Repositories[i] = repository
		}
		set.Repositories = make([]RunRepositorySnapshot, len(p.RunSet.Repositories))
		for i, repository := range p.RunSet.Repositories {
			repository.Snapshot = fileSnapshot(repository.Snapshot, path)
			repository.Files = filePaths(repository.Files, path)
			set.Repositories[i] = repository
		}
		p.RunSet = &set
	}
	return p
}

func fileSnapshot(s Snapshot, path string) Snapshot {
	files := []FileChange{}
	for _, file := range s.Files {
		if file.Path != path {
			continue
		}
		file.Before.Content, file.Index.Content = nil, nil
		file.Diff.Lines = nil
		files = append(files, file)
	}
	s.Files = files
	return s
}

func filePaths(files []seam.RunReviewFileSource, path string) []seam.RunReviewFileSource {
	out := []seam.RunReviewFileSource{}
	for _, file := range files {
		if file.Path == path {
			out = append(out, file)
		}
	}
	return out
}

// LatestRunAction returns the newest action of one of the kinds on a proposal
// that carries a receipt; ok is false when there is none.
func (s *Store) LatestRunAction(ctx context.Context, proposal seam.OpaqueID, kinds ...string) (RunActionRow, bool, error) {
	if s == nil || s.book == nil {
		return RunActionRow{}, false, errors.New("review: proposal book unavailable")
	}
	if err := s.ready(ctx, "Store.LatestRunAction"); err != nil {
		return RunActionRow{}, false, err
	}
	var out RunActionRow
	var found bool
	err := s.book.with(func() error {
		if err := s.book.loadKey("proposal:" + string(proposal)); err != nil {
			return err
		}
		for i := len(s.book.actions) - 1; i >= 0 && !found; i-- {
			a := s.book.actions[i]
			if a.ProposalID != string(proposal) || a.Receipt == "" {
				continue
			}
			for _, kind := range kinds {
				if a.Action == kind {
					out, found = RunActionRow{TaskID: a.Task, Action: a.Action, State: a.State, ReceiptJSON: a.Receipt, CreatedAt: a.CreatedAt}, true
					break
				}
			}
		}
		return nil
	})
	return out, found, err
}
