// Package dag exposes the Jobs system through the shared durable DAG authority.
package dag

import (
	"encoding/json"
	"fmt"

	"github.com/jeffpierce/gormlin/internal/tools"
)

const routeSchema = `{"anyOf":[{"type":"object","description":"A saved route pool by id; the host picks the pool member when the task is admitted","properties":{"pool_id":{"type":"string"}},"required":["pool_id"],"additionalProperties":false},{"type":"object","properties":{
 "account_id":{"type":"string"},"route_instance_id":{"type":"string"},"route_type_id":{"type":"string"},
 "route_generation":{"type":"integer"},"credential_reference_id":{"type":"string"},"credential_generation":{"type":"integer"},
 "configuration_revision":{"type":"integer"},"billing_lane_id":{"type":"string"},"vendor_model_id":{"type":"string"},
 "execution_mode":{"type":"string","enum":["ordinary","native_agent"]},"observation_id":{"type":"string"},"explicit_unverified":{"type":"boolean"}
 },"required":["account_id","route_instance_id","route_type_id","billing_lane_id","vendor_model_id","execution_mode"],"additionalProperties":false}]}`

func Definition() tools.ToolDefinition {
	return tools.ToolDefinition{Name: "dag", Description: "Run multi-task jobs. spec_submit takes title and tasks; each task has a unique key, title, standing_agent_id (see agents action=list), instructions and depends_on (task keys; empty for roots). " +
		"Roots run in parallel; a dependent starts after all its predecessors succeed and receives their results. " +
		"Give each worker the smallest independent change, one file when possible. Keep coupled edits together and review after integration. In Git the run starts from the workspace HEAD. Each attempt gets its own worktree. Use relative paths in briefs. Only committed changes reach dependents. " +
		"Optional per task: effort (an effort/thinking token its model supports; default from the agent and Admin) and route_model (pick one from introspect action=list_models, or pass only pool_id to use a saved route pool, which picks a member per attempt). A top-level route_model is the run default: a task without its own route_model or model_binding_id uses it, and with neither the task keeps this conversation's account and model, and the receipt names that model in inherited_model. max_turns caps the turns of one attempt, the first included; leave it out for no cap. " +
		"spec_submit returns a run receipt and the run continues in the background. " +
		"status with run_id returns a compact view per task: task_id, state, current_attempt_id, turn (and max_turns when set), outcome or cause, the reports, review_hold, and blocked (why it is waiting); detail=true returns the full snapshot. Without run_id it lists recent runs. " +
		"cancel and retry take run_id and task_id (from status) and act on the task's current attempt; stop_run takes run_id and stops the whole run. A repeat of a stop or cancel is a success (already_stopping, already_cancelling, already_terminal). cancel and stop_run act at once: the live workers are asked to stop first and the result is saved after. retry saves a request to start a new attempt after a failure, cancellation, interruption, or a child that never started. A retry_queued receipt means the host has saved the request; status shows when the next attempt starts. Cancel or stop_run can end a queued retry. Retrying a task of a stopped run reopens the run when the new attempt is reserved. A task whose attempt failed because the provider was briefly unable (overloaded, rate limited, 5xx) is not failed: status shows it pending with a waiting_to_retry cause and the next try time, and the host starts a fresh attempt on its own route and model after 30 s, 1 m, 2 m, 5 m, 10 m, then every 10 m for up to 2 h; retry queues a new attempt without waiting for the timer, and cancel and stop_run end the wait. " +
		"A task ends when its worker calls the task_complete tool with its report, not when a turn ends: after a turn that ends without it the host starts another turn in the same worker conversation. An attempt that reaches max_turns, or has three turns in a row without a successful tool call, fails with cause not_finished; its worktree, commits and conversation are kept and dependents do not start. The parent gets one result per attempt, when it ends. " +
		"A worker notes what should happen next with log_suggested; it shows in status with the task_complete report. " +
		"A task with reviews=<key>, also listing that key in depends_on, reviews that task and ends with log_verdict (decision accept or reject, text = the reasons). A reject on a route-pool task retries it one level up the pool, at most two levels; otherwise the reviewed task holds for the operator. Make tasks that need approved output depend on the reviewer. " +
		"The agent that started a run, every agent above it in the spawn chain, and Prime or an agent with full authority from its own turn may retry its tasks and rule on its holds with accept_anyway, retry_at (retry_choice from review_hold.retry_choices; rerun saves a retry_queued receipt before admission) or cancel_task, and answer a worker's task_hold with rule_hold; each takes run_id and task_id and optional text (the reason, or for rule_hold the answer the worker receives; over 4096 bytes it is cut). A worker cannot answer its own hold. Settle the holds you can and tell the operator about the rest; other callers are refused, and the operator can always rule in Board or Jobs. " +
		"In a git workspace each worker edits in its own worktree and branch, with the repository's ignored CLAUDE.md and AGENTS.md copied in. A root starts at the run base commit; a dependent starts from its predecessor's branch tip, or with several predecessors from the base merged with each of their tips in depends_on order. Only committed code carries over. " +
		"If predecessor branches conflict, the dependent holds and the owning orchestrator is notified. Only that owner or its current committed successor may use merge_conflict_read, merge_conflict_refresh, or merge_conflict_resolve, each with run_id, task_id and hold_id from the notice. Read returns the exact pair and ordered inputs. Create and keep a local commit containing both pair commits, without moving predecessor branches, then resolve with into_commit, predecessor_tip and the full resolution_commit. The receipt reports start_ready (normal admission will continue) or next_conflict (use next_hold_id). If read or resolve reports moved refs or changed inputs, use merge_conflict_refresh on the exact hold. It checks every predecessor and either returns the new conflict or readies normal admission. Check status for the admitted attempt. " +
		"At task end the branch is offered as one review changeset against the run base; landing it merges it onto the base branch. " +
		"Background exec commands are separate; manage them with the jobs tool. Only unused text, detail, limit, before_sequence, decision, title, intent and reason fields are ignored and logged; other unused fields are refused by name. Target, attempt, hold, retry-route, revision, route, account and worker-operation selectors are refused when the action does not accept them. A report action may repeat run_id only when it matches the accepted DAG worker run; that repeated id is ignored and logged. spec_submit keeps its strict argument shape.",
		InputSchema: json.RawMessage(fmt.Sprintf(`{"type":"object","properties":{
 "action":{"type":"string","enum":["spec_submit","status","cancel","retry","stop_run","accept_anyway","retry_at","cancel_task","rule_hold","log_suggested","log_verdict","merge_conflict_read","merge_conflict_refresh","merge_conflict_resolve"],"description":"log_verdict is for a reviewer task only"},
 "decision":{"type":"string","enum":["accept","reject"]},
 "retry_choice":{"type":"string","maxLength":64},
 "text":{"type":"string","description":"log_suggested: the note; log_verdict: the reasons; accept_anyway/retry_at/cancel_task: the reason for the ruling (optional); rule_hold: the answer the worker receives (optional); cut at 4096 bytes"},
 "title":{"type":"string","maxLength":200},"route_model":%[1]s,"tasks":{"type":"array","minItems":1,"items":{
 "type":"object","properties":{"key":{"type":"string","maxLength":64},"title":{"type":"string","maxLength":200},
 "standing_agent_id":{"type":"string"},"model_binding_id":{"type":"string"},"route_model":%[1]s,
 "instructions":{"type":"string"},"effort":{"type":"string","maxLength":128},"depends_on":{"type":"array","items":{"type":"string"}},"reviews":{"type":"string","maxLength":64},"max_turns":{"type":"integer"}},
 "required":["key","standing_agent_id","instructions","depends_on"],"additionalProperties":false}},
 "run_id":{"type":"string"},"task_id":{"type":"string"},"hold_id":{"type":"string"},
 "into_commit":{"type":"string"},"predecessor_tip":{"type":"string"},"resolution_commit":{"type":"string"},
 "before_sequence":{"type":"integer","minimum":0},
 "limit":{"type":"integer","minimum":1,"maximum":100},"detail":{"type":"boolean","description":"status with run_id: return the full snapshot instead of the compact view"}
 },"required":["action"],"additionalProperties":true}`, routeSchema))}
}
