package message

import (
	"context"
	"testing"

	"github.com/jeffpierce/gormlin/internal/seam"
)

// A turn the operator stopped does not get a continuation turn: the agent
// must not resume speaking against an explicit Stop (gormlin_bugs:427).
func TestControlledCompactionContinuationSkipsStoppedTurn(t *testing.T) {
	rig := newContinuationRig(t)
	rig.op.cancelRequested = true
	rig.op.cancellationCause = CancellationCauseOperatorStop
	rig.authority.continueAfterControlledCompaction(context.Background(), rig.op, seam.OutcomeCancelled, rig.result)
	if admitted := rig.journal.admitted(); len(admitted) != 0 {
		t.Fatalf("a stopped turn started %d continuation turns", len(admitted))
	}
	record, ok := rig.logs.find("message: controlled compaction continuation skipped")
	if !ok {
		t.Fatal("no skipped receipt was logged")
	}
	if record["decision"] != compactionCancelled {
		t.Fatalf("skipped receipt is wrong: %+v", record)
	}
	if record["command_id"] != "command-1" {
		t.Fatalf("skipped receipt names no command: %+v", record)
	}
}
