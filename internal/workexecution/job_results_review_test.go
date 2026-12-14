package workexecution

import (
	"context"
	"errors"
	"sync"
	"testing"
	"time"

	"github.com/jeffpierce/gormlin/internal/seam"
)

// Review finding 1 (r_review): boot's deferred recovery (cmd/gormlin jobcomposition RecoverOutbox) claims an owed
// row while the executor's catch-up runs, so the catch-up skips it; the deferred read of its parent then fails
// for a transient reason. The executor must be owed a recovery retry, which delivers the result once the read
// succeeds, instead of leaving it retained until some later external trigger.
func TestBootDeferredRecoveryTransientParentReadArmsTheRetry(t *testing.T) {
	r := newRecoveryRig(t)
	r.add("plain", 5, plainJob)
	r.add("owed", 1, owedJob)
	r.failing["owed-000"] = 1
	ctx := context.Background()
	stop := r.store.ObserveQueuedResults(func() { r.e.owe(owed{jobs: true}, "job_result_queued", false) }) // executor_subscribe.go
	defer stop()
	var catchUp sync.Once
	if err := r.store.InstallResultObserver(func(ctx context.Context, chat seam.OpaqueID, ref string, since time.Time) (bool, error) {
		// The executor's catch-up runs while the deferred pass holds this job's claim.
		catchUp.Do(func() { r.e.recoverJobResults(ctx, 1) })
		return r.transcript(ctx, chat, ref, since)
	}); err != nil {
		t.Fatal(err)
	}
	out, err := r.store.RecoverOutbox(ctx)
	steps, reasons := r.e.wake.take()
	if steps.jobs {
		r.e.deliverJobResults(ctx, 1) // the pass the queued-result signal owes
	}
	armed := !r.e.retry.next().IsZero()
	t.Logf("deferred recovery: queued=%d unreadable=%d err=%v; parent reads=%d published=%v wake steps=%q (%s) recovery timer armed=%v",
		out.Queued, out.Unreadable, err, r.lookups["owed-000"], r.publishedCounts(), steps.names(), reasons, armed)
	if err != nil || out.Unreadable != 1 || out.Queued != 0 {
		t.Fatalf("deferred recovery queued=%d unreadable=%d err=%v; want the one transient parent-read failure", out.Queued, out.Unreadable, err)
	}
	if !armed {
		t.Fatal("a transient parent read in boot's deferred recovery armed no recovery retry: the owed result is stranded")
	}
	r.fire() // the read succeeds now
	if got := r.publishedCounts(); len(got) != 1 || got["job-result-owed-000"] != 1 {
		t.Errorf("published %v; want job-result-owed-000 once", got)
	}
	if passes, read := r.idleHour(); passes != 0 || read != 0 {
		t.Errorf("after delivery: %d recovery passes read %d jobs in an idle hour", passes, read)
	}
}

// failingPublisher refuses the first fails publications with a retryable error, then publishes as the rig does.
type failingPublisher struct {
	rigPublisher
	mu    *sync.Mutex
	fails *int
}

func (p failingPublisher) PublishJobResult(ctx context.Context, id seam.OpaqueID, revision uint64) (seam.JobResultPublication, error) {
	p.mu.Lock()
	fail := *p.fails > 0
	if fail {
		*p.fails--
	}
	p.mu.Unlock()
	if fail {
		return seam.JobResultPublication{}, errors.New("conversation inbox is busy")
	}
	return p.rigPublisher.PublishJobResult(ctx, id, revision)
}

// Review finding 2 (r_review): recovery logged its idle INFO before delivery, and a retryable publication
// failure then armed the retry. Idle is said once, when the pass ends with nothing armed.
func TestRetryablePublicationFailureLogsNoIdleUntilDelivered(t *testing.T) {
	r := newRecoveryRig(t)
	r.add("plain", 5, plainJob)
	r.add("owed", 1, owedJob)
	fails := 1
	r.e.jobPublisher = failingPublisher{rigPublisher: rigPublisher{r}, mu: &sync.Mutex{}, fails: &fails}
	r.pass() // boot catch-up: queued, publication refused
	armed := !r.e.retry.next().IsZero()
	t.Logf("after the refused publication: idle INFO count=%d, recovery timer armed=%v, published=%v", len(r.idleInfos()), armed, r.publishedCounts())
	if n := len(r.idleInfos()); n != 0 || !armed {
		t.Fatalf("idle INFO count=%d, recovery timer armed=%v; want no idle INFO and the retry armed", n, armed)
	}
	r.fire() // the clean pass
	t.Logf("after the clean pass: idle INFO count=%d, published=%v", len(r.idleInfos()), r.publishedCounts())
	if n := len(r.idleInfos()); n != 1 {
		t.Errorf("idle INFO count=%d after the clean pass; want exactly one", n)
	}
	if got := r.publishedCounts(); len(got) != 1 || got["job-result-owed-000"] != 1 {
		t.Errorf("published %v; want job-result-owed-000 once", got)
	}
	if passes, read := r.idleHour(); passes != 0 || read != 0 || len(r.idleInfos()) != 1 {
		t.Errorf("after delivery: %d passes read %d jobs; idle INFO count=%d", passes, read, len(r.idleInfos()))
	}
}
