package jobs

import (
	"context"
	"testing"
	"time"

	"github.com/jeffpierce/gormlin/internal/seam"
)

func finishOutboxIsolationJob(t *testing.T, s *Store, jobID seam.OpaqueID) (seam.JobTarget, seam.JobResultOutboxRecord) {
	t.Helper()
	target := seam.JobTarget{JobID: jobID, JobAttemptID: "attempt"}
	owner := seam.HostProcessIdentity{MachineID: "machine", PID: 7, CreationToken: "token"}
	at := time.Now().UTC()
	b := body{Record: seam.JobRecord{JobTarget: target, JobStartIntent: seam.JobStartIntent{Owner: owner}, ReceiptID: "receipt", State: seam.JobRunning, CreatedAt: at, UpdatedAt: at},
		Waiter: &seam.JobWaiter{JobWaiterTarget: seam.JobWaiterTarget{JobWaiterIdentity: seam.JobWaiterIdentity{JobTarget: target, WaiterID: "waiter"}},
			State: seam.JobWaiterTransferred, TransferCommandID: "transfer"}}
	if err := s.save(b); err != nil {
		t.Fatal(err)
	}
	if _, err := s.Settle(context.Background(), target, owner, seam.JobSettlement{Outcome: seam.JobInterrupted, ReasonCode: "interrupted"}); err != nil {
		t.Fatal(err)
	}
	_, row, err := s.ReadForeground(context.Background(), target)
	if err != nil || row == nil {
		t.Fatalf("retained result = %+v, %v", row, err)
	}
	return target, *row
}
