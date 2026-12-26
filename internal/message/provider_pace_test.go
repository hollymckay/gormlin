package message

import (
	"context"

	"io"
	"log/slog"
	"testing"
	"time"

	"github.com/jeffpierce/gormlin/internal/seam"
)

// TestProviderPaceAllowsConcurrentRequestsOnSameAccount protects the project lead's
// 2026-09-24 ruling removing the one-request-per-account single-flight lock:
// a parent agent streaming a long response must not starve its own child (or
// a second chat, heartbeat, DAG worker) on the same account into account_busy.
func TestProviderPaceAllowsConcurrentRequestsOnSameAccount(t *testing.T) {
	p := newProviderPacer(0)
	a := &Authority{requestPacer: p, log: slog.New(slog.NewTextHandler(io.Discard, nil))}
	key := seam.BindingCoordinate{AccountID: "account-a", RouteInstanceID: "route-1"}
	entered := make(chan struct{}, 2)
	gate := make(chan struct{})
	adapter := &fakeAdapter{behavior: func(context.Context, seam.DispatchRequest, seam.StreamSink) (seam.DispatchOutcome, error) {
		entered <- struct{}{}
		<-gate
		return seam.DispatchOutcome{}, nil
	}}
	done := make(chan error, 2)
	for i := 0; i < 2; i++ {
		go func() {
			_, err := a.dispatchWithUsage(context.Background(), &dispatchJob{op: &opState{}}, adapter, seam.DispatchRequest{Binding: key}, nil)
			done <- err
		}()
	}
	for i := 0; i < 2; i++ {
		select {
		case <-entered:
		case <-time.After(2 * time.Second):
			close(gate)
			t.Fatalf("only %d of 2 same-account requests reached the provider while the other was in flight", i)
		}
	}
	close(gate)
	for i := 0; i < 2; i++ {
		if err := <-done; err != nil {
			t.Fatalf("concurrent same-account request failed: %v", err)
		}
	}
}
