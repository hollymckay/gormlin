package conversation

import (
	"encoding/base64"
	"encoding/json"
	"strings"

	"github.com/jeffpierce/gormlin/internal/seam"
)

type workerRosterCursor struct {
	PrincipalID          seam.OpaqueID `json:"principal_id"`
	ParentConversationID seam.OpaqueID `json:"parent_conversation_id"`
	CreatedAt            string        `json:"created_at"`
	WorkOriginID         seam.OpaqueID `json:"work_origin_id"`
	// WalkID names the walk this cursor continues (worker_roster_walk.go): its pages share one inventory.
	WalkID string `json:"walk_id,omitempty"`
}

func parseWorkerRosterCursor(raw string, principal, parent seam.OpaqueID) (workerRosterCursor, error) {
	var cursor workerRosterCursor
	if raw == "" {
		return cursor, nil
	}
	if len(raw) > 2048 {
		return cursor, admissionProtocol("worker_roster_cursor", "The worker roster cursor is invalid.")
	}
	if !strings.HasPrefix(raw, "scope2:") {
		return workerRosterCursor{}, admissionProtocol("worker_roster_cursor_scope", "This saved worker cursor cannot verify its principal. Refresh the worker list before loading more.")
	}
	body, err := base64.RawURLEncoding.DecodeString(strings.TrimPrefix(raw, "scope2:"))
	if err != nil || json.Unmarshal(body, &cursor) != nil || cursor.CreatedAt == "" || !boundedIdentity(string(cursor.WorkOriginID), 512) {
		return workerRosterCursor{}, admissionProtocol("worker_roster_cursor_scope", "This worker cursor belongs to a different principal or conversation. Refresh the worker list before loading more.")
	}
	return cursor, nil
}

func makeWorkerRosterCursor(cursor workerRosterCursor) (string, error) {
	body, err := json.Marshal(cursor)
	if err != nil {
		return "", err
	}
	return "scope2:" + base64.RawURLEncoding.EncodeToString(body), nil
}
