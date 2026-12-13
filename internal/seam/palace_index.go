package seam

import "context"

// PalaceIndexService owns explicit native index maintenance. A run's captured
// profile and memory revisions survive interruption; status never exports bodies.
type PalaceIndexService interface {
	StartIndex(context.Context, PalaceIndexStart) (PalaceIndexRun, error)
	ReadIndex(context.Context, PalaceIndexQuery) (PalaceIndexStatus, error)
	ControlIndex(context.Context, PalaceIndexControl) (PalaceIndexRun, error)
	EstimateIndex(context.Context, PalaceIndexEstimateQuery) (PalaceIndexEstimate, error)
}

// PalaceIndexEstimateQuery asks what StartIndex with the same database,
// archive and mode would embed now, and what it would cost and take.
type PalaceIndexEstimateQuery struct {
	Database string          `json:"database"`
	Archive  PalaceArchive   `json:"archive"`
	Mode     PalaceIndexMode `json:"mode"`
}

// PalaceIndexEstimate is that answer. Records is the count StartIndex would
// select now, by the same selection. InputBytes is the UTF-8 length of their
// embedding inputs (subject, newline, content). EstimatedTokens is
// ceil(InputBytes / BytesPerToken). Cost is the price of EstimatedTokens at
// the hosted account's rate: nil for a local embedder (CostCause "local") or
// when no rate applies (CostCause names why). EstimatedSeconds is Records
// times the per-record rate of the newest completed run of the same model in
// this database (TimeBasis "prior_run"), else EstimatedTokens times the
// ledger's measured seconds per token (TimeBasis "request_rate", which counts
// embedding requests only and not saving), else 0 (TimeBasis "none").
type PalaceIndexEstimate struct {
	Database         string          `json:"database"`
	Archive          PalaceArchive   `json:"archive"`
	Mode             PalaceIndexMode `json:"mode"`
	Model            string          `json:"model"`
	Hosted           bool            `json:"hosted"`
	Records          int             `json:"records"`
	InputBytes       int64           `json:"input_bytes"`
	BytesPerToken    float64         `json:"bytes_per_token"`
	EstimatedTokens  int64           `json:"estimated_tokens"`
	Cost             *string         `json:"cost"`
	Currency         *string         `json:"currency"`
	CostCause        string          `json:"cost_cause,omitempty"`
	EstimatedSeconds int64           `json:"estimated_seconds"`
	TimeBasis        string          `json:"time_basis"`
	TimeSamples      int             `json:"time_samples"`
}

type PalaceIndexStart struct {
	CommandID string          `json:"command_id"`
	Database  string          `json:"database"`
	Archive   PalaceArchive   `json:"archive"`
	Mode      PalaceIndexMode `json:"mode"`
}

type PalaceIndexQuery struct {
	Database    string `json:"database"`
	RunID       string `json:"run_id,omitempty"`
	IssueOffset int    `json:"issue_offset,omitempty"`
}

// PalaceIndexControl stops or resumes a run at once. RunID names the run; empty
// means the database's current run (the preparing one, else the newest by run
// sequence). Stopping a run that is not live, or resuming one already live,
// returns its state unchanged.
type PalaceIndexControl struct {
	CommandID string            `json:"command_id"`
	Database  string            `json:"database"`
	RunID     string            `json:"run_id,omitempty"`
	Action    PalaceIndexAction `json:"action"`
}

type PalaceIndexIssue struct {
	MemoryID int64  `json:"memory_id"`
	State    string `json:"state"`
	Code     string `json:"code"`
	Message  string `json:"message"`
}

type PalaceIndexRun struct {
	RunID           string                 `json:"run_id"`
	Database        string                 `json:"database"`
	Revision        uint64                 `json:"revision"`
	Attempt         int                    `json:"attempt"`
	State           PalaceIndexState       `json:"state"`
	Mode            PalaceIndexMode        `json:"mode"`
	Archive         PalaceArchive          `json:"archive"`
	Profile         PalaceEmbeddingProfile `json:"profile"`
	CreatedAt       string                 `json:"created_at"`
	UpdatedAt       string                 `json:"updated_at"`
	Total           int                    `json:"total"`
	Pending         int                    `json:"pending"`
	Succeeded       int                    `json:"succeeded"`
	Failed          int                    `json:"failed"`
	Stale           int                    `json:"stale"`
	Deleted         int                    `json:"deleted"`
	Preparing       bool                   `json:"preparing,omitempty"`
	CurrentMemoryID int64                  `json:"current_memory_id,omitempty"`
	LastError       string                 `json:"last_error,omitempty"`
	IssueTotal      int                    `json:"issue_total"`
	IssueOffset     int                    `json:"issue_offset"`
	Issues          []PalaceIndexIssue     `json:"issues"`
}

type PalaceIndexStatus struct {
	Database string          `json:"database"`
	Run      *PalaceIndexRun `json:"run"`
}
