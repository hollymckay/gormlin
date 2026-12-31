package review

import (
	"context"
	"errors"
	"strconv"

	"github.com/jeffpierce/gormlin/internal/seam"
)

func project(proposal Proposal) seam.ReviewProposal {
	if proposal.RunSet != nil {
		return projectRunSet(proposal)
	}
	out := seam.ReviewProposal{ID: proposal.ID, SupersedesProposalID: proposal.SupersedesProposalID, RunID: proposal.RunID, TaskID: proposal.TaskID,
		AttemptID: proposal.AttemptID, StandingAgentID: proposal.StandingAgentID, Intent: proposal.Intent,
		State: seam.ReviewProposalState(proposal.State), Revision: proposal.Revision, CreatedAt: proposal.CreatedAt,
		Repository: proposal.Snapshot.Repository, BaseCommit: proposal.Snapshot.BaseCommit, Digest: proposal.Snapshot.Digest,
		Files: make([]seam.ReviewFile, 0, len(proposal.Snapshot.Files))}
	for _, file := range proposal.Snapshot.Files {
		disposition := "modified"
		if equalImage(file.Before, file.After) {
			disposition = "unchanged"
		} else if !file.Before.Exists {
			disposition = "added"
		} else if !file.After.Exists {
			disposition = "deleted"
		}
		out.Files = append(out.Files, seam.ReviewFile{Path: file.Path, Disposition: seam.ReviewDisposition(disposition),
			BeforeSHA256: file.Before.SHA256, AfterSHA256: file.After.SHA256,
			BeforeMode: file.Before.Mode, AfterMode: file.After.Mode,
			Binary: file.Diff.Binary, TooLarge: file.Diff.TooLarge, Size: shownSize(file.Diff, file.Before.size(), file.After.size()),
			Added: file.Diff.Added, Removed: file.Diff.Removed})
	}
	return out
}

func (s *Store) Query(ctx context.Context, endpoint seam.SurfaceEndpoint, query seam.ReviewQuery) (seam.ReviewReply, error) {
	if query.Action == "list" {
		return s.list(ctx, endpoint, query.RunID, query.Cursor)
	}
	if query.ProposalID == "" || (query.Action != "proposal" && query.Action != "file") {
		return seam.ReviewReply{}, errors.New("review: invalid query action or proposal identity")
	}
	proposal, err := s.readProposal(ctx, query.ProposalID, query.Action == "file")
	if err != nil {
		return seam.ReviewReply{}, err
	}
	view := project(proposal)
	s.attributeOne(ctx, endpoint, &view)
	reply := seam.ReviewReply{Proposal: &view}
	if query.Action == "file" {
		if query.Digest != "" && query.Digest != view.Digest {
			return seam.ReviewReply{}, staleDiffPage(query, view)
		}
		if proposal.RunSet != nil {
			diff, err := runSetFile(proposal, query.LocationID, query.Path)
			if err != nil {
				reply.Diff = &diff
				return reply, err
			}
			return pagedFileReply(reply, diff, query)
		}
		for _, file := range proposal.Snapshot.Files {
			if file.Path == query.Path {
				return pagedFileReply(reply, file.Diff, query)
			}
		}
		return seam.ReviewReply{}, errors.New("review: requested file is not in the retained manifest")
	}
	return reply, nil
}

func (s *Store) list(ctx context.Context, endpoint seam.SurfaceEndpoint, runID seam.OpaqueID, cursor string) (seam.ReviewReply, error) {
	out := seam.ReviewReply{Proposals: []seam.ReviewProposal{}}
	var before int64
	if cursor != "" {
		var err error
		before, err = strconv.ParseInt(cursor, 10, 64)
		if err != nil || before < 1 || strconv.FormatInt(before, 10) != cursor {
			return out, errors.New("review: invalid proposal page cursor")
		}
	}
	if s == nil || s.book == nil {
		return out, errors.New("review: read authority unavailable")
	}
	err := s.book.with(func() error {
		if err := s.book.loadHistory(string(runID)); err != nil {
			return err
		}
		for i := len(s.book.proposals) - 1; i >= 0; i-- {
			row := s.book.proposals[i]
			if (runID != "" && row.Proposal.RunID != runID) || (before != 0 && row.Seq >= before) {
				continue
			}
			if len(out.Proposals) == 50 {
				out.HasMore = true
				break
			}
			out.Proposals = append(out.Proposals, project(row.Proposal))
			out.NextCursor = strconv.FormatInt(row.Seq, 10)
		}
		return nil
	})
	if err != nil {
		return out, err
	}
	if !out.HasMore {
		out.NextCursor = ""
	}
	views := make([]*seam.ReviewProposal, 0, len(out.Proposals))
	for i := range out.Proposals {
		views = append(views, &out.Proposals[i])
	}
	s.attribute(ctx, views)
	s.attributeAgentNames(ctx, views)
	return out, nil
}

// attributeOne resolves the names for a single detail read. The names are a
// display observation and carry no part of the proposal's identity or authority.
func (s *Store) attributeOne(ctx context.Context, endpoint seam.SurfaceEndpoint, view *seam.ReviewProposal) {
	if s == nil || s.book == nil || view == nil {
		return
	}
	s.attribute(ctx, []*seam.ReviewProposal{view})
	s.attributeAgentNames(ctx, []*seam.ReviewProposal{view})
}

// shownSize is the size a row gives in place of a diff: the file as it is now,
// or as it was when the change deletes it.
func shownSize(diff FileDiff, before, after int64) int64 {
	if !diff.Binary && !diff.TooLarge {
		return 0
	}
	if after == 0 {
		return before
	}
	return after
}
