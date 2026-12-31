package conversation

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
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

func (s *Store) replayChildAdmission(ctx context.Context, origin seam.OpaqueID, command canonicalChildCommand, binding *seam.WorkBindingIntent, route *seam.RouteModelCoordinate) (seam.ChildAdmission, error) {
	st, err := s.children()
	if err != nil {
		return seam.ChildAdmission{}, err
	}
	// The stable key wins, including archived jobs. For pre-key assignments
	// use the first admission of the command in a deterministic order.
	if s.childCreationOriginPending(origin) {
		return seam.ChildAdmission{}, admissionConflict("child_admission_unsettled", "The original child admission is still settling.")
	}
	job, _, err := s.homes.Jobs.ReadRetained(string(origin))
	if jobfiles.IsMissing(err) {
		var first seam.ChildAdmission
		records, readErr := s.historicalChildren("legacy_command", command.CommandID)
		if readErr != nil {
			return first, readErr
		}
		st.mu.Lock()
		for _, rec := range st.origins {
			records = append(records, rec)
		}
		st.mu.Unlock()
		for _, rec := range records {
			id := rec.Admission.WorkOriginID
			a := rec.Admission
			if a.CommandID == command.CommandID && (first.WorkOriginID == "" || a.CreatedAt.Before(first.CreatedAt) ||
				a.CreatedAt.Equal(first.CreatedAt) && id < first.WorkOriginID) {
				first = a
			}
		}
		if first.WorkOriginID == "" {
			return seam.ChildAdmission{}, nil
		}
		origin = first.WorkOriginID
		if s.childCreationOriginPending(origin) {
			return seam.ChildAdmission{}, admissionConflict("child_admission_unsettled", "The original child admission is still settling.")
		}
		job, _, err = s.homes.Jobs.ReadRetained(string(origin))
	}
	if err != nil {
		return seam.ChildAdmission{}, fmt.Errorf("read retained child admission %s: %w", origin, err)
	}
	if job.Kind != childJobKind {
		return seam.ChildAdmission{}, admissionConflict("child_command_identity", "The command belongs to another kind of job.")
	}
	record, err := decodeChildAssignment(job)
	if err != nil {
		return seam.ChildAdmission{}, fmt.Errorf("read retained child admission %s: %w", origin, err)
	}
	matchesDelivery := binding == nil && route == nil
	if record.Delivery != nil {
		matchesDelivery = reflect.DeepEqual(record.Delivery.ParentBinding, binding) && seam.EqualRouteModelCoordinates(record.Delivery.ParentRouteModel, route)
	}
	if !childCommandsMatch(record.Command, record.InputKept, command, nil) || !matchesDelivery {
		return seam.ChildAdmission{}, admissionConflict("child_command_changed", "The child command already belongs to another request.")
	}
	childLog(s).InfoContext(ctx, "conversation.child.admission_replayed", "module", "conversation",
		"command_id", command.CommandID, "work_origin_id", record.Admission.WorkOriginID, "operation_id", record.Admission.OperationID,
		"cause", "exact child command retained", "effect", "return the original admission without creating or enrolling work")
	return record.Admission, nil
}
