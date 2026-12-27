package dag

import (
	"bytes"
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"reflect"
	"sort"
	"strings"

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

// paramFieldNames are the argument names the params struct answers to, read
// from a zero value (every field is emitted because none is omitempty), so a
// field added to params cannot be forgotten here and logged as an unknown name.
var paramFieldNames = func() map[string]bool {
	raw, _ := json.Marshal(params{})
	var fields map[string]json.RawMessage
	_ = json.Unmarshal(raw, &fields)
	names := make(map[string]bool, len(fields))
	for name := range fields {
		names[name] = true
	}
	return names
}()

// decode reads the arguments. Outside spec_submit it is deliberately loose: a
// name in any letter case answers to the field it spells, and a field the
// action does not use is dropped by the decoder and logged. What stays refused
// is a missing required field, a value of the wrong type, and one field given
// twice with different values. spec_submit alone keeps an exact shape, because
// a misspelled depends_on there would silently change the run.
func decode(raw []byte) (params, error) {
	var p params
	if len(raw) > 1<<20 {
		return p, errors.New("Jobs system arguments exceed 1 MiB")
	}
	var fields map[string]json.RawMessage
	if err := json.Unmarshal(raw, &fields); err != nil || fields == nil {
		return p, errors.New("Jobs system arguments must be an object")
	}
	action, err := decodeAction(fields)
	if err != nil {
		return p, err
	}
	decodeRaw := raw
	if action != "spec_submit" {
		decodeRaw, err = foldFieldCase(fields, action)
		if err != nil {
			return p, err
		}
	}
	d := json.NewDecoder(bytes.NewReader(decodeRaw))
	if action == "spec_submit" {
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
			return p, errors.New("Jobs merge_conflict_resolve requires into_commit, predecessor_tip and resolution_commit")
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

// decodeAction reads the action, accepting its key in any letter case.
func decodeAction(fields map[string]json.RawMessage) (string, error) {
	rawAction, present := fields["action"]
	if !present {
		for field, value := range fields {
			if strings.EqualFold(field, "action") {
				rawAction, present = value, true
				break
			}
		}
	}
	if !present {
		return "", errors.New("Jobs system action is required; must be " + actionList)
	}
	var action string
	if err := json.Unmarshal(rawAction, &action); err != nil {
		return "", errors.New("invalid Jobs system arguments: action must be a string; must be " + actionList)
	}
	return action, nil
}

// foldFieldCase spells every key the way the params field it names is spelled,
// so a caller's letter case never decides the outcome. Two spellings of one
// field are accepted when they carry the same value and refused when they
// disagree. A name no params field answers to is left in place for the decoder
// to drop, and logged here so a misspelling still leaves a trail.
func foldFieldCase(fields map[string]json.RawMessage, action string) ([]byte, error) {
	folded := make(map[string]json.RawMessage, len(fields))
	spelled := make(map[string]string, len(fields))
	var ignored []string
	for field, value := range fields {
		name := strings.ToLower(field)
		if seen, present := folded[name]; present {
			if !sameJSONValue(seen, value) {
				return nil, errors.New(`Jobs system fields "` + spelled[name] + `" and "` + field + `" both name ` + name + ` with different values`)
			}
			continue
		}
		folded[name] = value
		spelled[name] = field
		if !paramFieldNames[name] {
			ignored = append(ignored, field)
		}
	}
	if len(ignored) > 0 {
		sort.Strings(ignored)
		slog.Debug("DAG tool ignored unused arguments", "module", "dag", "action", action,
			"ignored_fields", ignored, "cause", "no_params_field_answers_to_that_name", "receipt", true)
	}
	return json.Marshal(folded)
}

// sameJSONValue reports whether two argument values are the same JSON value,
// so one field given twice in different letter case and with one value is
// accepted rather than read as a conflict.
func sameJSONValue(a, b json.RawMessage) bool {
	var av, bv any
	if json.Unmarshal(a, &av) != nil || json.Unmarshal(b, &bv) != nil {
		return false
	}
	return reflect.DeepEqual(av, bv)
}
