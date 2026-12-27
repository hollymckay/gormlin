package jobs

import (
	"bytes"
	"context"
	"log/slog"
	"testing"
	"time"

	"github.com/jeffpierce/gormlin/internal/homes"
	"github.com/jeffpierce/gormlin/internal/seam"
)

type heldFixture struct {
	store     *Store
	homes     *homes.Homes
	resultID  seam.OpaqueID
	reader    *heldStatusReader
	inbox     *idempotentHeldInbox
	logOutput *bytes.Buffer
}

type heldStatusReader struct{ status seam.JobResultParentStatus }

func (r *heldStatusReader) ReadJobResultParentStatus(context.Context, seam.JobParent) (seam.JobResultParentStatus, error) {
	return r.status, nil
}

type idempotentHeldInbox struct {
	calls        int
	wakes        int
	seen         map[seam.OpaqueID]seam.InboxItem
	loseFirstAck bool
}

func (i *idempotentHeldInbox) DeliverHeldJobResult(_ context.Context, _ seam.JobResultOutboxRecord, id seam.OpaqueID) (seam.InboxItem, error) {
	i.calls++
	if item, ok := i.seen[id]; ok {
		return item, nil
	}
	item := seam.InboxItem{ItemID: id, Origin: seam.InboxOriginWake}
	i.seen[id] = item
	i.wakes++
	if i.loseFirstAck {
		i.loseFirstAck = false
		return seam.InboxItem{}, seam.TypedError{Code: seam.CodeRouteUnavailable,
			UnderlyingCause: seam.UnderlyingCause{Source: "test", Type: "committed_ack_unknown"}}
	}
	return item, nil
}

func newHeldFixture(t *testing.T) heldFixture {
	t.Helper()
	var output bytes.Buffer
	logger := slog.New(slog.NewJSONHandler(&output, nil))
	h, err := homes.Open(t.TempDir(), logger)
	if err != nil {
		t.Fatal(err)
	}
	store := NewStore(h, logger)
	target := seam.JobTarget{JobID: "job", JobAttemptID: "attempt"}
	parent := seam.JobParent{
		OperationID: "parent-operation",
		Conversation: seam.ConversationCoordinate{ConversationID: "parent-conversation",
			StandingAgentID: "agent", HeadID: "head", Generation: 1},
	}
	now := time.Now().UTC()
	result := seam.JobTerminalResult{
		SchemaVersion: seam.JobTerminalResultSchema, Source: target, SourceReceiptID: "job-receipt",
		WaiterID: "waiter", Parent: parent, Outcome: seam.JobSucceeded, ObservedAt: now,
	}
	resultID := resultIdentity(result)
	delivery := seam.JobResultOutboxRecord{ResultID: resultID, Result: result, State: seam.JobResultHeld,
		ReasonCode: "job_result_delivery_unknown", CreatedAt: now, UpdatedAt: now}
	producer := seam.JobProducer{PrincipalID: "principal", HostID: "host", ConversationID: "parent-conversation",
		StandingAgentID: "agent", OperationID: "job-operation", ToolCallID: "job-call",
		ConfigRevision: seam.ConfigRevisionInt(1)}
	owner := seam.HostProcessIdentity{MachineID: "machine", PID: 2, CreationToken: "created"}
	record := seam.JobRecord{JobTarget: target, JobStartIntent: seam.JobStartIntent{Producer: producer, Owner: owner},
		ReceiptID: "job-receipt", State: seam.JobTerminal, Outcome: seam.JobSucceeded, CreatedAt: now, UpdatedAt: now}
	waiter := &seam.JobWaiter{JobWaiterTarget: seam.JobWaiterTarget{
		JobWaiterIdentity: seam.JobWaiterIdentity{JobTarget: target, WaiterID: "waiter"}},
		JobForegroundIntent: seam.JobForegroundIntent{Parent: parent}, State: seam.JobWaiterTerminal,
		TransferCommandID: "transfer"}
	if err := store.save(body{Record: record, Waiter: waiter, Delivery: &delivery}); err != nil {
		t.Fatal(err)
	}
	reader := &heldStatusReader{status: seam.JobResultParentStatus{
		State: seam.JobResultParentActive, EvidenceSource: "test_parent_active"}}
	inbox := &idempotentHeldInbox{seen: make(map[seam.OpaqueID]seam.InboxItem)}
	store.SetJobResultResolutionDependencies(reader, inbox)
	return heldFixture{store: store, homes: h, resultID: resultID, reader: reader, inbox: inbox, logOutput: &output}
}
