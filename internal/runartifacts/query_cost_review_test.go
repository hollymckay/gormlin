package runartifacts

import (
	"time"

	"github.com/jeffpierce/gormlin/internal/review"
)

type costProposalRow struct {
	Seq        int64           `json:"seq"`
	Principal  string          `json:"principal_id"`
	OriginKind string          `json:"origin_kind"`
	Proposal   review.Proposal `json:"proposal"`
}

type costActionRow struct {
	Task       string    `json:"task_id"`
	Command    string    `json:"command_id"`
	Principal  string    `json:"principal_id"`
	ProposalID string    `json:"proposal_id"`
	RunID      string    `json:"run_id"`
	Action     string    `json:"action"`
	Request    string    `json:"request"`
	State      string    `json:"state"`
	Receipt    string    `json:"receipt"`
	CreatedAt  time.Time `json:"created_at"`
	UpdatedAt  time.Time `json:"updated_at"`
}
