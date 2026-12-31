package review

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"

	"github.com/jeffpierce/gormlin/internal/seam"
)

// readFeedbackResource reads one request-changes resource under the book lock.
func (s *Store) readFeedbackResource(ctx context.Context, resourceID seam.OpaqueID) (FeedbackResource, error) {
	var out FeedbackResource
	err := s.book.with(func() (e error) {
		if e = s.book.loadKey("feedback:" + string(resourceID)); e != nil {
			return e
		}
		out, e = s.feedbackResourceLocked(ctx, resourceID)
		return
	})
	return out, err
}

// feedbackResourceLocked is readFeedbackResource for a caller already holding
// the book lock.
func (s *Store) feedbackResourceLocked(ctx context.Context, resourceID seam.OpaqueID) (FeedbackResource, error) {
	var out FeedbackResource
	a, err := s.book.actionByTask(string(resourceID))
	if err != nil {
		return out, err
	}
	row, err := s.book.proposal(a.ProposalID, "")
	if err != nil {
		return out, err
	}
	proposalState, proposalRevision := row.Proposal.State, row.Proposal.Revision
	if a.Action != "request_changes" || a.Task != string(resourceID) || a.Receipt == "" || len(a.Receipt) > 16<<20 {
		return out, errors.New("review: feedback resource action is invalid")
	}
	var command seam.ReviewCommand
	if err := json.Unmarshal([]byte(a.Request), &command); err != nil {
		return out, fmt.Errorf("review: feedback command request is not decodable: %w", err)
	}
	if json.Unmarshal([]byte(a.Receipt), &out) != nil {
		return out, errors.New("review: feedback resource receipt is invalid")
	}
	if a.State == "interrupted" {
		return out, nil
	}
	if out.Worktree != nil {
		return readWorktreeFeedbackResource(resourceID, out, command, row, a.State)
	}
	if out.RunReviewSet != nil {
		return readRunFeedbackResource(ctx, resourceID, out, command, seam.OpaqueID(a.Principal), row.Proposal, a.State)
	}
	// The receipt is this book's own record: it is used as written, not
	// re-checked field by field against the proposal or the conversation.
	settled := out.Delivery != (seam.ReviewFeedbackReceipt{})
	if a.State != "queued" || !((proposalState == "proposed" && proposalRevision == command.Revision && !settled) ||
		(proposalState == "changes_requested" && proposalRevision == command.Revision+1)) {
		return FeedbackResource{}, errors.New("review: feedback resource is not queued for this proposal revision")
	}
	return out, nil
}
