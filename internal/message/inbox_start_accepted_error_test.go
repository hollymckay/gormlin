package message

import (
	"github.com/jeffpierce/gormlin/internal/seam"
)

type inboxAcceptedTestReservation struct{}

func (*inboxAcceptedTestReservation) BindOperation(seam.OpaqueID) error      { return nil }
func (*inboxAcceptedTestReservation) MarkPossibleEffect(seam.OpaqueID) error { return nil }
func (*inboxAcceptedTestReservation) EffectState(seam.OpaqueID) string       { return "possible_effect" }
func (*inboxAcceptedTestReservation) Finish(bool)                            {}
