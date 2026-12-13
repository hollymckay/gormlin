package routing

import (
	"context"
	"fmt"
)

// Decider is the local decision model. Status says whether it can decide now
// (Ollama reachable and new enough, the pinned model present) and how the
// operator's download is going; Decide asks it for one message's level.
// StartPull is the operator's Download action: Gormlin never pulls on its own.
type Decider interface {
	Status(ctx context.Context) DeciderStatus
	Decide(ctx context.Context, state DecisionState) (Verdict, error)
	StartPull(ctx context.Context) DeciderStatus
}

// Causes a decider can report, in DeciderStatus.Cause and DecideError.Cause.
const (
	DeciderConfigFailed  = "decider_configuration_unreadable"
	DeciderOriginRefused = "decider_endpoint_refused"
	DeciderUnconfigured  = "decider_unconfigured"
	DeciderUnreachable   = "decider_unreachable"
	DeciderNotLocal      = "decider_ollama_not_local"
	DeciderTooOld        = "decider_ollama_too_old"
	DeciderModelAbsent   = "decider_model_absent"
	DeciderDigestOther   = "decider_digest_mismatch"
	DeciderStatusFailed  = "decider_status_unreadable"
	DeciderTimeout       = "decider_timeout"
	DeciderHTTPStatus    = "decider_http_status"
	DeciderBadReply      = "decider_bad_reply"
	DeciderRequestFailed = "decider_request_failed"
)

// DecideError is a decision that did not happen, with its typed cause and the
// operator sentence. It never carries message text.
type DecideError struct{ Cause, Message string }

func (e *DecideError) Error() string { return e.Cause + ": " + e.Message }

// DeciderStatus is the decider as the Chat menu and a send see it.
type DeciderStatus struct {
	Ready bool `json:"ready"`
	// Cause and Message say exactly why it cannot decide (empty when Ready).
	Cause   string `json:"cause,omitempty"`
	Message string `json:"message,omitempty"`
	// Model, Digest and DownloadBytes are the pinned decision model.
	Model         string `json:"model"`
	Digest        string `json:"digest"`
	DownloadBytes int64  `json:"download_bytes"`
	// DigestSource is "build" (the pin compiled in) or "launch_flag_test_only".
	DigestSource string `json:"digest_source"`
	OllamaURL    string `json:"ollama_url"`
	// OllamaVersion is what /api/version reported; FoundDigest is the digest
	// Ollama holds for Model when it is not the pinned one.
	OllamaVersion string `json:"ollama_version,omitempty"`
	FoundDigest   string `json:"found_digest,omitempty"`
	// CanDownload is true when the operator's Download action can fix Cause.
	CanDownload bool `json:"can_download"`
	// KeepAlive is the Ollama keep_alive Gormlin sends for the model, from the
	// operator's Auto router keep-alive setting ("30m": unload after 30 idle
	// minutes, "-1m": keep loaded, "0": unload after each decision);
	// ResidentBytes is what Ollama holds for it right now (/api/ps size), 0 while
	// it is not loaded.
	KeepAlive     string `json:"keep_alive"`
	ResidentBytes int64  `json:"resident_bytes,omitempty"`
	// Processor is what Ollama declared about where it runs the decision model
	// (ProcessorGPU, ProcessorCPU or ProcessorUnknown) and SelectionWhy says,
	// with the evidence, why Model is the active decision model.
	Processor    string       `json:"processor"`
	SelectionWhy string       `json:"selection_why"`
	Pull         *DeciderPull `json:"pull,omitempty"`
}

// DeciderPull is the latest operator-started download of the decision model.
type DeciderPull struct {
	ConfigRevision uint64 `json:"config_revision"`
	OllamaURL      string `json:"ollama_url"`
	PullID         string `json:"pull_id"`
	// Model is the decision model being downloaded.
	Model string `json:"model"`
	// State is "running", "success" or "failed".
	State string `json:"state"`
	// Status is Ollama's latest progress line ("pulling manifest", ...).
	Status         string `json:"status,omitempty"`
	CompletedBytes int64  `json:"completed_bytes,omitempty"`
	TotalBytes     int64  `json:"total_bytes,omitempty"`
	Cause          string `json:"cause,omitempty"`
}

// Pull states.
const (
	PullRunning = "running"
	PullSuccess = "success"
	PullFailed  = "failed"
)

// DecisionState is what the decision model reads for one message: its text,
// bounded, plus attachment names and counts. Text never reaches a log.
type DecisionState struct {
	Text string
	// Bytes is len(Text); Capped is true when the message or the attachment
	// note was cut to fit StateLimitBytes; Cut is CutWhole or CutHeadTail
	// (the message text was its start and its end).
	Bytes  int
	Capped bool
	Cut    string
	// Counts for the receipt (names are in Text, never logged).
	ImageCount, AttachmentCount int
	Continuation                bool
}

// Verdict is one decision: the work probability and level probabilities the
// model returned, the level they decide and which part of the rule decided
// it, and the calls' facts.
type Verdict struct {
	Endpoint       string
	ConfigRevision uint64
	Level          int
	// Gate is GateWorkBelowHalf or GateScore (LevelFor).
	Gate string
	// WorkP is p(the message asks for work). P is p(level 0) .. p(level 3);
	// Score is the model's probability-weighted level and Confidence its own
	// confidence figure.
	WorkP      float64
	P          [Levels]float64
	Score      float64
	Confidence float64
	// EffortP is p(each of EffortLevels) and Effort its argmax (EffortOf).
	EffortP [len(EffortLevels)]float64
	Effort  string
	// LatencyMS is the whole decision (all requests, in parallel);
	// WorkLatencyMS, TierLatencyMS and EffortLatencyMS are each request's own.
	LatencyMS       int64
	WorkLatencyMS   int64
	TierLatencyMS   int64
	EffortLatencyMS int64
	TimeoutMS       int64
	ModelLoaded     bool
	Model           string
	Digest          string
	// Processor and SelectionWhy are why this model was the active one (DeciderStatus).
	Processor    string
	SelectionWhy string
}

// DecisionRule names LevelFor in receipts; Gate says which part decided.
const DecisionRule = "work_gate_then_argmax"

// Which part of the rule decided the level, in Verdict.Gate and receipts.
const (
	GateWorkBelowHalf = "work_below_half"
	GateScore         = "score"
)

// LevelFor is the one decision rule: a message that does not ask for work
// (work probability below WorkGate) is level 0; otherwise the level is the
// score's argmax.
func LevelFor(workP float64, p [Levels]float64) (int, string) {
	if workP < WorkGate {
		return 0, GateWorkBelowHalf
	}
	return ScoreLevel(p), GateScore
}

// EffortOf is the one effort rule: the effort with the highest probability
// (an exact tie goes to the lower effort). It does not read the level.
func EffortOf(p [len(EffortLevels)]float64) string {
	best := 0
	for i := 1; i < len(p); i++ {
		if p[i] > p[best] {
			best = i
		}
	}
	return EffortLevels[best]
}

// ChatEffortFloorRule names ChatEffort in receipts.
const ChatEffortFloorRule = "chat_level0_min_medium"

// ChatEffort is the judged effort a chat message runs with: a message decided
// at level 0 never runs below medium (project lead, 2026-11-09 20:23: Haiku at low
// never used the persona; at medium or higher it did). Cost: level-0 remarks
// run at medium. DAG tasks keep the judged effort.
func ChatEffort(level int, judged string) string {
	if level == 0 && judged == EffortLevels[0] {
		return EffortLevels[1]
	}
	return judged
}

// ScoreLevel is the score question's level: the one with the highest
// probability (an exact tie, which the model's float output makes vanishingly
// rare, goes to the lower level).
func ScoreLevel(p [Levels]float64) int {
	best := 0
	for level := 1; level < Levels; level++ {
		if p[level] > p[best] {
			best = level
		}
	}
	return best
}

// decideFailure turns any decider error into the typed refusal a send shows.
func decideFailure(err error) *DecideError {
	if typed, ok := err.(*DecideError); ok {
		return typed
	}
	return &DecideError{Cause: DeciderRequestFailed, Message: fmt.Sprintf("The decision model could not decide (%v).", err)}
}
