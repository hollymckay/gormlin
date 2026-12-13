package conversation

import (
	"context"
	"errors"
	"runtime"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/jeffpierce/gormlin/internal/seam"
)

// appendBarrier stops the actual transcript admission after joinAdmitDispatch,
// without inserting a callback into the production owner boundary.
type appendBarrier struct {
	context.Context
	once    sync.Once
	entered chan struct{}
	release chan struct{}
	failure error
}

func (c *appendBarrier) Err() error {
	pcs := make([]uintptr, 12)
	n := runtime.Callers(2, pcs)
	frames := runtime.CallersFrames(pcs[:n])
	for {
		frame, more := frames.Next()
		if strings.HasSuffix(frame.Function, "(*TranscriptFiles).AppendAdmission") || strings.HasSuffix(frame.Function, "(*TranscriptFiles).AppendWorkAdmission") {
			c.once.Do(func() { close(c.entered); <-c.release })
			return c.failure
		}
		if !more {
			break
		}
	}
	return c.Context.Err()
}

func workStopFixture(t *testing.T) (*Store, *WorkProducer, *WorkDispatch, seam.SendCommand, seam.Accepted) {
	t.Helper()
	ctx := context.Background()
	s, child, parent := rehomeFixture(t)
	identity := seam.WorkProducerIdentity{Kind: MessageWorkProducerKind, ResourceID: seam.NewOpaqueID(), PrincipalID: "principal", ConversationID: parent.ConversationID, StandingAgentID: parent.StandingAgentID}
	producer, err := s.NewWorkProducer(ctx, identity, func(context.Context, seam.WorkProducerIdentity, int64) error { return nil })
	if err != nil {
		t.Fatal(err)
	}
	origin := seam.NewOpaqueID()
	binding := seam.WorkBindingIntent{ModelBindingID: "binding", AccountID: "account", RouteInstanceID: "route", RouteTypeID: "RT-ANTHROPIC-API-MESSAGES", VendorModelID: "model", ExecutionMode: seam.ExecutionModeOrdinary, CredentialReferenceID: "credential", CredentialSourceID: "source", BillingLaneID: "payer"}
	admission := seam.ChildAdmission{SchemaVersion: seam.ChildAdmissionSchema, WorkOriginID: origin, CommandID: seam.NewOpaqueID(), OperationID: seam.NewOpaqueID(), ReceiptID: seam.NewOpaqueID(), Producer: identity, ProducerRevision: 1, Source: parent, Destination: parent, Child: child, Binding: binding, CreatedAt: time.Now().UTC()}
	if err = s.saveChildOrigin(childOriginRecord{Admission: admission, Command: canonicalChildCommand{ChildCreateCommand: seam.ChildCreateCommand{CommandID: admission.CommandID, ProducerRevision: admission.ProducerRevision, Source: admission.Source, Destination: admission.Destination, Input: seam.TextContent("synthetic input")}}}); err != nil {
		t.Fatal(err)
	}
	s.SetWorkDispatchValidator(func(context.Context, seam.WorkBindingIntent, seam.Accepted) error { return nil })
	command := seam.WorkDispatchCommand{CommandID: seam.NewOpaqueID(), WorkOriginID: origin, ProducerRevision: 1, ExpectedConfigRevision: 1, Target: child}
	// This local fixture directly constructs the same host-minted child and
	// executor plan that production admission and planning normally register.
	work.mu.Lock()
	work.plans[origin] = append(work.plans[origin], command)
	work.planCommands[command.CommandID] = origin
	work.mu.Unlock()
	dispatch, err := s.NewWorkDispatch(producer, seam.SurfaceEndpoint{}, command)
	if err != nil {
		t.Fatal(err)
	}
	prepared, _, err := dispatch.Prepare(ctx)
	if err != nil {
		t.Fatal(err)
	}
	accepted := seam.Accepted{Envelope: seam.Envelope{SchemaVersion: seam.SchemaAccepted, OperationID: seam.NewOpaqueID(), CreatedAt: time.Now().UTC(), ConfigRevision: seam.ConfigRevisionInt(1)}, ReceiptID: seam.NewOpaqueID(), CommandID: command.CommandID, ConversationID: child.ConversationID, StandingAgentID: child.StandingAgentID, ConversationHeadID: child.HeadID, ExpectedConversationGeneration: child.Generation, MessageID: prepared.MessageID, MessageGeneration: prepared.MessageGeneration, State: seam.AcceptanceAccepted}
	t.Cleanup(func() {
		workAdmissionBoundaries.Delete(origin)
		work.mu.Lock()
		delete(work.origins, origin)
		delete(work.invocations, origin)
		delete(work.stops, origin)
		delete(work.plans, origin)
		delete(work.planCommands, command.CommandID)
		delete(work.pendingDecisions, command.CommandID)
		delete(work.decisions, workDecisionKey{origin, command.CommandID})
		delete(work.decided, command.CommandID)
		work.mu.Unlock()
		journal.mu.Lock()
		delete(journal.intents, string(accepted.OperationID))
		journal.mu.Unlock()
	})
	return s, producer, dispatch, prepared, accepted
}

func TestPendingWorkStopWaitsForExactCancellation(t *testing.T) {
	s, producer, dispatch, command, accepted := workStopFixture(t)
	barrier := &appendBarrier{Context: context.Background(), entered: make(chan struct{}), release: make(chan struct{})}
	stopEntered, stopRelease := make(chan struct{}), make(chan struct{})
	var gotCause seam.WorkStopCause
	done := make(chan error, 1)
	go func() {
		_, err := dispatch.BeginWorkDispatchWithStop(barrier, command, accepted, func(_ context.Context, cause seam.WorkStopCause) (seam.CancelOutcome, error) {
			gotCause = cause
			var pending *seam.WorkAdmissionUnsettledError
			if _, _, err := dispatch.RecordWorkDecision(context.Background(), command, accepted, seam.OutcomeFailed); !errors.As(err, &pending) {
				t.Errorf("reentrant callback did not see pending admission: %v", err)
			}
			close(stopEntered)
			<-stopRelease
			return seam.CancelledBeforeStart, nil
		})
		done <- err
	}()
	select {
	case <-barrier.entered:
	case <-time.After(5 * time.Second):
		t.Fatal("admission did not reach transcript append")
	}
	// A Stop during admission succeeds at once (stop_requested) and is delivered
	// when the admission lands; a repeat is also a success (gormlin:152).
	type stopReply struct {
		reply seam.WorkerRosterStopReply
		err   error
	}
	stopped := make(chan stopReply, 1)
	go func() {
		reply, err := s.StopChildWorkForOrigin(context.Background(), producer, "stop", dispatch.command.WorkOriginID, seam.WorkStopParent)
		stopped <- stopReply{reply, err}
	}()
	select {
	case got := <-stopped:
		if got.err != nil || got.reply.Disposition != "stop_requested" {
			t.Fatalf("pending Stop was not a success with stop_requested: %+v %v", got.reply, got.err)
		}
	case <-time.After(5 * time.Second):
		close(barrier.release)
		t.Fatal("Stop waited for the transcript append")
	}
	if reply, err := s.StopChildWorkForOrigin(context.Background(), producer, "retry", dispatch.command.WorkOriginID, seam.WorkStopOperator); err != nil || reply.Disposition != "stop_requested" {
		t.Fatalf("repeated pending Stop was not a success: %+v %v", reply, err)
	}
	close(barrier.release)
	select {
	case <-stopEntered:
	case <-time.After(5 * time.Second):
		t.Fatal("reentrant exact cancellation did not run after admission released the writer")
	}
	select {
	case err := <-done:
		t.Fatalf("admission passed a pending cancellation callback: %v", err)
	default:
	}
	close(stopRelease)
	if gotCause != seam.WorkStopParent {
		t.Fatalf("retry changed the first stop cause: %q", gotCause)
	}
	if err := <-done; err != nil {
		t.Fatalf("admission did not finish after confirmed callback: %v", err)
	}
	invocation, err := s.ReadWorkInvocation(context.Background(), producer, dispatch.command.WorkOriginID)
	if err != nil || invocation.Accepted.OperationID != accepted.OperationID || invocation.InvocationID != dispatch.invocationID {
		t.Fatalf("wrong completed invocation: %+v %v", invocation, err)
	}
}

// A work admission that fails after entering the boundary is settled where it
// failed: the caller gets the ordinary cause, the boundary is free, the intent is
// gone, and the same command, sent again, is admitted afresh. Nothing waits for a
// reconcile.
func TestFailedWorkAdmissionIsSettledAtOnce(t *testing.T) {
	s, producer, dispatch, command, accepted := workStopFixture(t)
	forgetCommand(t, dispatch.command.CommandID, accepted.OperationID)
	failure := errors.New("synthetic append refusal")
	barrier := &appendBarrier{Context: context.Background(), entered: make(chan struct{}), release: make(chan struct{}), failure: failure}
	done := make(chan error, 1)
	go func() { _, err := dispatch.BeginWorkDispatchWithStop(barrier, command, accepted, nil); done <- err }()
	select {
	case <-barrier.entered:
	case <-time.After(5 * time.Second):
		t.Fatal("admission did not reach transcript append")
	}
	close(barrier.release)
	var pending *seam.WorkAdmissionUnsettledError
	err := <-done
	if err == nil || errors.As(err, &pending) || !errors.Is(err, failure) {
		t.Fatalf("failed admission did not return its ordinary cause: %v", err)
	}
	if _, found := dispatchIntentFor(string(accepted.OperationID)); found {
		t.Fatal("failed admission left its dispatch intent behind")
	}
	if has, err := s.WorkInvocationPresence(dispatch.command.WorkOriginID); has || err != nil {
		t.Fatalf("presence read after a settled failure: has=%v err=%v", has, err)
	}
	if _, err := s.ReadWorkInvocation(context.Background(), producer, dispatch.command.WorkOriginID); errors.As(err, &pending) {
		t.Fatalf("settled failure still reads as pending: %v", err)
	}
	if _, _, err := dispatch.Prepare(context.Background()); errors.As(err, &pending) {
		t.Fatalf("retry was held for a reconcile: %v", err)
	}
	retry := accepted
	retry.OperationID = seam.NewOpaqueID()
	forgetCommand(t, dispatch.command.CommandID, retry.OperationID)
	if _, err := dispatch.BeginWorkDispatchWithStop(context.Background(), command, retry, nil); err != nil {
		t.Fatalf("the next admission for the origin was blocked: %v", err)
	}
}
