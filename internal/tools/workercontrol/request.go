package workercontrol

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"unicode/utf8"

	"github.com/jeffpierce/gormlin/internal/seam"
	"github.com/jeffpierce/gormlin/internal/tools"
)

type request struct {
	Action         string        `json:"action"`
	OperationID    seam.OpaqueID `json:"operation_id"`
	UsageAttemptID seam.OpaqueID `json:"usage_attempt_id"`
	JobID          seam.OpaqueID `json:"job_id"`
	WaiterID       seam.OpaqueID `json:"waiter_id"`
	Text           string        `json:"text"`
	CommandID      seam.OpaqueID `json:"command_id"`
	Limit          *int          `json:"limit"`
}

// decode matches field names without regard to letter case and ignores every
// field the action does not use.
func decode(raw []byte) (request, error) {
	var p request
	if len(raw) > 1<<20 || !utf8.Valid(raw) {
		return p, errors.New("worker_control arguments exceed 1 MiB or contain invalid UTF-8")
	}
	if err := json.Unmarshal(raw, &p); err != nil {
		return p, errors.New("invalid worker_control arguments")
	}
	switch p.Action {
	case "query":
		if strings.TrimSpace(string(p.OperationID)) == "" {
			return p, errors.New("query requires operation_id")
		}
	case "read":
		if strings.TrimSpace(string(p.CommandID)) == "" {
			return p, errors.New("read requires command_id")
		}
	case "history":
		if strings.TrimSpace(string(p.OperationID)) == "" {
			return p, errors.New("history requires operation_id")
		}
		if p.Limit != nil && (*p.Limit < 1 || *p.Limit > seam.LiveControlMaxHistory) {
			return p, errors.New("history limit must be between 1 and 128")
		}
	case "stop", "steer", "detach":
		if strings.TrimSpace(string(p.OperationID)) == "" {
			return p, errors.New(p.Action + " requires operation_id")
		}
		if p.Action == "steer" {
			if strings.TrimSpace(p.Text) == "" || !utf8.ValidString(p.Text) {
				return p, errors.New("steer text must be nonblank UTF-8")
			}
		}
		if p.Action == "detach" {
			if strings.TrimSpace(string(p.JobID)) == "" && strings.TrimSpace(string(p.WaiterID)) == "" {
				return p, errors.New("detach requires job_id (the exec result's job_id) or waiter_id")
			}
		}
	default:
		return p, errors.New("unknown worker_control action")
	}
	return p, nil
}

func actorFrom(ctx context.Context, call tools.ToolCall) (seam.LiveControlActor, error) {
	execution := tools.ExecutionContextFrom(ctx)
	if execution.AcceptedOrigin == nil {
		return seam.LiveControlActor{}, errors.New("worker_control has no host conversation context")
	}
	origin := *execution.AcceptedOrigin
	if origin.Kind != "local-gui" && origin.Kind != "work" {
		return seam.LiveControlActor{}, errors.New("worker_control requires accepted local-gui or work origin")
	}
	principal := origin.Endpoint.PrincipalID
	if origin.Work != nil {
		work := *origin.Work
		origin.Work = &work
		principal = work.Producer.PrincipalID
	}
	// Endpoint stays nil: this is an AI actor, requiring durable accepted-operation
	// qualification by the service, not the GUI endpoint authorization branch.
	return seam.LiveControlActor{PrincipalID: principal, OperationID: execution.OperationID,
		ToolCallID: call.ID, StandingAgentID: execution.StandingAgentID,
		ConfigRevision: execution.ConfigRevision, Origin: origin}, nil
}

// commandID is fresh for every control, so two controls in one tool call, or a
// Stop after a Stop, never collide on identity.
func commandID() seam.OpaqueID { return seam.NewOpaqueID() }
