package conversation

import (
	"context"
	"encoding/json"
	"sort"

	"github.com/jeffpierce/gormlin/internal/seam"
)

// readChildSnapshot returns a captured result of this process for the producer
// that owns it, together with the retained snapshot its run can be read from
// when an earlier process captured it, after the guards a reader must pass
// (producer capability, pending captures, association). The observation is
// captured under st.mu; reading its uncut run (full) happens off the lock, in
// the caller.
func readChildSnapshot(_ context.Context, producer *WorkProducer, resultID seam.OpaqueID) (childResultSnapshot, error) {
	var out childResultSnapshot
	if producer == nil {
		return out, producerUnavailable("producer_capability_invalid")
	}
	if err := producer.validFor(producer.store); err != nil {
		return out, err
	}
	root, err := producer.store.childCapturePendingRoot()
	if err != nil {
		return out, err
	}
	if err = checkPendingChildCaptureResult(root, resultID); err != nil {
		return out, err
	}
	st, err := producer.store.children()
	if err != nil {
		return out, err
	}
	st.mu.Lock()
	obs, ok := st.results[resultID]
	if ok {
		out = st.snapshotLocked(obs)
	}
	st.mu.Unlock()
	if err = checkPendingChildCaptureResult(root, resultID); err != nil {
		return childResultSnapshot{}, err
	}
	if !ok {
		return childResultSnapshot{}, conversationMissing("child_result_missing")
	}
	if obs.SchemaVersion != seam.ChildResultSchema || obs.ResultID != resultID || obs.Producer != producer.identity {
		return childResultSnapshot{}, admissionProtocol("result_association", "The child result observation association is invalid.")
	}
	return out, nil
}

// readChildResult returns a captured result of this process for the producer
// that owns it, with the whole run of an earlier process's row restored from
// its retained snapshot. An uncut result comes back as held; a cut one whose
// run cannot be restored is an explicit error, never a projected nil.
func readChildResult(ctx context.Context, producer *WorkProducer, resultID seam.OpaqueID) (seam.ChildResultObservation, error) {
	v, err := readChildSnapshot(ctx, producer, resultID)
	if err != nil {
		return seam.ChildResultObservation{}, err
	}
	return v.full()
}

func (s *Store) ReadChildResult(ctx context.Context, producer *WorkProducer, resultID seam.OpaqueID) (seam.ChildResultObservation, error) {
	if producer == nil {
		return seam.ChildResultObservation{}, producerUnavailable("producer_capability_invalid")
	}
	if err := producer.validFor(s); err != nil {
		return seam.ChildResultObservation{}, err
	}
	out, err := readChildResult(ctx, producer, resultID)
	if err == nil {
		s.log.Debug("conversation.child.result_read", "module", "conversation", "result_id", out.ResultID, "receipt_id", out.ReceiptID, "child_origin_id", out.ChildWorkOriginID, "source_receipt_id", out.Source.ReceiptID, "outcome", out.Outcome)
	}
	return out, err
}

// ReadPendingChildResults lists captured results whose delivery this process
// still owes (childPublicationSettled).
func (s *Store) ReadPendingChildResults(ctx context.Context, producer *WorkProducer, afterSequence int64, limit int) (seam.PendingChildResultPage, error) {
	var out seam.PendingChildResultPage
	if producer == nil {
		return out, producerUnavailable("producer_capability_invalid")
	}
	if err := producer.validFor(s); err != nil {
		return out, err
	}
	if afterSequence < 0 || limit < 0 || limit > 100 {
		return out, admissionProtocol("result_page_bounds", "Child result page bounds are invalid.")
	}
	if limit == 0 {
		limit = 25
	}
	root, err := s.childCapturePendingRoot()
	if err != nil {
		return out, err
	}
	if err = checkPendingChildCapturesForProducer(root, producer.identity); err != nil {
		return out, err
	}
	st, err := s.children()
	if err != nil {
		return out, err
	}
	if err = s.prepareChildResultSequence(ctx, st); err != nil {
		return out, err
	}
	st.mu.Lock()
	var pending []seam.ChildResultObservation
	for id, r := range st.results {
		if _, archivedRecovery := st.recoveredOrigins[r.ChildWorkOriginID]; archivedRecovery {
			continue
		}
		published := childPublicationSettled(st, id)
		quiet, recordedQuiet := st.quiet[id]
		if !published && (!recordedQuiet || quiet.HookPending) && r.Producer == producer.identity && r.ResultSequence > afterSequence {
			pending = append(pending, r)
		}
	}
	st.mu.Unlock()
	if err := ctx.Err(); err != nil {
		return out, err
	}
	sort.Slice(pending, func(a, b int) bool { return pending[a].ResultSequence < pending[b].ResultSequence })
	out.HasMore = len(pending) > limit
	if out.HasMore {
		pending = pending[:limit]
	}
	out.Results = make([]seam.ChildResultObservation, 0, len(pending))
	total := 0
	for _, obs := range pending {
		raw, _ := json.Marshal(obs)
		total += len(raw)
		if total > 16<<20 {
			return out, admissionProtocol("result_page_bounds", "The pending child result page exceeds its bound.")
		}
		out.Results = append(out.Results, obs)
	}
	out.ThroughSequence = afterSequence
	if len(out.Results) > 0 {
		out.ThroughSequence = out.Results[len(out.Results)-1].ResultSequence
	}
	if err = producer.validFor(s); err != nil {
		return out, err
	}
	if err = checkPendingChildCapturesForProducer(root, producer.identity); err != nil {
		return seam.PendingChildResultPage{}, err
	}
	s.log.Info("conversation.child.results_pending", "module", "conversation", "after_sequence", afterSequence, "through_sequence", out.ThroughSequence, "count", len(out.Results), "has_more", out.HasMore)
	return out, nil
}
