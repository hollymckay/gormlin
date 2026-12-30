package usage

import (
	"context"
	"fmt"
	"sort"

	"github.com/jeffpierce/gormlin/internal/seam"
)

// ReadTurnRoutes answers which account, payer lane and model answered each
// named turn of one conversation, from the attribution recorded when each
// attempt was admitted. One pass selects all operation hashes; rows of another
// conversation are never returned. An operation with no admitted attempt is
// simply absent: the reader shows "not recorded", never a guess.
func (s *Store) ReadTurnRoutes(ctx context.Context, conversationID seam.OpaqueID, operationIDs []seam.OpaqueID) ([]seam.TurnRoute, error) {
	if conversationID == "" {
		return nil, fmt.Errorf("usage: exact conversation id required")
	}
	hashes := make(map[uint32]bool)
	seen := make(map[seam.OpaqueID]bool)
	for _, id := range operationIDs {
		if id != "" {
			seen[id] = true
			hashes[idHash(id)] = true
		}
		if len(seen) == seam.MaxTurnRouteOperations {
			break
		}
	}
	if len(seen) == 0 {
		return []seam.TurnRoute{}, nil
	}
	refs := s.attempts.selectRefs(func(k segment, r location) bool {
		return k.conversation == conversationID && hashes[r.operation]
	}, func(st *attemptState) bool {
		a := st.view.Attribution
		return a.ConversationID == conversationID && seen[a.OperationID]
	})
	states, _, err := s.attempts.readBatch(ctx, refs)
	if err != nil {
		return nil, err
	}
	// Oldest first within an operation, operations in id order.
	sort.Slice(states, func(i, j int) bool {
		a, b := states[i].view.Attribution, states[j].view.Attribution
		if a.OperationID != b.OperationID {
			return a.OperationID < b.OperationID
		}
		if !a.AdmittedAt.Equal(b.AdmittedAt) {
			return a.AdmittedAt.Before(b.AdmittedAt)
		}
		return a.AttemptID < b.AttemptID
	})
	byOperation := map[string]*seam.TurnRoute{}
	order := []string{}
	for _, st := range states {
		attribution := st.view.Attribution
		if attribution.ConversationID != conversationID || !seen[attribution.OperationID] {
			continue
		}
		operation := string(attribution.OperationID)
		account := string(attribution.SelectedBinding.AccountID)
		turn := byOperation[operation]
		if turn == nil {
			turn = &seam.TurnRoute{OperationID: attribution.OperationID, AccountID: account}
			byOperation[operation] = turn
			order = append(order, operation)
		}
		if turn.AccountID != account {
			turn.AccountsChanged = true
		}
		turn.Attempts++
		binding := attribution.SelectedBinding
		turn.AccountID, turn.AccountLabel = account, attribution.Metadata.AccountLabel
		turn.BillingLaneID, turn.IntendedClass = attribution.Metadata.BillingLaneID, attribution.Metadata.IntendedClass
		turn.ModelBindingID, turn.VendorModelID = string(binding.ModelBindingID), binding.VendorModelID
		turn.RouteTypeID, turn.ExecutionMode = string(binding.RouteTypeID), binding.ExecutionMode
		turn.Allowance = nil
		if observation := st.view.LastObservation; observation != nil {
			turn.Allowance = observation.Allowance
		}
	}
	out := make([]seam.TurnRoute, 0, len(order))
	for _, operation := range order {
		out = append(out, *byOperation[operation])
	}
	return out, nil
}

var _ seam.TurnRouteReader = (*Store)(nil)
