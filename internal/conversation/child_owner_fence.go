package conversation

import (
	"context"
	"encoding/json"
	"fmt"

	"github.com/jeffpierce/gormlin/internal/jobfiles"
	"github.com/jeffpierce/gormlin/internal/seam"
)

// beginFreshChildOperation fences the minted ID before an owner records it.
// The envelope must still be absent; WriteIfAbsent performs the final create.
func (s *Store) beginFreshChildOperation(ctx context.Context, origin seam.OpaqueID) (func(), error) {
	finish, err := s.homes.Jobs.BeginOwnerOperation(ctx, string(origin))
	if err != nil {
		return nil, err
	}
	if err = s.homes.Jobs.CheckFreshIdentity(string(origin)); err != nil {
		finish()
		return nil, fmt.Errorf("check new child identity: %w", err)
	}
	return finish, nil
}

// beginParentChildOperation protects the exact retained parent identity while
// a new descendant can become an obligation of that parent.
func (s *Store) beginParentChildOperation(ctx context.Context, id seam.OpaqueID, parent seam.ConversationCoordinate) (func(), error) {
	root, err := s.childCapturePendingRoot()
	if err != nil {
		return nil, err
	}
	finishControl, err := beginPendingSensitiveChildControl(root, id)
	if err != nil {
		return nil, err
	}
	registered := false
	var finish func()
	defer func() {
		if !registered {
			defer finishControl()
			if finish != nil {
				finish()
			}
		}
	}()
	finish, err = s.homes.Jobs.BeginOwnerOperation(ctx, string(id))
	if err != nil {
		return nil, err
	}
	if err = s.validateRetainedParentChild(id, parent); err != nil {
		return nil, err
	}
	registered = true
	return func() { defer finishControl(); finish() }, nil
}

// validateRetainedParentChild checks that a new child's parent work origin is
// an active assignment of this parent conversation. The saved job is the
// record: the process projection is refreshed from it, never compared to it.
func (s *Store) validateRetainedParentChild(id seam.OpaqueID, parent seam.ConversationCoordinate) error {
	root, err := s.childCapturePendingRoot()
	if err != nil {
		return err
	}
	if err = checkPendingChildCaptureOrigin(root, id); err != nil {
		return err
	}
	job, archived, err := s.homes.Jobs.ReadRetained(string(id))
	if err != nil {
		if jobfiles.IsMissing(err) {
			return conversationMissing("parent_work_origin_unavailable")
		}
		return fmt.Errorf("read retained parent child assignment: %w", err)
	}
	if archived {
		return conversationMissing("parent_work_origin_unavailable")
	}
	if job.Kind != childJobKind {
		return fmt.Errorf("retained parent child assignment %s has kind %q", id, job.Kind)
	}
	rec, err := decodeChildAssignment(job)
	if err != nil {
		return fmt.Errorf("read retained parent child assignment %s: %w", id, err)
	}
	a := rec.Admission
	if !((a.Destination.ConversationID == parent.ConversationID && a.Destination.StandingAgentID == parent.StandingAgentID) ||
		(a.Child.ConversationID == parent.ConversationID && a.Child.StandingAgentID == parent.StandingAgentID)) {
		return conversationMissing("parent_work_origin_scope")
	}
	st, err := s.children()
	if err != nil {
		return err
	}
	st.mu.Lock()
	// The projection keeps the assignment only: the child's captured rows live
	// in the job file and in st.results, and a copy of them here would hold a
	// second whole run in memory for the life of this process.
	rec = rec.originHeader()
	if _, ok := st.origins[id]; ok {
		st.origins[id] = rec
	} else if _, ok := st.recoveredOrigins[id]; ok {
		st.recoveredOrigins[id] = rec
	}
	st.mu.Unlock()
	if err = checkPendingChildCaptureOrigin(root, id); err != nil {
		return err
	}
	return nil
}

// beginChildCaptureOperation covers capture, permanent-refusal settlement,
// and their callbacks. A capture of the same origin that is writing its result
// holds childCloseoutMu until the write returns, so taking the lock waits for
// it, or until ctx ends: then the operation is finished and ctx.Err() returned.
func (s *Store) beginChildCaptureOperation(ctx context.Context, producer *WorkProducer, command seam.ChildResultCaptureCommand) (func(), error) {
	if s.homes == nil || s.homes.Jobs == nil {
		return nil, fmt.Errorf("child assignment storage is unavailable")
	}
	finish, err := s.homes.Jobs.BeginOwnerOperation(ctx, string(command.ChildWorkOriginID))
	if err != nil {
		return nil, err
	}
	if err = s.lockChildCloseout(ctx, "capture_check", "child_origin_id", safeLogID(command.ChildWorkOriginID), "command_id", safeLogID(command.CommandID)); err != nil {
		finish()
		return nil, err
	}
	projectionChanged := false
	err = s.validateRetainedChildCapture(producer.identity, command, &projectionChanged)
	childCloseoutMu.Unlock()
	if projectionChanged {
		notifyState(seam.StateTopicJobs, seam.StateScopeGlobal, 0)
	}
	if err != nil {
		finish()
		return nil, err
	}
	return finish, nil
}

// validateRetainedChildCapture runs after owner registration. The saved job is
// the record for this child: the process projection and the row held for this
// result source are refreshed from it. A source the file holds twice keeps its
// last row.
func (s *Store) validateRetainedChildCapture(identity seam.WorkProducerIdentity, command seam.ChildResultCaptureCommand, projectionChanged *bool) error {
	origin := command.ChildWorkOriginID
	job, _, err := s.homes.Jobs.ReadRetained(string(origin))
	if err != nil {
		return fmt.Errorf("read retained child assignment: %w", err)
	}
	if job.Kind != childJobKind {
		return fmt.Errorf("retained child assignment %s has kind %q", origin, job.Kind)
	}
	var retained childOriginRecord
	if err = json.Unmarshal(job.Body, &retained); err != nil {
		return fmt.Errorf("read retained child assignment %s: %w", origin, err)
	}
	if retained.Admission.WorkOriginID != origin {
		return fmt.Errorf("child capture origin differs from job %s", origin)
	}
	retained.collapseResultRows()
	// A permanently refused source stays refused even if its transcript later
	// changes. Replay the exact receipt without a second settlement or wake.
	if refused := savedCaptureRefusal(retained.CaptureRefusals, command); refused != nil {
		if retained.Admission.Producer != identity {
			return conversationMissing("work_origin_missing")
		}
		childLog(s).Info("conversation.child.result_capture_refusal_replayed", "module", "conversation", "child_origin_id", origin, "refusal_id", refused.RefusalID, "cause_type", refused.CauseType)
		return seam.ChildResultCaptureSettledError{RefusalID: refused.RefusalID, Cause: admissionProtocol(refused.CauseType, refused.Cause)}
	}
	st, err := s.children()
	if err != nil {
		return err
	}
	// The rows read here are for this call's selection; what is kept as the
	// process projection is the assignment without them, since a result's run
	// belongs to its job file and to st.results, not to the origin book.
	projection := retained.originHeader()
	st.mu.Lock()
	if _, ok := st.origins[origin]; ok {
		st.origins[origin] = projection
	} else if _, ok := st.recoveredOrigins[origin]; ok {
		st.recoveredOrigins[origin] = projection
	}
	var saved *seam.ChildResultObservation
	for i := range retained.Results {
		obs := &retained.Results[i]
		if obs.Source.Kind == command.Source.Kind && obs.Source.ReceiptID == command.Source.ReceiptID {
			saved = obs
		}
	}
	if _, live := st.origins[origin]; !live {
		// A stop owner can still record delivery of its own new stop. A cold
		// lookup otherwise grants only replay, never a new capture capability.
		if retained.Admission.Producer != identity || saved == nil && command.Source.Kind != childSourceStop {
			st.mu.Unlock()
			return conversationMissing("work_origin_missing")
		}
	}
	if saved != nil {
		for id, current := range st.results {
			if id != saved.ResultID && current.ChildWorkOriginID == origin &&
				current.Source.Kind == saved.Source.Kind && current.Source.ReceiptID == saved.Source.ReceiptID {
				delete(st.results, id)
				*projectionChanged = true
			}
		}
		if _, ok := st.results[saved.ResultID]; !ok {
			*projectionChanged = true
		}
		st.results[saved.ResultID] = resultHeader(*saved)
		if _, live := st.origins[origin]; !live {
			st.earlier[saved.ResultID] = struct{}{}
		}
		if saved.ResultSequence > st.resultSeq {
			st.resultSeq = saved.ResultSequence
		}
	}
	st.mu.Unlock()
	return nil
}
