package dagcontrol_test

import (
	"fmt"
	"strings"
	"testing"

	"github.com/jeffpierce/gormlin/internal/seam"
)

func fullAccess(r *turnRig) { r.tier = seam.PermissionTierFull }

func verdict(decision, reasons string) seam.ToolCall {
	return call("dag", fmt.Sprintf(`{"action":"log_verdict","decision":%q,"text":%q}`, decision, reasons))
}

// rule answers the review hold of a task with retry_at, as the parent
// conversation does through the dag tool.
func rule(r *turnRig, id seam.OpaqueID, key, text string) {
	r.t.Helper()
	r.untilState(id, key, "held")
	r.provider.mu.Lock()
	args := fmt.Sprintf(`{"action":"retry_at","run_id":%q,"task_id":%q,"retry_choice":"pinned","text":%q}`, id, r.task(id, key).TaskID, text)
	r.provider.script[""] = []reply{{calls: []seam.ToolCall{call("dag", args)}}, {text: "Ruled."}}
	r.provider.mu.Unlock()
	if _, err := r.messages.SubmitInbox(r.ctx, seam.InboxSubmit{AttachmentCoordinate: r.parent, ItemID: seam.NewOpaqueID(), Content: seam.TextContent("Rule on it."), Mode: "accumulate", RouteModel: &r.route.RouteModelIntent}); err != nil {
		r.t.Fatal(err)
	}
}

// wantInOrder checks that text holds every part, each after the one before it.
func wantInOrder(t *testing.T, text string, parts ...string) {
	t.Helper()
	rest := text
	for _, part := range parts {
		_, after, found := strings.Cut(rest, part)
		if !found {
			t.Fatalf("%q is missing or out of order in:\n%s", part, text)
		}
		rest = after
	}
}

// gormlin_bugs:511 and 398. A reviewer that runs again gets its own earlier
// verdicts, and a builder that runs again gets the reasons and the ruling.
func TestReviewRoundsCarryVerdictsAndRuling(t *testing.T) {
	built := []reply{{calls: []seam.ToolCall{complete("Built it.")}}, {text: "Done."}}
	r := openTurnRig(t, t.TempDir(), map[string][]reply{
		"build": append(append(append([]reply(nil), built...), built...), built...),
		"check": {
			{calls: []seam.ToolCall{verdict("reject", "F1 is broken. F2 is ugly.")}}, {text: "Rejected."},
			{calls: []seam.ToolCall{verdict("reject", "F3 is broken.")}}, {text: "Rejected."},
			{calls: []seam.ToolCall{verdict("accept", "All fixed.")}}, {text: "Accepted."},
		},
	}, fullAccess)
	id := r.submit(seam.DAGTaskSpec{Key: "build"}, seam.DAGTaskSpec{Key: "check", DependsOn: []string{"build"}, Reviews: "build"})
	rule(r, id, "build", "Fix F1 only; leave F2.")
	r.until("the second verdict", func() bool { return len(r.task(id, "check").Attempts) == 2 && r.task(id, "build").State == "held" })
	rule(r, id, "build", "")
	r.untilState(id, "check", "completed")

	builds, checks := r.provider.seen("build"), r.provider.seen("check")
	if len(builds) != 3 || len(checks) != 3 {
		t.Fatalf("%d builds and %d checks, want 3 and 3", len(builds), len(checks))
	}
	wantInOrder(t, builds[1].input, "BRIEF build. Do the work.",
		"\n\nA reviewer rejected attempt 1 of this task. Their reasons:\nF1 is broken. F2 is ugly.",
		"\n\nRuling of the orchestrator on this rejection:\nFix F1 only; leave F2.\nWhere the ruling and the reviewer's reasons disagree, follow the ruling.",
		"\n\nWhen everything in this brief is done")
	wantInOrder(t, builds[2].input, "\n\nA reviewer rejected attempt 2 of this task. Their reasons:\nF3 is broken.", "\n\nWhen everything")
	if strings.Contains(builds[2].input, "Ruling") || strings.Contains(builds[2].input, "F1") {
		t.Fatalf("a ruling without text, or an older one, reached the worker:\n%s", builds[2].input)
	}
	wantInOrder(t, checks[0].input, "BRIEF check. Do the work.", "\n\n{\"schema\":", "\n\nThis task ends when you call dag log_verdict")
	if strings.Contains(checks[0].input, "earlier verdicts") {
		t.Fatalf("the first review has earlier verdicts:\n%s", checks[0].input)
	}
	wantInOrder(t, checks[2].input, "BRIEF check. Do the work.", "\n\n{\"schema\":",
		"\n\nThis review of task \"build\" ran before. Its earlier verdicts, oldest first:",
		"\n\nVerdict on attempt 1: reject.\nF1 is broken. F2 is ugly.\nRuling of the orchestrator on this rejection:\nFix F1 only; leave F2.",
		"\n\nVerdict on attempt 2: reject.\nF3 is broken.",
		"\n\nFirst check every finding above against the new result, then look for new ones. A finding a ruling set aside is settled; do not reject for it again.",
		"\n\nThis task ends when you call dag log_verdict")
}
