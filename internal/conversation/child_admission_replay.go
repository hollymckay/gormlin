package conversation

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"reflect"

	"github.com/jeffpierce/gormlin/internal/jobfiles"
	"github.com/jeffpierce/gormlin/internal/seam"
)

// The assignment is the command's durable owner. Its stable key makes an
// exact replay find the same job even after archival, without scanning archive.
func childAdmissionOrigin(commandID seam.OpaqueID) seam.OpaqueID {
	sum := sha256.Sum256([]byte("gormlin.child.admission.v1\x00" + string(commandID)))
	return seam.OpaqueID(hex.EncodeToString(sum[:16]))
}

func (s *Store) replayChildAdmission(ctx context.Context, producer seam.WorkProducerIdentity, origin seam.OpaqueID, command canonicalChildCommand, binding *seam.WorkBindingIntent, route *seam.RouteModelCoordinate) (seam.ChildAdmission, error) {
	st, err := s.children()
	if err != nil {
		return seam.ChildAdmission{}, err
	}
	// Assignments written before the stable key used random origin IDs.
	// Match active legacy commands, then verify the exact retained envelope.
	var known seam.OpaqueID
	st.mu.Lock()
	for id, rec := range st.origins {
		if rec.Admission.CommandID != command.CommandID {
			continue
		}
		if known != "" {
			st.mu.Unlock()
			return seam.ChildAdmission{}, admissionConflict("child_command_ambiguous", "More than one child owns this command.")
		}
		known = id
	}
	st.mu.Unlock()
	if known != "" {
		origin = known
	}
	if s.childCreationOriginPending(origin) {
		return seam.ChildAdmission{}, admissionConflict("child_admission_unsettled", "The original child admission is still settling.")
	}
	job, _, err := s.homes.Jobs.ReadRetained(string(origin))
	if jobfiles.IsMissing(err) && known == "" {
		return seam.ChildAdmission{}, nil
	}
	if err != nil {
		return seam.ChildAdmission{}, fmt.Errorf("read retained child admission: %w", err)
	}
	var record childOriginRecord
	if job.Kind != childJobKind || json.Unmarshal(job.Body, &record) != nil {
		return seam.ChildAdmission{}, admissionConflict("child_command_identity", "The original child assignment cannot be read.")
	}
	matchesDelivery := binding == nil && route == nil
	if record.Delivery != nil {
		matchesDelivery = reflect.DeepEqual(record.Delivery.ParentBinding, binding) && seam.EqualRouteModelCoordinates(record.Delivery.ParentRouteModel, route)
	}
	if record.Admission.Producer != producer || !childCommandsMatch(record.Command, record.InputKept, command, nil) || !matchesDelivery {
		return seam.ChildAdmission{}, admissionConflict("child_command_changed", "The child command already belongs to another request or producer.")
	}
	childLog(s).InfoContext(ctx, "conversation.child.admission_replayed", "module", "conversation",
		"command_id", command.CommandID, "work_origin_id", record.Admission.WorkOriginID, "operation_id", record.Admission.OperationID,
		"cause", "exact child command retained", "effect", "return the original admission without creating or enrolling work")
	return record.Admission, nil
}
