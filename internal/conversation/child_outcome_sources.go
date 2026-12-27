package conversation

import (
	"context"
	"reflect"

	"github.com/jeffpierce/gormlin/internal/seam"
)

// ReadChildOutcomeSources discovers actual retained sources; capture still
// validates the entire source through the authoritative C6 reader. They come
// in the order they happened, which is the order they are published in. It reads
// only this process's state and the child's own job: every origin read here
// was admitted and enrolled by this process, so each of its outcome sources
// (a decision, an invocation result, a stop) is recorded in that state when
// it is made. Sources that exist only in retained history belong to children
// of an earlier process, which the restart classification reads. Nothing here
// waits for, or fails because of, writes to other conversations or jobs.
func (s *Store) ReadChildOutcomeSources(ctx context.Context, producer *WorkProducer, origin seam.OpaqueID) ([]seam.ChildOutcomeSource, error) {
	if err := producer.validFor(s); err != nil {
		return nil, err
	}
	if _, err := s.readChildOriginEvidence(ctx, producer, origin); err != nil {
		return nil, err
	}
	// The sources other owners retain (provider result, decision, recovery,
	// abandon, operator stop) come from them; the pre-admission stop is ours.
	candidates, err := joinChildOutcomeCandidates(ctx, origin)
	if err != nil {
		return nil, err
	}
	if stop, stopErr := s.childStop(origin); stopErr != nil {
		return nil, stopErr
	} else if stop != nil {
		candidates = append(candidates, childStopOutcomeSource(stop))
	}
	if err = producer.validFor(s); err != nil {
		return nil, err
	}
	refusals, err := s.originRefusals(origin)
	if err != nil {
		return nil, err
	}
	return projectChildOutcomeSources(origin, candidates, refusals)
}

func childStopOutcomeSource(stop *seam.ChildStopReceipt) seam.ChildOutcomeSource {
	return seam.ChildOutcomeSource{Key: childSourceStop + ":" + string(stop.ReceiptID),
		Source: seam.ChildResultSource{Kind: childSourceStop, OperationID: stop.OperationID, ReceiptID: stop.ReceiptID}}
}

// projectChildOutcomeSources keeps the candidates' order, each source once, without the ones capture refused.
func projectChildOutcomeSources(origin seam.OpaqueID, candidates []seam.ChildOutcomeSource, refusals []seam.ChildResultCaptureRefusal) ([]seam.ChildOutcomeSource, error) {
	out := make([]seam.ChildOutcomeSource, 0, len(candidates))
	seen := make(map[string]seam.ChildResultSource, len(candidates))
	for _, item := range candidates {
		if prior, found := seen[item.Key]; found {
			if !reflect.DeepEqual(prior, item.Source) {
				return nil, admissionConflict("child_source_conflict", "Retained child outcomes have conflicting identities.")
			}
			continue
		}
		seen[item.Key] = item.Source
		if err := validateChildResultSource(item.Source); err != nil {
			return nil, err
		}
		refused, err := captureRefused(refusals, origin, item.Source)
		if err != nil {
			return nil, err
		}
		if !refused {
			out = append(out, item)
		}
	}
	return out, nil
}

// ReadConversationCoordinate reads an exact historical conversation identity,
// never the current Main route or selected UI attachment.
func (s *Store) ReadConversationCoordinate(ctx context.Context, id seam.OpaqueID) (seam.ConversationCoordinate, error) {
	if !boundedIdentity(string(id), 512) {
		return seam.ConversationCoordinate{}, admissionProtocol("coordinate_identity", "The conversation identity is invalid.")
	}
	return readCoordinate(ctx, id)
}
