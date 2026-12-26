package jobs

import (
	"context"
	"strings"
	"testing"

	"github.com/jeffpierce/gormlin/internal/seam"
)

// A background job owes its result to the conversation that started it, even
// when it ends at once (gormlin_bugs:623: a background build that failed in
// under a second never reached its conversation, and 1268 background jobs in
// the logs delivered 0 results while 42 transferred foreground jobs delivered
// 42). AdmitBackground writes the waiter transferred in the admission itself,
// so the settle that ends the job queues the result for the parent.
func TestBackgroundJobThatEndsAtOnceQueuesItsResultForTheParent(t *testing.T) {
	r := newControlRig(t)
	ctx := context.Background()
	admission, err := r.store.AdmitBackground(ctx, seam.JobStartIntent{Owner: r.owner,
		Producer: seam.JobProducer{PrincipalID: "p", HostID: "h", OperationID: "op", ToolCallID: "tool"}}, r.parent)
	if err != nil {
		t.Fatal(err)
	}
	w := admission.Waiter
	if w.State != seam.JobWaiterTransferred || w.TransferCommandID == "" || w.TransferReceiptID == "" || w.TransferredAt.IsZero() {
		t.Fatalf("background waiter is not transferred at admission: %+v", w)
	}
	if !w.ExecutionDeadline.IsZero() {
		t.Fatalf("background waiter carries an execution deadline: %v", w.ExecutionDeadline)
	}
	job := admission.Job
	if _, err = r.store.Settle(ctx, job.JobTarget, job.Owner, seam.JobSettlement{Outcome: seam.JobFailed, ReasonCode: "no_process", NoProcessCreated: true}); err != nil {
		t.Fatal(err)
	}
	r.store.mu.Lock()
	id, queued := r.store.outboxByJob[job.JobTarget]
	row := r.store.outbox[id]
	r.store.mu.Unlock()
	if !queued || row == nil || row.State != seam.JobResultPending || row.Result.Parent.Conversation.ConversationID != "c" || row.Result.Outcome != seam.JobFailed {
		t.Fatalf("the ended background job queued no result for its parent: queued=%v row=%+v", queued, row)
	}
	if !strings.Contains(r.logs.String(), "job result queued for the parent") {
		t.Fatal("no 'job result queued for the parent' line was logged")
	}
}
