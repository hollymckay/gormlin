package dag

import (
	"bytes"
	"encoding/json"
	"errors"
	"io"

	"github.com/jeffpierce/gormlin/internal/seam"
)

type task struct {
	Key             string                 `json:"key"`
	Title           string                 `json:"title"`
	StandingAgentID seam.OpaqueID          `json:"standing_agent_id"`
	BindingID       seam.OpaqueID          `json:"model_binding_id"`
	RouteModel      *seam.RouteModelIntent `json:"route_model"`
	Instructions    string                 `json:"instructions"`
	DependsOn       []string               `json:"depends_on"`
	Effort          string                 `json:"effort"`
	Reviews         string                 `json:"reviews"`
	MaxTurns        *int                   `json:"max_turns"`
}

type params struct {
	Action string `json:"action"`
	Title  string `json:"title"`
	Tasks  []task `json:"tasks"`
	// RouteModel is spec_submit's run default: every task without its own
	// route_model or model_binding_id uses it.
	RouteModel *seam.RouteModelIntent `json:"route_model"`
	RunID      seam.OpaqueID          `json:"run_id"`
	TaskID     seam.OpaqueID          `json:"task_id"`
	HoldID     string                 `json:"hold_id"`
	Into       string                 `json:"into_commit"`
	Tip        string                 `json:"predecessor_tip"`
	Commit     string                 `json:"resolution_commit"`
	// Old habit, tolerated and not in the schema: a control acts on the current attempt, so an expected
	// attempt id is only a hint (the host logs when it differs).
	ExpectedAttemptID seam.OpaqueID `json:"expected_attempt_id"`
	BeforeSequence    int64         `json:"before_sequence"`
	Limit             int           `json:"limit"`
	Text              string        `json:"text"`
	Decision          string        `json:"decision"`
	RetryChoice       string        `json:"retry_choice"`
	Detail            bool          `json:"detail"`
}

// actionList names every action the tool answers to.
const actionList = "spec_submit, status, cancel, retry, stop_run, accept_anyway, retry_at, cancel_task, rule_hold, log_suggested, log_verdict, merge_conflict_read, merge_conflict_refresh or merge_conflict_resolve"

// decode reads the arguments. Field names match without regard to letter case
// and a field the action does not use is ignored; spec_submit alone refuses an
// unknown field, because a misspelled depends_on there would change the run.
func decode(raw []byte) (params, error) {
	var p params
	if len(raw) > 1<<20 {
		return p, errors.New("Jobs system arguments exceed 1 MiB")
	}
	var head struct {
		Action string `json:"action"`
	}
	if err := json.Unmarshal(raw, &head); err != nil {
		return p, errors.New("Jobs system arguments must be an object with a string action; must be " + actionList)
	}
	d := json.NewDecoder(bytes.NewReader(raw))
	if head.Action == "spec_submit" {
		d.DisallowUnknownFields()
	}
	if err := d.Decode(&p); err != nil {
		return p, errors.New("invalid Jobs system arguments: " + err.Error())
	}
	if d.Decode(&struct{}{}) != io.EOF {
		return p, errors.New("trailing Jobs system arguments")
	}
	switch p.Action {
	case "status":
		// Nothing required: without run_id it lists recent runs.
	case "spec_submit":
		if p.Title == "" || len(p.Tasks) == 0 {
			return p, errors.New("Jobs system spec_submit requires title and tasks")
		}
	case "cancel", "retry", "accept_anyway", "retry_at", "cancel_task":
		if p.Action == "retry_at" && p.RetryChoice == "" {
			return p, errors.New("Jobs system retry_at requires retry_choice from the task's review_hold.retry_choices in status")
		}
		if p.RunID == "" || p.TaskID == "" {
			return p, errors.New("Jobs system task control requires run_id and task_id from status")
		}
	case "merge_conflict_read", "merge_conflict_refresh", "merge_conflict_resolve":
		if p.RunID == "" || p.TaskID == "" || p.HoldID == "" {
			return p, errors.New("Jobs merge conflict actions require run_id, task_id and hold_id from the owner notice")
		}
		if p.Action == "merge_conflict_resolve" && (p.Into == "" || p.Tip == "" || p.Commit == "") {
			return p, errors.New("merge_conflict_resolve requires into_commit, predecessor_tip and resolution_commit")
		}
	case "rule_hold":
		if p.RunID == "" || p.TaskID == "" {
			return p, errors.New("Jobs system rule_hold requires run_id and task_id from status holds; text is the answer the worker receives")
		}
	case "stop_run":
		if p.RunID == "" {
			return p, errors.New("Jobs system stop_run requires run_id")
		}
	case "log_suggested":
		if p.Text == "" {
			return p, errors.New("Jobs system " + p.Action + " requires text")
		}
	case "log_verdict":
		if p.Decision != "accept" && p.Decision != "reject" || p.Decision == "reject" && p.Text == "" {
			return p, errors.New("Jobs system log_verdict requires decision accept or reject, and text (the reasons) for a reject")
		}
	default:
		return p, errors.New("Jobs system action must be " + actionList)
	}
	return p, nil
}
