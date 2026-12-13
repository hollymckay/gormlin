package conversation

import (
	"context"
	"errors"
	"os"
	"testing"

	"github.com/jeffpierce/gormlin/internal/seam"
)

// ranInThisProcess records what a child that ran in this process leaves in memory: its execution enrollment
// (target: its own chat), its invocation's dispatch, and that invocation. With them the roster reads the child's
// current chat (ReadWorkExecution, or the missing-parent facts), which is where a deleted chat failed the page after
// its title read stopped failing it.
func ranInThisProcess(t *testing.T, x restartChild) {
	t.Helper()
	origin, op := x.admission.WorkOriginID, string(x.accepted.OperationID)
	work.mu.Lock()
	work.enrollments[origin] = workEnrollEntry{enrollment: seam.WorkExecutionEnrollment{Command: seam.WorkExecutionEnroll{WorkOriginID: origin, ProducerRevision: 1},
		Producer: x.admission.Producer, Target: x.admission.Child, OriginKind: "child"}}
	work.mu.Unlock()
	journal.mu.Lock()
	journal.intents[op] = &dispatchIntent{OperationID: op, ConversationID: string(x.admission.Child.ConversationID), CommandJSON: "{}", State: "completed", Accepted: x.accepted}
	journal.mu.Unlock()
	recordWorkInvocation(workInvocationStored{OperationID: op, Invocation: seam.WorkInvocation{InvocationID: seam.NewOpaqueID(), WorkOriginID: origin, Sequence: 1,
		Command: x.command, Accepted: x.accepted, CreatedAt: x.accepted.CreatedAt}})
	t.Cleanup(func() {
		work.mu.Lock()
		delete(work.enrollments, origin)
		delete(work.invocations, origin)
		work.mu.Unlock()
		journal.mu.Lock()
		delete(journal.intents, op)
		journal.mu.Unlock()
	})
}

// A child that ran in this process and whose chat a person then deleted stays on every roster page, with no current
// chat, whether its parent turn is still open (DAG run) or gone (a finished message turn). gormlin_bugs:290.
func TestWorkerRosterKeepsARunChildWhoseChatWasDeleted(t *testing.T) {
	for _, tc := range []struct {
		name, kind string
		opener     bool
	}{{"parent open", seam.DAGRunWorkProducerKind, true}, {"parent gone", MessageWorkProducerKind, false}} {
		t.Run(tc.name, func(t *testing.T) {
			ctx := context.Background()
			p := newRestartProfile(t, ctx)
			if tc.opener {
				p.s.SetWorkerRosterProducerOpener(func(ctx, lifetime context.Context, wanted seam.WorkProducerIdentity) (*WorkProducer, error) {
					return p.s.NewWorkProducer(lifetime, wanted, func(context.Context, seam.WorkProducerIdentity, int64) error { return nil })
				})
			}
			producer := p.producerIdentity(tc.kind, "turn-"+tc.name)
			a, b := p.admitChild(t, ctx, producer, "a", true), p.admitChild(t, ctx, producer, "b", true)
			p.admitChild(t, ctx, producer, "c", false)
			ranInThisProcess(t, a)
			ranInThisProcess(t, b)
			for _, path := range []func(string) (string, error){
				func(id string) (string, error) { path, _, err := p.s.transcriptFiles.path(id); return path, err },
			} {
				file, err := path(string(b.admission.Child.ConversationID))
				if err != nil {
					t.Fatal(err)
				}
				if err = os.Remove(file); err != nil {
					t.Fatal(err)
				}
			}
			refreshTranscriptFiles(p.s.transcriptFiles)
			rows := map[seam.OpaqueID]seam.WorkerRosterRow{}
			for cursor, pages := "", 0; pages == 0 || cursor != ""; pages++ {
				page, err := p.s.ReadWorkerRoster(ctx, "restart-principal", "", cursor, 2)
				if err != nil {
					t.Fatalf("page %d: %v", pages, err)
				}
				for _, row := range page.Rows {
					rows[row.WorkOriginID] = row
				}
				cursor = page.NextCursor
			}
			gone, kept := rows[b.admission.WorkOriginID], rows[a.admission.WorkOriginID]
			if len(rows) != 3 || !gone.ChatGone || gone.CurrentTarget != nil || gone.Title != "b" {
				t.Fatalf("deleted chat's row: %d rows, %+v", len(rows), gone)
			}
			if kept.ChatGone || kept.CurrentTarget == nil || kept.CurrentTarget.ConversationID != a.admission.Child.ConversationID {
				t.Fatalf("a sibling with its chat lost it: %+v", kept)
			}
		})
	}
}

// A roster failure that is still a conversation with no transcript leaves the conversation package typed as
// missing, so the bridge never reports it as a route outage; any other error is unchanged.
func TestRosterTypedMissing(t *testing.T) {
	var typed seam.TypedError
	if err := rosterTypedMissing(&NotFoundError{ConversationID: "c"}); !errors.As(err, &typed) || typed.Code != seam.CodeConversationMissing || typed.UnderlyingCause.Message != `conversation "c" not found` {
		t.Fatalf("not found typed as %#v", err)
	}
	other := errors.New("disk on fire")
	if err := rosterTypedMissing(other); err != other {
		t.Fatalf("other error changed: %v", err)
	}
}
