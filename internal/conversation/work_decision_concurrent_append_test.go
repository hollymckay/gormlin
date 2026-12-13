package conversation

import (
	"context"
	"runtime"
	"strings"
	"sync"
	"sync/atomic"
	"testing"

	"github.com/jeffpierce/gormlin/internal/seam"
)

// decisionReadAppendContext runs append once, when a retained-history walk
// checks its context for the at-th time (the first when at is 0): inside the
// lookup of a retained decision (verify false) or inside its verification
// under the command reservation (verify true). It is the moment a reply
// streaming in another conversation lands while a run's child decision is
// read.
type decisionReadAppendContext struct {
	context.Context
	verify bool
	at     int32
	calls  atomic.Int32
	once   sync.Once
	append func()
}

func (c *decisionReadAppendContext) Err() error {
	pcs := make([]uintptr, 64)
	frames := runtime.CallersFrames(pcs[:runtime.Callers(2, pcs)])
	walking, verifying := false, false
	for first := true; ; first = false {
		frame, more := frames.Next()
		if first {
			walking = strings.HasSuffix(frame.Function, ".walkRetainedWorkHome") || strings.HasSuffix(frame.Function, ".readIndexedWorkCommands")
		}
		verifying = verifying || strings.HasSuffix(frame.Function, ".retainedWorkReplay")
		if !more {
			break
		}
	}
	if walking && verifying == c.verify && c.calls.Add(1) >= max(c.at, 1) {
		c.once.Do(c.append)
	}
	return c.Context.Err()
}

// coldDecisionFixture retains one refused work decision in its transcript and
// forgets it in memory, as a restarted process holds it.
func coldDecisionFixture(t *testing.T) (*Store, *WorkProducer, *WorkDispatch, seam.WorkAdmissionDecision) {
	t.Helper()
	s, producer, dispatch, send, accepted := workStopFixture(t)
	forgetCommand(t, dispatch.command.CommandID)
	accepted.State = seam.AcceptanceRejected
	accepted.Error = &seam.TypedError{Code: seam.CodeRouteUnavailable, Message: "synthetic refusal"}
	decision, _, err := dispatch.RecordWorkDecision(context.Background(), send, accepted, seam.OutcomeFailed)
	if err != nil || decision == nil {
		t.Fatalf("record the decision: %+v %v", decision, err)
	}
	work.mu.Lock()
	delete(work.decisions, workDecisionKey{dispatch.command.WorkOriginID, dispatch.command.CommandID})
	delete(work.decided, dispatch.command.CommandID)
	delete(work.plans, dispatch.command.WorkOriginID)
	delete(work.planCommands, dispatch.command.CommandID)
	work.mu.Unlock()
	return s, producer, dispatch, *decision
}
