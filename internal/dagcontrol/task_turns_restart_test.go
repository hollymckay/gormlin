package dagcontrol_test

import (
	"os"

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
