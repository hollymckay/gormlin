package conversation

import (
	"context"
	"crypto/sha256"
	"errors"
	"fmt"
	"log/slog"
	"os"
	"slices"
	"sync"

	"github.com/jeffpierce/gormlin/internal/filestore"
	"github.com/jeffpierce/gormlin/internal/jobfiles"
	"github.com/jeffpierce/gormlin/internal/seam"
)

// Old callers have a chat, command, operation or result ID, not a job ID.
// Keep only reverse pointers on disk. Never build these by reading history at
// startup. Writers add pointers BEFORE the corresponding job write; an orphan
// pointer (failed write or deleted job) is harmless because every read checks
// the named assignment. No body, grant or delivery state is cached here.
const childHistoryDir = "child-history/"

var childHistoryMu sync.Mutex

type childPointers map[string][]seam.OpaqueID

func childPointerKey(kind string, id seam.OpaqueID) string {
	return fmt.Sprintf("%x", sha256.Sum256([]byte(kind+"\x00"+string(id))))
}

func (p childPointers) add(kind string, key, origin seam.OpaqueID) {
	if key == "" {
		return
	}
	hash := childPointerKey(kind, key)
	if !slices.Contains(p[hash], origin) {
		p[hash] = append(p[hash], origin)
	}
}

func (p childPointers) admission(a seam.ChildAdmission) {
	p.add("chat", a.Child.ConversationID, a.WorkOriginID)
	p.add("operation", a.OperationID, a.WorkOriginID)
	if a.WorkOriginID != childAdmissionOrigin(a.CommandID) {
		p.add("legacy_command", a.CommandID, a.WorkOriginID)
	}
}

func (p childPointers) result(r seam.ChildResultObservation) {
	p.add("result", r.ResultID, r.ChildWorkOriginID)
	p.add("operation", r.Source.OperationID, r.ChildWorkOriginID)
	p.add("operation", r.OriginalOperationID, r.ChildWorkOriginID)
}

func readChildPointers(files *filestore.Store, shard string, expected bool) (childPointers, error) {
	rows := childPointers{}
	if err := files.ReadJSON(childHistoryDir+shard+".json", &rows); err != nil {
		if !expected && errors.Is(err, os.ErrNotExist) {
			return rows, nil
		}
		return nil, fmt.Errorf("read child history shard %s: %w", shard, err)
	}
	if len(rows) == 0 {
		return nil, fmt.Errorf("child history shard %s is empty", shard)
	}
	return rows, nil
}

// Write the shard before declaring it present, and both before the job. A
// crash can leave only an extra candidate, never a job without its pointer.
func (p childPointers) save(files *filestore.Store) error {
	childHistoryMu.Lock()
	defer childHistoryMu.Unlock()
	marks, err := childSequenceFloor(files)
	if err != nil {
		return err
	}
	// Create the marks first on a fresh profile: even an interrupted first
	// admission can be retried without mistaking its unused shard for loss.
	if len(marks.Shards) == 0 {
		if err := files.WriteJSON(childSequenceFile, marks); err != nil {
			return err
		}
	}
	changed := map[string]childPointers{}
	dirty := false
	for hash, ids := range p {
		shard := hash[:2]
		rows := changed[shard]
		if rows == nil {
			rows, err = readChildPointers(files, shard, marks.Shards[shard])
			if err != nil {
				return err
			}
		}
		for _, id := range ids {
			if !slices.Contains(rows[hash], id) {
				rows[hash] = append(rows[hash], id)
				changed[shard] = rows
			}
		}
		if !marks.Shards[shard] {
			marks.Shards[shard] = true
			dirty = true
		}
	}
	for shard, rows := range changed {
		if err := files.WriteJSON(childHistoryDir+shard+".json", rows); err != nil {
			return fmt.Errorf("save child history pointers: %w", err)
		}
	}
	if dirty {
		return files.WriteJSON(childSequenceFile, marks)
	}
	return nil
}

func (s *Store) childPointers(kind string, key seam.OpaqueID) ([]seam.OpaqueID, error) {
	if s == nil || s.homes == nil || s.homes.Files == nil {
		return nil, fmt.Errorf("child history storage is unavailable")
	}
	hash := childPointerKey(kind, key)
	childHistoryMu.Lock()
	defer childHistoryMu.Unlock()
	marks, err := childSequenceFloor(s.homes.Files)
	if err != nil {
		return nil, err
	}
	if !marks.Shards[hash[:2]] {
		return nil, nil
	}
	rows, err := readChildPointers(s.homes.Files, hash[:2], true)
	return rows[hash], err
}

func (s *Store) indexChildAdmission(a seam.ChildAdmission) error {
	p := childPointers{}
	p.admission(a)
	return p.save(s.homes.Files)
}

// PrepareChildHistory is for the exclusive OFFLINE upgrade only. Both homes
// contribute sequence numbers and refusals, and archived assignments can be
// restored later. The tool must finish this before certifying the profile.
func PrepareChildHistory(ctx context.Context, files *filestore.Store, jobs *jobfiles.Store) error {
	if files == nil || jobs == nil {
		return fmt.Errorf("child history preparation requires both profile stores")
	}
	pointers := childPointers{}
	var high childSequenceMarks
	_, counts, err := jobs.ScanRetainedKind(ctx, childJobKind, func(e jobfiles.RetainedEntry) error {
		if e.Problem != "" {
			return jobfiles.RetainedProblemError(e)
		}
		if e.Job.Kind != childJobKind {
			return nil
		}
		rec, err := decodeChildAssignment(e.Job)
		if err != nil {
			return err
		}
		pointers.admission(rec.Admission)
		for _, r := range rec.Results {
			high.Results = max(high.Results, r.ResultSequence)
			pointers.result(r)
		}
		for _, r := range rec.CaptureRefusals {
			high.Refusals = max(high.Refusals, r.Sequence)
			pointers.add("refusal", r.ParentConversationID, rec.Admission.WorkOriginID)
		}
		for _, pub := range rec.Publications {
			pointers.add("legacy_inbox", pub.Wake.WorkOriginID, rec.Admission.WorkOriginID)
		}
		return nil
	})
	if err != nil {
		return err
	}
	if counts.StampMoved || counts.Moved != 0 || counts.Gone != 0 {
		return fmt.Errorf("jobs changed during child history preparation")
	}
	// Rebuild from the records, not from possibly missing reverse pointers.
	// Preserve any previously reserved ranges across repeated preparations.
	var previous childSequenceMarks
	if err := files.ReadJSON(childSequenceFile, &previous); err != nil && !errors.Is(err, os.ErrNotExist) {
		return err
	}
	high.Results = max(high.Results, previous.Results)
	high.Refusals = max(high.Refusals, previous.Refusals)
	high.Version, high.Shards = 1, map[string]bool{}
	shards := map[string]childPointers{}
	for hash, ids := range pointers {
		shard := hash[:2]
		if shards[shard] == nil {
			shards[shard] = childPointers{}
		}
		shards[shard][hash] = ids
	}
	for shard, rows := range shards {
		if err := ctx.Err(); err != nil {
			return err
		}
		if err := files.WriteJSON(childHistoryDir+shard+".json", rows); err != nil {
			return err
		}
		high.Shards[shard] = true
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	if err := files.WriteJSON(childSequenceFile, high); err != nil {
		return err
	}
	slog.Info("conversation.child.history_prepared", "module", "conversation", "jobs", counts.Listed, "keys", len(pointers), "result_high", high.Results, "refusal_high", high.Refusals)
	return nil
}
