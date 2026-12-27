package usage

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"reflect"
	"testing"
	"time"

	"github.com/jeffpierce/gormlin/internal/filestore"
	"github.com/jeffpierce/gormlin/internal/homes"
	"github.com/jeffpierce/gormlin/internal/seam"
	"github.com/jeffpierce/gormlin/internal/usagelog"
)

func TestReplayGuardPromoteLateObservationRequiresCompleteSameTurnNondecreasing(t *testing.T) {
	now := time.Now().UTC()
	oldTotal, newTotal := int64(100), int64(110)
	session := &seam.ProviderSession{ProviderSessionID: "thread", ProviderTurnID: "turn"}
	prior := &seam.UsageObservation{Source: "codex.app-server.thread/tokenUsage/updated",
		Scope: "thread_cumulative", Complete: true, ProviderSession: session,
		ObservedAt: now, Counters: seam.UsageCounters{InputTokens: &oldTotal}}
	view := seam.UsageAttemptView{LastObservation: prior}
	next := *prior
	next.ObservedAt = now.Add(time.Second)
	next.Counters.InputTokens = &newTotal
	if ok, _ := promoteLateObservation(view, next); !ok {
		t.Fatal("newer complete event for exact turn was not promoted")
	}
	// The wall clock stepped back between the two snapshots: arrival order and
	// the counters decide, so the later, larger snapshot still replaces it.
	next.ObservedAt = now.Add(-time.Second)
	if ok, cause := promoteLateObservation(view, next); !ok {
		t.Fatalf("later snapshot dropped after a clock step back: %s", cause)
	}
	// Restarting restores the context snapshot without charging the request again.
	root := t.TempDir()
	files, err := filestore.New(root, nil)
	if err != nil {
		t.Fatal(err)
	}
	line := usagelog.Line{Kind: usagelog.KindRequest, At: now, Request: &usagelog.Request{
		Attempt: "attempt", Operation: "operation", Conversation: "conversation", Effect: &now, Finished: &now,
		SessionID: "thread", TurnID: "turn", Observation: prior, UsageCounters: prior.Counters, Cost: &usagelog.Cost{Amount: "1", Currency: "USD"}}}
	if err := files.AppendJSONL(usagelog.Path(now), line); err != nil {
		t.Fatal(err)
	}
	s := NewStore(&homes.Homes{Usage: usagelog.New(files, nil)}, nil)
	before, err := s.load(line.Attempt)
	if err != nil {
		t.Fatal(err)
	}
	if err := s.ObserveLate(t.Context(), line.Attempt, next); err != nil {
		t.Fatal(err)
	}
	s = NewStore(&homes.Homes{Usage: usagelog.New(files, nil)}, nil)
	got, err := s.load(line.Attempt)
	if err != nil {
		t.Fatal(err)
	}
	if *got.view.LastObservation.Counters.InputTokens != newTotal || !reflect.DeepEqual(got.view.RecordedCost, before.view.RecordedCost) || !reflect.DeepEqual(got.view.Counters, before.view.Counters) {
		t.Error("restart lost late snapshot or changed accounting")
	}
	month := filepath.Join(root, usagelog.Path(now))
	if err := os.Rename(month, month+".saved"); err != nil {
		t.Fatal(err)
	}
	if err := os.Mkdir(month, 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(root, "usage", "held"), nil, 0600); err != nil {
		t.Fatal(err)
	}
	if err := s.ObserveLate(t.Context(), line.Attempt, next); err == nil {
		t.Error("unsaved late observation acknowledged")
	}
	if after, err := s.load(line.Attempt); err != nil || !reflect.DeepEqual(after.view, got.view) {
		t.Error("refused observation changed view")
	}
	// A billed request counts exactly once even when neither usage destination works.
	t.Run("staging gap", func(t *testing.T) {
		ctx := t.Context()
		if err := s.ApplySessionBudget(seam.SessionBudgetUpdate{ConfigRevision: 1, BudgetTokens: 18, ObservedAt: now}); err != nil {
			t.Fatal(err)
		}
		a := unitAttribution("billed")
		a.ConversationID = "priced"
		if err := s.BeginAttempt(ctx, a); err != nil {
			t.Fatal(err)
		}
		if err := s.MarkEffect(ctx, a.AttemptID, seam.UsageEffect{}); err != nil {
			t.Fatal(err)
		}
		in, out, total := int64(10), int64(5), int64(15)
		if err := s.Observe(ctx, a.AttemptID, seam.UsageObservation{Source: "test", Scope: "request_cumulative", Complete: true,
			Counters: seam.UsageCounters{InputTokens: &in, OutputTokens: &out, TotalTokens: &total}}); err != nil {
			t.Fatal(err)
		}
		s.SetMoneyPolicyValuator(func(context.Context, []seam.UsageAttemptView) (seam.UsageValuationReply, error) {
			amount, currency := "1", "USD"
			return seam.UsageValuationReply{Attempts: []seam.UsageAttemptValuation{{State: seam.UsageValuationEstimated,
				Estimate: &seam.PricingEstimate{Amount: &amount, Currency: &currency}}}}, nil
		})
		var notified seam.OpaqueID
		s.SetAttemptChangeObserver(func(_ context.Context, id seam.OpaqueID) error { notified = id; return nil })
		result := seam.UsageAttemptResult{Outcome: "completed", FinishedAt: now}
		for pass := range 2 {
			err := s.FinishAttempt(ctx, a.AttemptID, result)
			var gap *usagelog.StagingError
			if pass == 0 && !errors.As(err, &gap) || pass == 1 && err != nil {
				t.Errorf("finish %d: %v", pass, err)
			}
			var spend int64
			for _, crossing := range s.SessionBudgetCrossings(ctx) {
				if crossing.Conversation == a.ConversationID {
					spend = crossing.Standing.Tokens
				}
			}
			if spend != total || notified != a.AttemptID {
				t.Errorf("finish %d: spend=%d want 15, notified=%q", pass, spend, notified)
			}
		}
	})
	next.ObservedAt = now.Add(time.Second)
	next.Counters.InputTokens = &oldTotal
	next.Complete = false
	if ok, _ := promoteLateObservation(view, next); ok {
		t.Fatal("incomplete event displaced complete observation")
	}
	next.Complete = true
	next.ProviderSession = &seam.ProviderSession{ProviderSessionID: "thread", ProviderTurnID: "other"}
	if ok, _ := promoteLateObservation(view, next); ok {
		t.Fatal("different turn displaced latest observation")
	}
	next.ProviderSession = session
	decreased := int64(99)
	next.Counters.InputTokens = &decreased
	if ok, cause := promoteLateObservation(view, next); ok || cause != "late_snapshot_counters_decreased" {
		t.Fatalf("decreasing thread counters displaced latest observation (cause %q)", cause)
	}
}
