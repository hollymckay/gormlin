package message

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"strings"
	"testing"

	"github.com/jeffpierce/gormlin/internal/diag"
	"github.com/jeffpierce/gormlin/internal/seam"
)

// gormlin_bugs:547: an operator's Stop of a turn wrote WARN on the adapter
// attempt and ERROR "outcome failed" on message.provider_attempt. A requested
// cancel is cancelled on both, at INFO, naming who asked; a cancel nobody
// requested keeps its level and names its cause.
func TestProviderAttemptCancelClass(t *testing.T) {
	// An unrequested cancel keeps the levels it had: the adapter attempt is
	// cancelled with its send unknown (WARN) and the owner fails on it (ERROR).
	// Both now name the cause that cancelled the context.
	for _, c := range []struct {
		name         string
		cause        error
		child, owner [2]string // outcome, level
		mustAppear   string
	}{
		{"requested_by_operator", seam.CancelRequest{Actor: seam.CancelActorOperator, Via: "message.cancel", Reason: string(CancellationCauseOperatorStop)},
			[2]string{"cancelled", "INFO"}, [2]string{"cancelled", "INFO"}, "cancel_requested_by:operator"},
		{"unrequested_parent_failed", errors.New("parent operation failed: journal unavailable"),
			[2]string{"cancelled", "WARN"}, [2]string{"failed", "ERROR"}, "nobody requested it: parent operation failed"},
	} {
		t.Run(c.name, func(t *testing.T) {
			var logs bytes.Buffer
			log := pagedLog(&logs)
			ctx, cancel := context.WithCancelCause(context.Background())
			defer cancel(nil)
			adapter := instrumented(log, func(_ context.Context, unit *diag.Unit, _ seam.StreamSink) (seam.DispatchOutcome, error) {
				cancel(c.cause) // the Stop lands while the request is in flight
				unit.SetEffect(seam.EffectUnknown)
				return seam.DispatchOutcome{}, fmt.Errorf("anthropic: send request: Post \"https://example.invalid\": %w", context.Canceled)
			})
			runRetryLoopWith(t, ctx, adapter, log, &fakeSink{})
			owners, children := byKind(t, &logs, UnitKindProviderAttempt), byKind(t, &logs, "provider.fake.attempt")
			if len(owners) != 1 || len(children) != 1 {
				t.Fatalf("owners=%d children=%d:\n%s", len(owners), len(children), logs.String())
			}
			for i, rec := range []map[string]any{children[0], owners[0]} {
				want := [][2]string{c.child, c.owner}[i]
				if rec["outcome"] != want[0] || rec["level"] != want[1] || !strings.Contains(fmt.Sprint(rec), c.mustAppear) {
					t.Fatalf("%v = %v at %v; want %v naming %q:\n%v", rec["unit_kind"], rec["outcome"], rec["level"], want, c.mustAppear, rec)
				}
			}
		})
	}
}

// gormlin_bugs:547 item 5: a Codex worker answered stop_run with a
// message.cancelled terminal and no error, and the owner recorded
// ERR-STREAM-TERMINAL-LOST "no completed reply" at WARN. After a request it is
// a cancel receipt; with nobody asking it is a lost turn and fails loudly.
func TestCancelledTerminalIsACancelOnlyWhenRequested(t *testing.T) {
	for _, requested := range []bool{true, false} {
		var logs bytes.Buffer
		log := pagedLog(&logs)
		ctx, cancel := context.WithCancelCause(context.Background())
		adapter := instrumented(log, func(_ context.Context, unit *diag.Unit, _ seam.StreamSink) (seam.DispatchOutcome, error) {
			if requested {
				cancel(seam.CancelRequest{Actor: "dag_run:r1", Via: "dag.stop_delivery.act_first"})
			}
			started := true
			unit.SetEffect(seam.EffectObserved)
			return seam.DispatchOutcome{Started: &started, TerminalEventType: seam.StreamMessageCancelled}, nil
		})
		runRetryLoopWith(t, ctx, adapter, log, &fakeSink{})
		cancel(nil)
		owners := byKind(t, &logs, UnitKindProviderAttempt)
		if len(owners) != 1 {
			t.Fatalf("owners = %d:\n%s", len(owners), logs.String())
		}
		cause, _ := owners[0]["cause"].(map[string]any)
		want := []any{"cancelled", "INFO", "cancel_requested"}
		if !requested {
			want = []any{"failed", "ERROR", "provider_cancelled_unrequested"}
		}
		if got := []any{owners[0]["outcome"], owners[0]["level"], cause["type"]}; fmt.Sprint(got) != fmt.Sprint(want) {
			t.Fatalf("requested=%v: owner %v, want %v:\n%v", requested, got, want, owners[0])
		}
	}
}
