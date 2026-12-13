package conversation

import (
	"testing"
	"time"

	"github.com/jeffpierce/gormlin/internal/seam"
)

func replayDecisionFixture(t *testing.T) (*Store, *TranscriptFiles, seam.WorkProducerIdentity, seam.WorkAdmissionDecision) {
	t.Helper()
	s, files, cmd, accepted, origin := workReplayFixture(t)
	accepted.State = seam.AcceptanceRejected
	accepted.Error = &seam.TypedError{Code: seam.CodeConfigInvalid, Message: "synthetic refusal"}
	d := seam.WorkAdmissionDecision{SchemaVersion: seam.WorkAdmissionDecisionSchema, DecisionID: "decision", ReceiptID: "decision-receipt",
		WorkOriginID: cmd.WorkOriginID, Command: cmd, Observation: accepted, Outcome: seam.OutcomeFailed, CreatedAt: time.Now().UTC()}
	return s, files, origin.Work.Producer, d
}
