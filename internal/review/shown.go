package review

import (
	"context"
	"errors"
	"fmt"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"github.com/jeffpierce/gormlin/internal/seam"
	"github.com/jeffpierce/gormlin/internal/tools"
)

// shownChange is what an agent last put in the What changes pane: a commit
// range to read (view) or a change it proposed from its conversation.
type shownChange struct {
	mu       sync.Mutex
	run, id  seam.OpaqueID
	view     *seam.ReviewProposal
	from, to string
}

// ShowRequest is a commit range to open in the What changes pane.
type ShowRequest struct {
	Intent     string `json:"intent"`
	FromCommit string `json:"from_commit"`
	ToCommit   string `json:"to_commit"`
}

// Show opens the difference between two commits in the What changes pane. It
// is read from Git's objects only; each file's lines are read when the page
// asks for them. There is nothing to approve, so nothing is retained.
func (s *Store) Show(ctx context.Context, workspace string, agent seam.OpaqueID, request ShowRequest) (seam.ReviewProposal, error) {
	started := time.Now()
	if strings.TrimSpace(request.Intent) == "" || request.FromCommit == "" || request.ToCommit == "" {
		return seam.ReviewProposal{}, errors.New("review: review_show needs intent, from_commit and to_commit")
	}
	root, err := gitText(ctx, workspace, "rev-parse", "--show-toplevel")
	if err != nil {
		return seam.ReviewProposal{}, err
	}
	root = filepath.FromSlash(root)
	if ctx, err = tools.WithProjectRepository(ctx, "review", "review_show", root); err != nil {
		return seam.ReviewProposal{}, err
	}
	commits := [2]string{request.FromCommit, request.ToCommit}
	for i, commit := range commits {
		if commits[i], err = gitText(ctx, root, "rev-parse", "--verify", "--end-of-options", commit+"^{commit}"); err != nil {
			return seam.ReviewProposal{}, fmt.Errorf("review: %q is not a commit in %s: %w", commit, root, err)
		}
	}
	files, err := rangeFiles(ctx, root, commits[0], commits[1])
	if err != nil {
		return seam.ReviewProposal{}, err
	}
	// The person's folder and file rules cover the whole range, as they cover
	// a published change: one closed file stops it.
	paths := make([]string, len(files))
	for i, file := range files {
		paths[i] = filepath.Join(root, filepath.FromSlash(file.Path))
		if err := tools.CheckProjectRead(ctx, "review", "review_show", paths[i]); err != nil {
			return seam.ReviewProposal{}, err
		}
	}
	if err := tools.AdmitLocalReads(ctx, paths...); err != nil {
		return seam.ReviewProposal{}, err
	}
	if err := tools.ConfirmProjectRepository(ctx, "review", "review_show"); err != nil {
		return seam.ReviewProposal{}, err
	}
	id := seam.NewOpaqueID()
	view := seam.ReviewProposal{ID: id, RunID: "shown-" + id, StandingAgentID: agent, Intent: request.Intent, State: seam.ReviewShown, Revision: 1,
		CreatedAt: time.Now().UTC(), Repository: root, BaseCommit: commits[0], HeadCommit: commits[1], Files: files}
	s.attributeAgentNames(ctx, []*seam.ReviewProposal{&view})
	s.openInPane(view.RunID, id, &view)
	s.logger().InfoContext(ctx, "review commit range shown", "module", "review", "proposal_id", id, "repository", root,
		"from_commit", commits[0], "to_commit", commits[1], "files", len(files), "duration_ms", time.Since(started).Milliseconds())
	return view, nil
}

// openInPane asks the page to open this change (topic review.shown).
func (s *Store) openInPane(run, id seam.OpaqueID, view *seam.ReviewProposal) {
	s.shown.mu.Lock()
	s.shown.run, s.shown.id, s.shown.view = run, id, view
	s.shown.mu.Unlock()
	if s.book == nil {
		return
	}
	if box := s.book.pushes.sink.Load(); box != nil && box.sink != nil {
		box.sink.Changed(seam.StateTopicReviewShown, seam.StateScopeGlobal, 0)
	}
}

// shownQuery answers the reads the run files have no part in: which change the
// pane was asked to open, and everything about a shown commit range.
func (s *Store) shownQuery(ctx context.Context, query seam.ReviewQuery) (reply seam.ReviewReply, mine bool, err error) {
	s.shown.mu.Lock()
	run, id, view := s.shown.run, s.shown.id, s.shown.view
	s.shown.mu.Unlock()
	if query.Action == seam.ReviewQueryShown {
		if id == "" {
			// After a restart, restore only the newest undecided chat
			// identity. Opening the pane reads that run, not its history.
			err = s.book.with(func() error {
				var newest pendingRun
				for key, p := range s.book.pending {
					if p.newer(newest) {
						newest, run, id = p, seam.OpaqueID(key), p.Shown
					}
				}
				return nil
			})
		}
		if id != "" {
			reply.Proposal = &seam.ReviewProposal{RunID: run, ID: id}
		}
		return reply, true, err
	}
	if view == nil || (query.ProposalID != id && query.RunID != run) {
		return reply, false, nil
	}
	switch query.Action {
	case seam.ReviewQueryList:
		reply.Proposals = []seam.ReviewProposal{*view}
	case seam.ReviewQueryProposal:
		reply.Proposal = view
	case seam.ReviewQueryFile:
		// The reply names the change; its file list was sent with the index.
		named := *view
		named.Files = nil
		reply.Proposal = &named
		for _, file := range view.Files {
			if file.Path != query.Path {
				continue
			}
			diff, err := rangeDiff(ctx, *view, file)
			if err != nil {
				return reply, true, err
			}
			reply, err = pagedFileReply(reply, diff, query)
			return reply, true, err
		}
		return reply, true, errors.New("review: that file is not in this commit range")
	default:
		return reply, true, errors.New("review: a shown commit range is for reading only")
	}
	return reply, true, nil
}

// rangeFiles is the index of a commit range: one git command for the paths and
// line counts, one for the sizes.
func rangeFiles(ctx context.Context, root, from, to string) ([]seam.ReviewFile, error) {
	raw, err := gitOutput(ctx, root, 0, "diff-tree", "-r", "-z", "--raw", "--numstat", "--no-abbrev", "--no-renames", "--no-ext-diff", "--no-textconv", from, to)
	if err != nil {
		return nil, err
	}
	type blobs struct{ before, after string }
	var files []seam.ReviewFile
	var sides []blobs
	var oids []string
	at := map[string]int{}
	fields := strings.Split(strings.TrimSuffix(string(raw), "\x00"), "\x00")
	for i := 0; i < len(fields); i++ {
		if entry, ok := strings.CutPrefix(fields[i], ":"); ok && i+1 < len(fields) {
			part := strings.Fields(entry) // old mode, new mode, old blob, new blob, status
			if len(part) != 5 {
				return nil, fmt.Errorf("review: unexpected git change entry %q", entry)
			}
			i++
			file := seam.ReviewFile{Path: fields[i], Disposition: seam.ReviewModified, BeforeMode: part[0], AfterMode: part[1]}
			switch part[4] {
			case "A":
				file.Disposition, file.BeforeMode = seam.ReviewAdded, ""
			case "D":
				file.Disposition, file.AfterMode = seam.ReviewDeleted, ""
			}
			at[file.Path] = len(files)
			files, sides, oids = append(files, file), append(sides, blobs{part[2], part[3]}), append(oids, part[2], part[3])
			continue
		}
		counts := strings.SplitN(fields[i], "\t", 3)
		if len(counts) != 3 {
			continue
		}
		file := &files[at[counts[2]]]
		if counts[0] == "-" {
			file.Binary = true
			continue
		}
		if _, err := fmt.Sscan(counts[0], &file.Added); err != nil {
			return nil, err
		}
		if _, err := fmt.Sscan(counts[1], &file.Removed); err != nil {
			return nil, err
		}
	}
	sizes, err := blobSizes(ctx, root, oids)
	if err != nil {
		return nil, err
	}
	for i := range files {
		before, after := sizes[sides[i].before], sizes[sides[i].after]
		files[i].TooLarge = max(before, after) > MaxFileBytes
		files[i].Size = shownSize(FileDiff{Binary: files[i].Binary, TooLarge: files[i].TooLarge}, before, after)
	}
	return files, nil
}

// rangeDiff is one file's diff in a shown commit range.
func rangeDiff(ctx context.Context, view seam.ReviewProposal, file seam.ReviewFile) (FileDiff, error) {
	diff := FileDiff{Path: file.Path, Binary: file.Binary, TooLarge: file.TooLarge, Lines: []DiffLine{}}
	if diff.Binary || diff.TooLarge {
		return diff, nil
	}
	args := append([]string{"diff-tree", "-p"}, diffFlags...)
	raw, err := gitOutput(ctx, view.Repository, 0, append(args, view.BaseCommit, view.HeadCommit, "--", file.Path)...)
	if err != nil {
		return diff, err
	}
	return parseUnified(diff, string(raw))
}
