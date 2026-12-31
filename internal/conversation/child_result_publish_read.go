package conversation

import (
	"context"

	"github.com/jeffpierce/gormlin/internal/seam"
)

func (s *Store) ReadChildResultPublication(ctx context.Context, producer *WorkProducer, resultID seam.OpaqueID) (seam.ChildResultPublication, error) {
	if err := producer.validFor(s); err != nil {
		return seam.ChildResultPublication{}, err
	}
	if !boundedIdentity(string(resultID), 512) {
		return seam.ChildResultPublication{}, admissionProtocol("child_result_id", "The child result identity is invalid.")
	}
	return s.readChildPublication(ctx, producer, resultID)
}

// readChildPublication returns the publication this process made for a
// captured result, after checking it still belongs to that result and parent.
func (s *Store) readChildPublication(ctx context.Context, producer *WorkProducer, resultID seam.OpaqueID) (out seam.ChildResultPublication, err error) {
	if err = producer.validFor(s); err != nil {
		return out, err
	}
	st, err := s.children()
	if err != nil {
		return out, err
	}
	st.mu.Lock()
	out, ok := st.published[resultID]
	_, live := st.origins[st.results[resultID].ChildWorkOriginID]
	st.mu.Unlock()
	if !ok && !live {
		rec, _, _, readErr := s.coldResult(resultID)
		if readErr != nil {
			return out, readErr
		}
		for _, p := range rec.Publications {
			if p.ResultID == resultID {
				out, ok = p, true
			}
		}
	}
	if !ok {
		return seam.ChildResultPublication{}, conversationMissing("child_publication_missing")
	}
	obs, err := readChildResult(ctx, producer, resultID)
	if err != nil {
		return seam.ChildResultPublication{}, err
	}
	if obs.Source.Kind == childSourceNativeAbandon || obs.Source.Kind == childSourceOrdinaryAbandon {
		return seam.ChildResultPublication{}, admissionProtocol("local_abandon_capture_only", "Local abandonment is an unknown outcome. It has no parent publication receipt; explicitly retry the task after acknowledging the unknown remote effects.")
	}
	return out, nil
}
