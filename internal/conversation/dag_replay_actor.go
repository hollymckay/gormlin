package conversation

import (
	"context"

	"github.com/jeffpierce/gormlin/internal/seam"
)

// ValidateDAGReplayActor says the tool caller names its operation. The host
// hands every tool call its actor; it is not checked against the operation.
func (s *Store) ValidateDAGReplayActor(_ context.Context, actor seam.LiveControlActor, _ seam.SurfaceEndpoint) error {
	if actor.Endpoint != nil || actor.DAG != nil || actor.OperationID == "" || actor.ToolCallID == "" {
		return admissionProtocol("dag_replay_actor", "The accepted DAG tool caller is unavailable.")
	}
	return nil
}
