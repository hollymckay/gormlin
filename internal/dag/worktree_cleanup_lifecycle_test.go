package dag

import (
	"context"

	"sync"

	"github.com/jeffpierce/gormlin/internal/seam"
)

type cleanupReviewGate bool

func (g cleanupReviewGate) CanCleanupWorktree(context.Context, seam.OpaqueID, seam.OpaqueID, seam.OpaqueID, seam.OpaqueID, string) (bool, error) {
	return bool(g), nil
}

// cleanupActivityReader is the command-admission authority as the sweep sees
// it. A plain read reports nothing: the sweep must decide from the snapshot it
// takes while holding the fence. fences records every fence taken and whether it
// is still held, so tests can assert what the removal ran under.
type cleanupActivityReader struct {
	jobs    []seam.CommandJobActivity
	err     error
	fences  *cleanupFences
	onFence func() // runs as the fence is taken, where a racing writer would land
}

type cleanupFences struct {
	mu       sync.Mutex
	acquired []string
	held     int
}

func (f *cleanupFences) heldNow() int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.held
}

func (r cleanupActivityReader) ReadActiveCommandJobs(context.Context) (seam.CommandJobActivitySnapshot, error) {
	return seam.CommandJobActivitySnapshot{Available: true}, r.err
}

func (r cleanupActivityReader) FenceCommandWorkdir(_ context.Context, path string) (seam.CommandJobActivitySnapshot, func(), error) {
	if r.err != nil {
		return seam.CommandJobActivitySnapshot{}, func() {}, r.err
	}
	if r.fences != nil {
		r.fences.mu.Lock()
		r.fences.acquired, r.fences.held = append(r.fences.acquired, path), r.fences.held+1
		r.fences.mu.Unlock()
	}
	if r.onFence != nil {
		r.onFence()
	}
	return seam.CommandJobActivitySnapshot{Jobs: r.jobs, Available: true}, func() {
		if r.fences != nil {
			r.fences.mu.Lock()
			r.fences.held--
			r.fences.mu.Unlock()
		}
	}, nil
}
