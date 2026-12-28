package dagcontrol_test

import (
	"context"
	"encoding/json"
	"os"
	"os/exec"
	"strings"
	"testing"
	"time"

	"github.com/jeffpierce/gormlin/internal/seam"
)

const (
	restartRoot = "GORMLIN_TASK_TURN_RESTART_ROOT"
	restartWhen = "GORMLIN_TASK_TURN_RESTART_WHEN"
	restartOwn  = "GORMLIN_TASK_TURN_OWN_PROCESS"
)

// stopDuringTask is the process that dies: between two turns, or in the second.
func stopDuringTask(root string) {
	if os.Getenv(restartWhen) == "cut" {
		stopAfterCut(root)
	}
	t := &processTB{}
	if strings.HasPrefix(os.Getenv(restartWhen), "notice") {
		noticeProcess(t, root, os.Getenv(restartWhen))
	}
	held := &heldTurns{}
	block := make(chan struct{})
	script := []reply{{text: "FULL REPORT before the restart."}, {text: "never", wait: block}}
	if os.Getenv(restartWhen) == "closing" { // the second turn calls task_complete and is cut in its closing message
		script = []reply{script[0], {calls: []seam.ToolCall{complete("Built it all.")}}, script[1]}
	}
	r := openTurnRig(t, root, map[string][]reply{"play": script}, func(r *turnRig) { r.turns = held })
	tasks := []seam.DAGTaskSpec{{Key: "play"}}
	if os.Getenv(restartWhen) == "closing" {
		tasks = append(tasks, seam.DAGTaskSpec{Key: "use", DependsOn: []string{"play"}})
	}
	id := r.submit(tasks...)
	r.until("the gap between turns", func() bool {
		return held.wasAsked() && strings.Contains(r.logs.String(), "msg=conversation.child.wake_suppressed")
	})
	if when := os.Getenv(restartWhen); when == "mid-turn" || when == "closing" || when == "typed" {
		if when == "typed" {
			r.steer("play", "RENAME THE TABLE ONCE.")
		}
		held.release()
		r.conversations.SignalTaskTurn()
		r.until("the second turn", func() bool {
			return len(r.provider.seen("play")) == 2 && r.provider.took("play", len(script))
		})
	}
	if os.Getenv(restartWhen) == "whole-run" {
		keepWholeRun(r, id)
	}
	if action, stopped := strings.CutPrefix(os.Getenv(restartWhen), "answered "); stopped {
		r.answeredStop(id, action)
	}
	if os.Getenv(restartWhen) == "goal" {
		if tag, err := r.store.TagRunToGoal(r.ctx, seam.GoalRunTag{RunID: id, GoalID: "goal", GoalRevision: 1, PrincipalID: r.endpoint.PrincipalID, OperationID: "tagging"}); err != nil || !tag.Added {
			t.Fatal(err)
		}
	}
	if os.Getenv(restartWhen) == "steer" {
		r.steer("play", "Do it the new way.")
	}
	if err := r.homes.Jobs.FlushActiveSet(10 * time.Second); err != nil {
		t.Fatal(err)
	}
	os.Exit(0)
}

// keepWholeRun leaves the first turn's result as older versions saved it: the
// whole large run in the child's job file and no reference to its final message.
func keepWholeRun(r *turnRig, id seam.OpaqueID) {
	read := call("web_search", `{}`)
	run := seam.Content{Blocks: []seam.ContentBlock{
		{Type: seam.ContentBlockToolUse, ToolCall: &read},
		{Type: seam.ContentBlockToolResult, ToolResult: &seam.ToolResult{ToolCallID: read.ID, Content: seam.TextContent(strings.Repeat("a long tool result ", 2000))}},
		{Type: seam.ContentBlockText, Text: "FULL REPORT before the restart."},
	}}
	origin := string(r.task(id, "play").Attempts[0].WorkOriginID)
	r.until("the whole run in the job file", func() bool {
		saved, err := r.homes.Jobs.Read(origin)
		if err != nil {
			r.t.Fatal(err)
		}
		var body map[string]json.RawMessage
		var results []seam.ChildResultObservation
		if err = json.Unmarshal(saved.Body, &body); err == nil {
			err = json.Unmarshal(body["results"], &results)
		}
		if err != nil || len(results) != 1 {
			r.t.Fatalf("the first turn's saved result is not readable")
		}
		results[0].Response, results[0].ResponseKept = &run, nil
		results[0].FinalAssistantReport, results[0].FinalAssistantContent = nil, nil
		next := saved
		if body["results"], err = json.Marshal(results); err == nil {
			next.Body, err = json.Marshal(body)
		}
		if err != nil {
			r.t.Fatal(err)
		}
		written, err := r.homes.Jobs.ReplaceActiveIfUnchanged(r.ctx, saved, next)
		if err != nil {
			r.t.Fatal(err)
		}
		return written
	})
}

// A task goes on after a restart, and its last turn only calls task_complete.
// The report still has the final message of the turn before, whose large run
// the restarted process does not hold in memory. When that run cannot be read,
// the report is delivered all the same and says so.
func TestReportAfterARestartHasTheFinalMessageOfTheTurnBefore(t *testing.T) {
	t.Run("read", func(t *testing.T) {
		reportAfterRestart(t, "FULL REPORT before the restart.", nil)
	})
	t.Run("unreadable", func(t *testing.T) {
		reportAfterRestart(t, "The final message of the turn before could not be read.", func(owner seam.TaskTurnOwner) seam.TaskTurnOwner { return lostEarlier{owner} })
	})
}

// lostEarlier names earlier results that the conversation store does not have.
type lostEarlier struct{ seam.TaskTurnOwner }

func (l lostEarlier) JudgeTaskTurn(ctx context.Context, obs seam.ChildResultObservation, facts seam.TaskTurnFacts) (seam.ChildResultObservation, error) {
	for i := range facts.Earlier {
		facts.Earlier[i].ResultID = seam.NewOpaqueID()
	}
	return l.TaskTurnOwner.JudgeTaskTurn(ctx, obs, facts)
}

func reportAfterRestart(t *testing.T, before string, judge func(seam.TaskTurnOwner) seam.TaskTurnOwner) {
	t.Helper()
	root := t.TempDir()
	first := exec.Command(os.Args[0], "-test.run=^$")
	first.Env = append(os.Environ(), restartRoot+"="+root, restartWhen+"=whole-run")
	if out, err := first.CombinedOutput(); err != nil {
		t.Fatalf("first process: %v\n%s", err, out)
	}
	script := []reply{{calls: []seam.ToolCall{complete("Finished after the restart.")}}, {text: "Done."}}
	r := openTurnRig(t, root, map[string][]reply{"play": script}, func(r *turnRig) {
		r.judge = judge
		r.early = func(r *turnRig) { // before the next turn starts, the provider learns whose chat is whose
			runs, _, err := r.store.ScanRuns(r.ctx, 0, 10)
			if err != nil || len(runs) != 1 {
				t.Fatalf("runs after the restart: %v %+v", err, runs)
			}
			r.parent.ConversationID = runs[0].Parent.ConversationID
			r.provider.mu.Lock()
			r.provider.keys[r.run(runs[0].RunID).Tasks[0].Attempts[0].Child.ConversationID] = "play"
			r.provider.keys[r.parent.ConversationID] = ""
			r.provider.mu.Unlock()
		}
	})
	r.until("the report in the parent's chat", func() bool { return strings.Contains(r.parentText(), "Finished after the restart.") })
	if text := r.parentText(); !strings.Contains(text, "Final message of the turn before:") || !strings.Contains(text, before) || !strings.Contains(text, "Done.") {
		t.Fatalf("the report has no %q or no closing message: %q", before, text)
	}
}

// processTB fails the helper process the way a test would fail.
type processTB struct{ testing.TB }

func (*processTB) Helper()        {}
func (*processTB) Cleanup(func()) {}
func (*processTB) Error(args ...any) {
	println("helper error")
}
func (*processTB) Fatal(args ...any) {
	for _, a := range args {
		if err, ok := a.(error); ok {
			println(err.Error())
		}
	}
	os.Exit(3)
}
func (*processTB) Fatalf(format string, args ...any) {
	println(format)
	for _, a := range args {
		if s, ok := a.(string); ok {
			println(s)
		}
	}
	os.Exit(3)
}
