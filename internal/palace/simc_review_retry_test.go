package palace

// simc_review_retry_test.go — the review of 35e97d803 (Prime ruling R2,
// gormlin_bugs:518): a failed automatic embedding retries by itself with
// backoff and, once the embedder is back, lands through the similarity write
// hook with no read. On 35e97d803 it does not compile (autoEmbedRetryBackoff is
// new); the behavior it pins did not exist there (auto_embed.go only ever ran
// "queued" jobs).

import (
	"context"

	"fmt"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

func simcCountLines(logs *simcLogBuffer, parts ...string) int {
	logs.mu.Lock()
	defer logs.mu.Unlock()
	n := 0
	for _, line := range strings.Split(logs.buf.String(), "\n") {
		all := true
		for _, part := range parts {
			all = all && strings.Contains(line, part)
		}
		if all {
			n++
		}
	}
	return n
}

// Coalesce notifications: the log, not the channel, holds the event count.
type retryTestLog struct {
	*simcLogBuffer
	changed chan struct{}
}

func (l *retryTestLog) Write(p []byte) (int, error) {
	n, err := l.simcLogBuffer.Write(p)
	select {
	case l.changed <- struct{}{}:
	default:
	}
	return n, err
}

// Jeff 2026-12-01 14:22/14:27 PT: an embedder outage while saves land is ONE
// WARN, each retry an INFO receipt, giving up ONE ERROR with the cause, and the
// first success afterwards one INFO recovered line that re-queues the stuck job.
func TestAutoEmbedOutageWarnsOnceGivesUpWithOneErrorThenRecovers(t *testing.T) {
	var up atomic.Bool
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.URL.Path == "/api/tags":
			fmt.Fprintf(w, `{"models":[{"name":"test-embed:latest","digest":"sha256:%s"}]}`, strings.Repeat("a", 64))
		case r.URL.Path == "/api/embed" && up.Load():
			fmt.Fprint(w, `{"model":"test-embed:latest","embeddings":[[0.6,0.8,0.0]]}`)
		default:
			http.Error(w, "embedder down", http.StatusServiceUnavailable)
		}
	}))
	defer server.Close()
	ctx := context.Background()
	logs := &simcLogBuffer{}
	events := &retryTestLog{logs, make(chan struct{}, 1)}
	store, err := Open(ctx, t.TempDir(), "main", slog.New(slog.NewJSONHandler(events, &slog.HandlerOptions{Level: slog.LevelDebug})))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = store.Close() })
	store.ConfigureEmbedding(EmbeddingConfig{Revision: 1, OllamaURL: server.URL, Model: "test-embed:latest", TimeoutSeconds: 5})
	owner := NewIndexService(ctx, store)
	defer owner.Close()
	stuck := similarityTestSaveMemory(t, store, "main", "save-stuck", "stuck")
	const retry = `"msg":"palace automatic embedding retry"`
	deadline := time.NewTimer(15 * time.Second)
	defer deadline.Stop()
	wait := func(message, outcome string, want int) {
		t.Helper()
		for simcCountLines(logs, message, `"outcome":"`+outcome+`"`) < want {
			select {
			case <-events.changed:
			case <-deadline.C:
				t.Fatalf("waiting for %s event %d", outcome, want)
			}
		}
	}
	// Fire each real timer only after it is armed. Age the outage before the
	// second retry so its failure crosses the production give-up threshold.
	for attempt := 1; attempt <= 2; attempt++ {
		wait(retry, "scheduled", attempt)
		owner.mu.Lock()
		r := owner.autoRetry["main"]
		if attempt == 2 {
			r.since = r.since.Add(-autoEmbedRetryGiveUp)
		}
		armed := r.timer != nil && r.timer.Reset(0)
		owner.mu.Unlock()
		if !armed {
			t.Fatalf("retry %d not armed", attempt)
		}
	}
	wait(retry, "gave_up", 1)
	owner.mu.Lock()
	r := owner.autoRetry["main"]
	stopped := r.gaveUp && r.timer == nil
	owner.mu.Unlock()
	if retries := simcCountLines(logs, retry, `"outcome":"requeued"`); !stopped || retries != 2 {
		t.Fatalf("want two retries and no armed timer after give-up; retries=%d stopped=%v", retries, stopped)
	}
	warns, errs := simcCountLines(logs, retry, `"level":"WARN"`), simcCountLines(logs, retry, `"level":"ERROR"`)
	if warns != 1 || errs != 1 || simcCountLines(logs, retry, `"level":"INFO"`, `"outcome":"scheduled"`) < 1 {
		t.Fatalf("outage logged %d WARN, %d ERROR (want 1 and 1) and no INFO retry receipts", warns, errs)
	}
	if simcCountLines(logs, retry, `"level":"ERROR"`, `"database":"main"`, `"stuck_jobs":1`) != 1 {
		t.Fatal("the give-up ERROR does not name the database and stuck_jobs=1")
	}
	if state, _ := autoEmbedState(store, stuck); state != "failed" {
		t.Fatalf("given-up job state %q, want failed", state)
	}
	up.Store(true)
	fresh := similarityTestSaveMemory(t, store, "main", "save-fresh", "fresh")
	wait(`"msg":"palace automatic embedding"`, "indexed", 2)
	for _, id := range []int64{fresh, stuck} {
		if state, cause := autoEmbedState(store, id); state != "indexed" {
			t.Fatalf("memory %d after recovery: %s (%s)", id, state, cause)
		}
	}
	if got := simcCountLines(logs, retry, `"level":"INFO"`, `"outcome":"recovered"`); got != 1 {
		t.Fatalf("recovered lines = %d, want 1", got)
	}
}
