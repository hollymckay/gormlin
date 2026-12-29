package conversation

import (
	"encoding/json"
	"fmt"

	"github.com/jeffpierce/gormlin/internal/seam"
)

// sameChildResultIdentity reports whether two observations are the same
// captured result of the same child: the identity a durable write or a replay
// must match before it replaces anything.
func sameChildResultIdentity(a, b seam.ChildResultObservation) bool {
	return a.ResultID == b.ResultID &&
		a.ReceiptID == b.ReceiptID &&
		a.ChildWorkOriginID == b.ChildWorkOriginID &&
		a.ResultSequence == b.ResultSequence &&
		a.Child == b.Child &&
		a.Source == b.Source &&
		a.Producer == b.Producer
}

// sameRun reports whether two observations describe the same run of the same
// child, which is what a slimming decision is made about. It compares the
// captured identity including Child and the source operation, kind and
// receipt, plus the final assistant report by value (its fields are not
// comparable as a struct).
func sameRun(a, b seam.ChildResultObservation) bool {
	return sameChildResultIdentity(a, b) && sameAssistantReport(a.FinalAssistantReport, b.FinalAssistantReport)
}

// sameAssistantReport compares two assistant report references by value.
func sameAssistantReport(a, b *seam.AssistantReportReference) bool {
	if a == nil || b == nil {
		return a == nil && b == nil
	}
	if a.Kind != b.Kind || (a.WorkingTurnSequence == nil) != (b.WorkingTurnSequence == nil) {
		return false
	}
	if a.WorkingTurnSequence != nil && *a.WorkingTurnSequence != *b.WorkingTurnSequence {
		return false
	}
	if len(a.ProviderItemIDs) != len(b.ProviderItemIDs) {
		return false
	}
	for i, id := range a.ProviderItemIDs {
		if b.ProviderItemIDs[i] != id {
			return false
		}
	}
	return true
}

// A result header is captured under st.mu. Read the corresponding retained
// assignment only when the caller needs the actual answer, after unlocking.
type childResultSnapshot struct{ obs seam.ChildResultObservation }

func (v childResultSnapshot) full(s *Store) (seam.ChildResultObservation, error) {
	rec, err := s.readChildRecord(v.obs.ChildWorkOriginID)
	if err != nil {
		return seam.ChildResultObservation{}, err
	}
	for _, row := range rec.Results {
		if sameChildResultIdentity(row, v.obs) {
			if v.obs.CloseoutRolloverCommandID != "" {
				row.CloseoutRolloverCommandID = v.obs.CloseoutRolloverCommandID
			}
			return row, nil
		}
	}
	return seam.ChildResultObservation{}, admissionProtocol("child_result_earlier_missing", "The result is no longer in its job; it was not substituted.")
}

func (s *Store) readChildRecord(origin seam.OpaqueID) (childOriginRecord, error) {
	job, _, err := s.homes.Jobs.ReadRetained(string(origin))
	if err != nil {
		return childOriginRecord{}, err
	}
	var rec childOriginRecord
	if err = json.Unmarshal(job.Body, &rec); err != nil {
		return rec, fmt.Errorf("conversation: decoding child job %s: %w", origin, err)
	}
	rec.collapseResultRows()
	return rec, nil
}
