package review

import (
	"context"
	"encoding/json"
	"errors"
	"log/slog"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/jeffpierce/gormlin/internal/conversation"
	"github.com/jeffpierce/gormlin/internal/homes"
	"github.com/jeffpierce/gormlin/internal/seam"
)

type WorkerQualifier interface {
	QualifyWorkerTarget(context.Context, seam.DAGWorkerIdentity) (seam.DAGWorkerTarget, error)
}
type Store struct {
	book          *book
	conversations *conversation.Store
	workers       WorkerQualifier
	agentNames    AgentNameReader
	runCatalog    RunReviewCatalog
	worktrees     seam.WorktreeResolver
	ownerTier     RunOwnerTier
	approvalNotes approvalNotes
	shown         shownChange
	log           *slog.Logger
}

// SetConversationStore installs the canonical inbox authority used to qualify
// a feedback item against its shared accepted operation.
func (s *Store) SetConversationStore(conversations *conversation.Store) {
	if s != nil && s.conversations == nil && conversations != nil {
		s.conversations = conversations
		setConversationEvidence(conversations)
	}
}

func NewStore(db *homes.Homes, workers WorkerQualifier, log *slog.Logger) *Store {
	if log == nil {
		log = slog.Default()
	}
	s := &Store{workers: workers, log: log}
	if db != nil {
		s.book = newBook(db.Jobs, log)
		s.book.files = db.Files
	}
	return s
}

type PublishRequest struct {
	Intent         string        `json:"intent"`
	Paths          []string      `json:"paths"`
	FeedbackItemID seam.OpaqueID `json:"feedback_item_id,omitempty"`
}
type Proposal struct {
	Origin               *seam.ReviewOrigin `json:"origin,omitempty"`
	RunSet               *RunSetSnapshot    `json:"run_set,omitempty"`
	SupersedesProposalID seam.OpaqueID      `json:"supersedes_proposal_id,omitempty"`
	ID                   seam.OpaqueID      `json:"proposal_id"`
	RunID                seam.OpaqueID      `json:"run_id"`
	TaskID               seam.OpaqueID      `json:"task_id,omitempty"`
	AttemptID            seam.OpaqueID      `json:"attempt_id,omitempty"`
	StandingAgentID      seam.OpaqueID      `json:"standing_agent_id,omitempty"`
	Intent               string             `json:"intent"`
	State                string             `json:"state"`
	Revision             int64              `json:"revision"`
	CreatedAt            time.Time          `json:"created_at"`
	Snapshot             Snapshot           `json:"snapshot"`
	// Worktree is set when the work was done in a DAG worker worktree: landing
	// commits to its task branch and merges that branch onto the base branch.
	Worktree *seam.WorktreeOrigin `json:"worktree,omitempty"`
}

// Publish retains a change an agent proposes. A Jobs worker's is its task's
// whole worktree; any other agent's is the paths it named in the workspace it
// runs in, and opens in the What changes pane.
// Filesystem/Git reads happen outside the book lock.
func (s *Store) Publish(ctx context.Context, id seam.DAGWorkerIdentity, workspace string, request PublishRequest) (Proposal, error) {
	if s == nil || s.book == nil {
		return Proposal{}, errors.New("review: publication authority unavailable")
	}
	if err := s.ready(ctx, "Store.Publish (review_publish)"); err != nil {
		return Proposal{}, err
	}
	if id.OperationID == "" || id.ToolCallID == "" || !utf8.ValidString(request.Intent) || strings.TrimSpace(request.Intent) == "" || len(request.Paths) == 0 {
		return Proposal{}, errors.New("review: invalid publication identity or manifest")
	}
	var existing Proposal
	var found bool
	if err := s.book.with(func() (e error) {
		if e = s.book.loadKey(callKey(string(id.OperationID), id.ToolCallID)); e != nil {
			return e
		}
		existing, found, e = s.book.replay(id)
		return
	}); err != nil || found {
		return existing, err
	}
	target, supersedes, err := s.qualifyPublication(ctx, id, request.FeedbackItemID)
	if err != nil {
		return Proposal{}, err
	}
	var worktree *seam.WorktreeOrigin
	if s.worktrees != nil && target.TaskID != "" {
		if worktree, err = s.worktrees.WorktreeOf(target.RunID, target.TaskID, target.AttemptID); err != nil {
			return Proposal{}, err
		}
	}
	var snapshot Snapshot
	if worktree != nil {
		snapshot, err = s.captureWorktreePublication(ctx, workspace, *worktree)
	} else {
		snapshot, err = Capture(ctx, workspace, request.Paths)
	}
	if err != nil {
		return Proposal{}, err
	}
	identity, err := json.Marshal(id)
	if err != nil {
		return Proposal{}, err
	}
	var proposal Proposal
	err = s.book.admitTo(string(target.RunID), func() error {
		var e error
		if existing, found, e = s.book.replay(id); e != nil || found {
			return e
		}
		if supersedes != "" {
			prior, e := s.book.proposal(string(supersedes), string(target.PrincipalID))
			if e != nil {
				return e
			}
			if prior.Proposal.Snapshot.Repository != snapshot.Repository {
				return errors.New("review: replacement workspace differs from the reviewed repository")
			}
		}
		newID := seam.NewOpaqueID()
		if target.RunID == "" {
			target.RunID = chatRunPrefix + newID
		}
		proposal = Proposal{ID: newID, SupersedesProposalID: supersedes, RunID: target.RunID, TaskID: target.TaskID, AttemptID: target.AttemptID,
			StandingAgentID: target.StandingAgentID, Intent: request.Intent, State: "proposed", Revision: 1, CreatedAt: time.Now().UTC(), Snapshot: snapshot, Worktree: worktree}
		s.book.addProposal(&proposalRow{Principal: string(target.PrincipalID), OperationID: string(id.OperationID),
			ToolCallID: id.ToolCallID, Identity: identity, OriginKind: "worker_proposal", Proposal: proposal})
		return nil
	})
	if err != nil || found {
		return existing, err
	}
	s.log.InfoContext(ctx, "review proposal published", "module", "review", "proposal_id", proposal.ID, "run_id", target.RunID, "task_id", target.TaskID, "attempt_id", target.AttemptID, "standing_agent_id", target.StandingAgentID, "conversation_id", id.Origin.ConversationID, "operation_id", id.OperationID, "digest", snapshot.Digest, "files", len(snapshot.Files))
	if chatRun(proposal.RunID) {
		s.openInPane(proposal.RunID, proposal.ID, nil)
	}
	return proposal, nil
}

func (b *book) replay(id seam.DAGWorkerIdentity) (Proposal, bool, error) {
	row := b.proposalByCall(string(id.OperationID), id.ToolCallID)
	if row == nil {
		return Proposal{}, false, nil
	}
	return row.Proposal, true, nil
}

func (s *Store) Read(ctx context.Context, _ seam.SurfaceEndpoint, proposalID seam.OpaqueID) (Proposal, error) {
	return s.readProposal(ctx, proposalID, true)
}

// readProposal reads the run's file only for a whole proposal, one with its
// file contents and diff rows.
func (s *Store) readProposal(ctx context.Context, proposalID seam.OpaqueID, whole bool) (Proposal, error) {
	if s == nil || s.book == nil {
		return Proposal{}, errors.New("review: read authority unavailable")
	}
	if err := s.ready(ctx, "Store.Read"); err != nil {
		return Proposal{}, err
	}
	var proposal Proposal
	err := s.book.with(func() error {
		if err := s.book.loadKey("proposal:" + string(proposalID)); err != nil {
			return err
		}
		row, e := s.book.proposal(string(proposalID), "")
		if e != nil {
			return e
		}
		if whole {
			proposal, e = s.book.wholeProposal(row)
		} else {
			proposal = row.Proposal
		}
		return e
	})
	return proposal, err
}

// CanCleanupWorktree is the review book's release gate for a worker checkout.
// Proposed, feedback-requested and recoverable effect states still have live
// readers; only a rejected or landed proposal has released its exact origin,
// and EVERY proposal of the attempt that names the checkout must have.
func (s *Store) CanCleanupWorktree(ctx context.Context, runID, taskID, attemptID, proposalID seam.OpaqueID, principal string) (bool, error) {
	if s == nil || s.book == nil {
		return false, errors.New("review: cleanup release state unavailable")
	}
	if err := s.ready(ctx, "CanCleanupWorktree"); err != nil {
		return false, err
	}
	allowed := true
	err := s.book.with(func() error {
		rows, err := s.book.cleanup(string(runID))
		if err != nil {
			return err
		}
		found := false
		for _, p := range rows {
			if p.Task != taskID || p.Attempt != attemptID {
				continue
			}
			if p.Principal != principal || (proposalID != "" && p.ID != proposalID) {
				return errors.New("review: cleanup proposal identity changed")
			}
			found = true
			// A superseded proposal is still addressable by its exact ID (read,
			// approve, feedback), so it releases the checkout only once it is
			// itself landed or rejected, whatever happened to its replacement.
			if p.State != "rejected" && p.State != "landed" {
				allowed = false
			}
		}
		if proposalID != "" && !found {
			return errNotFound
		}
		return nil
	})
	return allowed, err
}
