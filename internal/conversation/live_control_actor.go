package conversation

import (
	"context"

	"github.com/jeffpierce/gormlin/internal/seam"
)

// authorizeLiveControlActor is the current actor authorization witness. It
// deliberately does not qualify the target: a principal may control a
// different accepted operation than the one which supplied the actor proof.
func authorizeLiveControlActor(ctx context.Context, actor seam.LiveControlActor) error {
	if err := validateLiveControlActor(actor); err != nil {
		return err
	}
	return validateLiveControlActorRead(ctx, actor)
}

func validateLiveControlActorRead(ctx context.Context, actor seam.LiveControlActor) error {
	if err := validateLiveControlActor(actor); err != nil {
		return err
	}
	return nil
}

// readAcceptedDispatch returns the acceptance this process recorded for an
// operation in the dispatch-intent book (journal_book.go).
func readAcceptedDispatch(_ context.Context, operationID seam.OpaqueID) (seam.Accepted, seam.AcceptedOrigin, error) {
	intent, ok := dispatchIntentFor(string(operationID))
	if !ok || intent.Accepted.OperationID != operationID {
		return seam.Accepted{}, seam.AcceptedOrigin{}, admissionProtocol("live_control_operation_missing", "The accepted live-control operation is unavailable.")
	}
	accepted, origin := intent.Accepted, intent.Origin
	accepted.OperatorGrant = accepted.OperatorGrant.Clone()
	return accepted, origin, nil
}
