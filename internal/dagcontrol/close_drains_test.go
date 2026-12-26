package dagcontrol

import (
	"testing"
	"time"

	"github.com/jeffpierce/gormlin/internal/seam"
)

// gormlin_bugs:632: Close returned while the cancellation sweep's recordStop was
// still writing the run file, so the write could land after the test's TempDir
// cleanup began ("unlinkat ...\jobs\dag: The directory is not empty" on Windows).
// Observed on main at 36b5d834d: "DAG cancel response recorded" was logged after Close
// returned in most of these rounds. Close now waits for that work.
func TestCloseWaitsForCancelSweepWrites(t *testing.T) {
	for round := 0; round < 10; round++ {
		f := newCancelRouteFixture(t)
		operation := seam.NewOpaqueID()
		invocation := &seam.WorkInvocation{WorkOriginID: f.workOrigin, Sequence: 7, Accepted: seam.Accepted{Envelope: seam.Envelope{OperationID: operation}}}
		workStop := &seam.WorkOperatorStopReceipt{WorkOriginID: f.workOrigin, LatestOperationID: "other-operation", InvocationSequence: 99}
		f.control(t, seam.WorkerRosterStopReply{Disposition: "cancel_requested", Invocation: invocation, WorkStop: workStop}, seam.CancelledBeforeStart)
		f.service.Close()
		f.logs.mu.Lock()
		closedAt := f.logs.buf.Len()
		f.logs.mu.Unlock()
		time.Sleep(100 * time.Millisecond)
		f.logs.mu.Lock()
		late := f.logs.buf.String()[closedAt:]
		f.logs.mu.Unlock()
		if late != "" {
			t.Fatalf("round %d: the service wrote after Close returned:\n%s", round, late)
		}
	}
}
