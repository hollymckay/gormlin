package main

import (
	"context"
	"errors"
	"fmt"
	"testing"
	"time"

	cef "github.com/jeffpierce/gormlin/internal/browser/cef"
)

func TestRestoreHideRetirementAtWait(t *testing.T) {
	live := context.Background()
	canceled, cancel := context.WithCancel(live)
	cancel()
	expired, stop := context.WithDeadline(live, time.Time{})
	defer stop()
	gone := fmt.Errorf("native key: %w", cef.ErrCloseTargetGone)
	// Dispatch claims execution before checking the token. The guard can
	// refuse it without ever starting the visibility effect.
	refusal := func(err error) cef.DispatchObservation {
		return cef.DispatchObservation{ExecutionClaimed: true, Settled: true, Error: err}
	}
	started := refusal(gone)
	started.EffectStarted = true
	interrupted := &cef.DispatchError{Code: "effect_interrupted", Cause: context.DeadlineExceeded}
	unrelated := errors.New("visibility unavailable")
	for _, tc := range []struct {
		name    string
		ctx     context.Context
		o       cef.DispatchObservation
		retired bool
		want    error
	}{
		{"retired after enqueue", live, refusal(gone), true, nil},
		{"no exact close record", live, refusal(gone), false, gone},
		{"unsettled waiter", live, cef.DispatchObservation{ExecutionClaimed: true}, true, interrupted},
		{"effect started", live, started, true, gone},
		{"selection changed", live, refusal(errRestoreSelectionSuperseded), true, errRestoreSelectionSuperseded},
		{"unrelated refusal", live, refusal(unrelated), true, unrelated},
		{"ticket canceled", live, refusal(context.Canceled), true, context.Canceled},
		{"ticket deadline", live, refusal(context.DeadlineExceeded), true, context.DeadlineExceeded},
		{"caller canceled", canceled, refusal(gone), true, context.Canceled},
		{"caller expired", expired, refusal(gone), true, context.DeadlineExceeded},
	} {
		t.Run(tc.name, func(t *testing.T) {
			waitErr := tc.o.Error
			if !tc.o.Settled {
				waitErr = interrupted
			}
			if got := restoreHideWaitError(tc.ctx, tc.o, waitErr, tc.retired); got != tc.want {
				t.Fatalf("hide failure = %v, want %v", got, tc.want)
			}
		})
	}
}

func TestRestoreHideRetryAfterQueuedCancellation(t *testing.T) {
	fresh := context.Background()
	canceled, cancel := context.WithCancel(fresh)
	cancel()
	expired, stop := context.WithDeadline(fresh, time.Time{})
	defer stop()
	var host cef.Host
	for _, prior := range []context.Context{canceled, expired} {
		// Dispatch refuses synchronously before touching the native queue.
		ticket := host.Dispatch(prior, cef.DispatchContent, nil, func() error { return nil })
		o, err := ticket.Wait(fresh)
		if !o.Settled || o.EffectStarted || !errors.Is(err, prior.Err()) {
			t.Fatalf("expected settled before-start cancellation, got %+v, %v", o, err)
		}
		for _, retired := range []bool{true, false} {
			if !retryRestoreHide(fresh, ticket, retired) {
				t.Errorf("fresh retry retained prior %v (retired=%t)", err, retired)
			}
			if retryRestoreHide(prior, ticket, retired) {
				t.Errorf("canceled retry discarded ticket (retired=%t)", retired)
			}
		}
	}
	if retryRestoreHide(fresh, &cef.DispatchTicket{}, true) {
		t.Fatal("retirement discarded an unsettled hide")
	}
	if retryRestoreHide(fresh, host.Dispatch(fresh, cef.DispatchContent, nil, nil), true) {
		t.Fatal("retirement discarded a host failure unrelated to cancellation")
	}
}
