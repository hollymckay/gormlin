package dag

import (
	"encoding/json"
	"fmt"
	"unicode/utf8"

	"github.com/jeffpierce/gormlin/internal/seam"
)

func validateCreate(cmd seam.DAGCreateCommand) error {
	if cmd.Agent != nil && !validAgentSubmission(cmd.Agent) {
		return invalid("agent_caller", "The Jobs system submission caller is incomplete.")
	}
	if cmd.ParentRouteModel != nil && !validDAGRouteChoice(cmd.ParentRouteModel) {
		return invalid("parent_route_model", "DAG parent route-model choice is incomplete")
	}
	if cmd.ParentRouteModel != nil && cmd.ParentBindingID != "" {
		return invalid("parent_selection_ambiguous", "Choose either a legacy parent binding or a route-model coordinate.")
	}
	if !boundedDAGText(string(cmd.CommandID), 512) || cmd.CommandID == "" ||
		(cmd.Agent == nil && !boundedDAGText(string(cmd.AttachmentID), 512)) ||
		!boundedDAGText(string(cmd.ConversationID), 512) || cmd.ConversationID == "" ||
		!boundedDAGText(string(cmd.ExpectedHeadID), 512) || cmd.ExpectedHeadID == "" ||
		(cmd.ParentRouteModel == nil && (!boundedDAGText(string(cmd.ParentBindingID), 512) || cmd.ParentBindingID == "")) ||
		cmd.ExpectedGeneration < 0 || cmd.ExpectedConfigRevision > uint64(^uint64(0)>>1) {
		return invalid("identity", "DAG command and endpoint identities are incomplete")
	}
	if !utf8.ValidString(cmd.Definition.Title) {
		return invalid("title_bound", "DAG title exceeds its bound")
	}
	// A run has as many tasks as its work needs; only an empty run is refused.
	if len(cmd.Definition.Tasks) < 1 {
		return invalid("task_bound", "A run needs at least one task")
	}
	seen := map[string]bool{}
	for _, t := range cmd.Definition.Tasks {
		if t.RouteModel != nil && !validDAGRouteChoice(t.RouteModel) {
			return invalid("task_route_model", "DAG task route-model choice is incomplete")
		}
		if t.RouteModel != nil && t.ModelBindingID != "" {
			return invalid("task_selection_ambiguous", "Choose either a legacy task binding or a route-model coordinate.")
		}
		if t.Key == "" || len(t.Key) > 64 || !boundedDAGText(t.Key, 64) || seen[t.Key] {
			return invalid("task_key", "DAG task keys must be unique and bounded")
		}
		seen[t.Key] = true
		// An over-long title is cut at create (create.go), not refused.
		if !utf8.ValidString(t.Title) || t.StandingAgentID == "" || !boundedDAGText(string(t.StandingAgentID), 512) || ((t.RouteModel == nil) == (t.ModelBindingID == "")) || (t.ModelBindingID != "" && !boundedDAGText(string(t.ModelBindingID), 512)) || t.Instructions == "" || !utf8.ValidString(t.Instructions) {
			return invalid("task_spec", fmt.Sprintf("DAG task %q metadata is incomplete", t.Key))
		}
		if len(t.Instructions) > 64<<10 {
			return invalid("task_instructions_bound", fmt.Sprintf("DAG task %q instructions are %d bytes; the limit is %d.", t.Key, len(t.Instructions), 64<<10))
		}
		if t.Effort != "" && !seam.ValidReasoningEffort(t.Effort) {
			return invalid("task_effort", "DAG task effort is not a valid native effort token")
		}
		local := map[string]bool{}
		for _, d := range t.DependsOn {
			if !boundedDAGText(d, 64) || d == t.Key || local[d] {
				return invalid("edge_shape", "DAG self or duplicate edge")
			}
			local[d] = true
		}
	}
	for _, t := range cmd.Definition.Tasks {
		for _, d := range t.DependsOn {
			if !seen[d] {
				return invalid("missing_dependency", "DAG dependency names an unknown task")
			}
		}
	}
	reviewed := map[string]bool{}
	for _, t := range cmd.Definition.Tasks {
		if t.Reviews == "" {
			continue
		}
		if t.Reviews == t.Key || !seen[t.Reviews] || !containsKey(t.DependsOn, t.Reviews) || reviewed[t.Reviews] {
			return invalid("reviews_shape", "A reviewer task must name one other task in the job it also depends_on, and each task has at most one reviewer.")
		}
		reviewed[t.Reviews] = true
	}
	if hasCycle(cmd.Definition) {
		return invalid("cycle", "DAG dependency graph contains a cycle")
	}
	b, err := json.Marshal(cmd)
	if err != nil || len(b) > 1<<20 {
		return invalid("command_bound", "DAG command exceeds its bound")
	}
	return nil
}
func containsKey(keys []string, key string) bool {
	for _, k := range keys {
		if k == key {
			return true
		}
	}
	return false
}

func boundedDAGText(value string, limit int) bool {
	return value != "" && utf8.ValidString(value) && len(value) <= limit
}

func truncateDAGTitle(title string, limit int) string {
	runes := []rune(title)
	if len(runes) <= limit {
		return title
	}
	if limit <= 1 {
		return "…"
	}
	return string(runes[:limit-1]) + "…"
}

func hasCycle(d seam.DAGDefinition) bool {
	adj := map[string][]string{}
	for _, t := range d.Tasks {
		adj[t.Key] = t.DependsOn
	}
	seen := map[string]int{}
	var f func(string) bool
	f = func(k string) bool {
		if seen[k] == 1 {
			return true
		}
		if seen[k] == 2 {
			return false
		}
		seen[k] = 1
		for _, p := range adj[k] {
			if f(p) {
				return true
			}
		}
		seen[k] = 2
		return false
	}
	for _, t := range d.Tasks {
		if f(t.Key) {
			return true
		}
	}
	return false
}
