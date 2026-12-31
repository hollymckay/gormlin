package goals

import (
	"context"
	"crypto/sha256"
	"errors"
	"fmt"
	"os"
	"slices"
	"sync"

	"github.com/jeffpierce/gormlin/internal/filestore"
	"github.com/jeffpierce/gormlin/internal/jobfiles"
	"github.com/jeffpierce/gormlin/internal/seam"
)

// A hint names a file to check, never proof of ownership. Write hints BEFORE
// committing the corresponding history. An interrupted save can only leave
// extra candidates; indexOne verifies the active file and its committed rows.
// Archive, deletion and stale control bindings therefore need no index surgery.
// Shard by key so even a negative lookup needs no listing or history walk.
type goalLinks map[byte]map[string][]seam.OpaqueID

var linkLocks [256]sync.Mutex

func (h goalLinks) add(kind string, key, goal seam.OpaqueID) {
	if key == "" {
		return
	}
	k := kind + ":" + string(key)
	bucket := sha256.Sum256([]byte(k))[0]
	if h[bucket] == nil {
		h[bucket] = make(map[string][]seam.OpaqueID)
	}
	h[bucket][k] = addGoalID(h[bucket][k], goal)
}

func readLinkBucket(files *filestore.Store, bucket byte) (string, map[string][]seam.OpaqueID, error) {
	path := fmt.Sprintf("jobs-index/goal-links-v1/%02x.json", bucket)
	rows := make(map[string][]seam.OpaqueID)
	err := files.ReadJSON(path, &rows)
	if errors.Is(err, os.ErrNotExist) {
		err = nil
	}
	if err == nil && rows == nil {
		err = fmt.Errorf("goals: invalid lookup file %s", path)
	}
	return path, rows, err
}

func mergeLinks(files *filestore.Store, bucket byte, additions map[string][]seam.OpaqueID) error {
	linkLocks[bucket].Lock()
	defer linkLocks[bucket].Unlock()
	path, rows, err := readLinkBucket(files, bucket)
	if err != nil {
		return err
	}
	changed := false
	for k, ids := range additions {
		for _, id := range ids {
			if !slices.Contains(rows[k], id) {
				rows[k] = append(rows[k], id)
				changed = true
			}
		}
	}
	if !changed {
		return nil
	}
	return files.WriteJSON(path, rows)
}

func (s *Store) linkedGoals(ctx context.Context, kind string, keys ...seam.OpaqueID) ([]seam.OpaqueID, error) {
	query := make(goalLinks)
	for _, key := range keys {
		query.add(kind, key, "")
	}
	var out []seam.OpaqueID
	for bucket, want := range query {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		linkLocks[bucket].Lock()
		_, rows, err := readLinkBucket(s.homes.Files, bucket)
		linkLocks[bucket].Unlock()
		if err != nil {
			return nil, err
		}
		for k := range want {
			for _, id := range rows[k] {
				out = addGoalID(out, id)
			}
		}
	}
	return out, nil
}

func (s *Store) indexLinks(ctx context.Context, kind string, keys ...seam.OpaqueID) error {
	ids, err := s.linkedGoals(ctx, kind, keys...)
	if err != nil {
		return err
	}
	for _, id := range ids {
		if err := s.indexOne(ctx, id); err != nil {
			return err
		}
	}
	return nil
}

// Unfinished parents are in indexWorking. At the terminal transition retain
// their reverse links for exact reads after restart; later saves add only
// changed records (notably attempts of the still finishing operation).
func saveGoalLinks(files *filestore.Store, g *goal, changes []appendedPosition, all bool) error {
	if !goalEnded(g) {
		return nil
	}
	links := make(goalLinks)
	add := func(kind string, key seam.OpaqueID) { links.add(kind, key, g.id()) }
	record := func(list string, i int) {
		switch list {
		case "memberships":
			add("attempt", g.body.Memberships[i].AttemptID)
		case "children":
			c := g.body.Children[i]
			add("origin", c.WorkOriginID)
			for _, id := range c.ConversationIDs {
				add("child", id)
			}
		case "decisions":
			d := g.body.Decisions[i]
			if d.Admission != nil {
				add("operation", d.Admission.OperationID)
			}
			for _, id := range decisionInboxIDs(d) {
				add("item", id)
			}
		}
	}
	if all {
		add("chat_"+string(g.body.State), g.body.Original.ConversationID)
		for i := range g.body.Memberships {
			record("memberships", i)
		}
		for i := range g.body.Children {
			record("children", i)
		}
		for i := range g.body.Decisions {
			record("decisions", i)
		}
	} else {
		for _, p := range changes {
			record(p.name, p.index)
		}
	}
	for bucket, additions := range links {
		if err := mergeLinks(files, bucket, additions); err != nil {
			return fmt.Errorf("goals: retain lookup links for %s: %w", g.id(), err)
		}
	}
	return nil
}

// PrepareJobRecovery is for the offline upgrade only. Old envelopes have no
// pending bit. Last committed rows win, including superseding cancellations;
// no usage snapshot, provisional or otherwise, makes a goal boot work.
func PrepareJobRecovery(ctx context.Context, files *filestore.Store, job jobfiles.Job) (bool, error) {
	if job.Kind != KindGoal || files == nil || job.ID == "" {
		return false, fmt.Errorf("goals: recovery preparation requires a goal and file store")
	}
	if job.State == jobfiles.StateFailed {
		return false, fmt.Errorf("goals: terminal envelope %s has no matching goal state: %s", job.ID, job.State)
	}
	if job.State != jobfiles.StateDone && job.State != jobfiles.StateCancelled {
		return false, nil
	}
	g, err := newHistoryStore(files, nil).selected(ctx, job, "children", "cancellations", "memberships", "decisions")
	if err != nil {
		return false, err
	}
	if !goalEnded(g) || jobState(g.body.State) != job.State || g.body.HistoryBytes < 0 || g.layout != nil && g.layout.size < g.body.HistoryBytes {
		return false, fmt.Errorf("goals: incomplete terminal history or state for %s", job.ID)
	}
	for _, c := range g.body.Cancellations {
		if cancellationPending(c.State) && (c.GoalID != g.id() || c.OperationID == "") {
			return false, fmt.Errorf("goals: incomplete pending cancellation identity for %s", job.ID)
		}
	}
	for _, c := range g.body.Children {
		if c.Kind == childKindJob && c.State == "outstanding" && (c.WorkOriginID == "" || c.JobAttemptID == "") {
			return false, fmt.Errorf("goals: incomplete outstanding command job identity for %s", job.ID)
		}
	}
	return g.pendingWork() != 0, saveGoalLinks(files, g, nil, true)
}
