package dag

import (
	"strings"

	"github.com/jeffpierce/gormlin/internal/seam"
)

func (f *retryFixture) pass(times int) *runDoc {
	f.t.Helper()
	for range times {
		if err := f.s.Reconcile(f.ctx, f.run); err != nil {
			f.t.Fatal(err)
		}
		if _, err := f.s.Advance(f.ctx, f.run, 2); err != nil && refusalCause(err) != reasonWorktreeAdd {
			f.t.Fatal(err)
		}
	}
	run, err := f.state()
	if err != nil {
		f.t.Fatal(err)
	}
	return run
}

func (f *retryFixture) checkouts() int {
	return strings.Count(f.logs.String(), "git worktree add failed")
}

func (f *retryFixture) plainRetry() {
	f.t.Helper()
	if out, err := f.s.QueuePlainRetry(f.ctx, seam.DAGTaskCommand{Endpoint: f.endpoint, CommandID: seam.NewOpaqueID(), Action: seam.DAGActionRetry, RunID: f.run, TaskID: "task"}); err != nil || out.Disposition != reasonRetryQueued {
		f.t.Fatalf("retry: %+v %v", out, err)
	}
}
