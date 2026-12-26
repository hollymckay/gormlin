package dag_test

import (
	"context"

	"github.com/jeffpierce/gormlin/internal/seam"
)

type noStandingAgents struct{}

func (noStandingAgents) ReadStandingAgent(context.Context, seam.OpaqueID) (*seam.StandingAgentDefinition, error) {
	return nil, nil
}
func (noStandingAgents) ListStandingAgents(context.Context) ([]seam.StandingAgentDefinition, []seam.StandingAgentRefusal, error) {
	return nil, nil, nil
}
