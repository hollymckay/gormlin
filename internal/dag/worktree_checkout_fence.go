package dag

import (
	"context"
	"errors"
	"os"
	"sync"

	"github.com/jeffpierce/gormlin/internal/gitworktree"
)

// checkoutFence orders DAG run creation against the startup sweep's removal of a
// worker checkout. A run whose workspace (and so recorded git base) lies inside
// a worker checkout is "claimed" from before it is read until it is saved; the
// sweep marks a checkout "removing" only when no claim is open, and run creation
// refuses a checkout that is being removed.
type checkoutFence struct {
	mu       sync.Mutex
	claims   map[string]int
	removing map[string]bool
}

// claimCheckout is taken by run creation for the workspace the new run keeps.
// It returns a release func; a workspace outside any worker checkout costs nothing.
func (s *Store) claimCheckout(ctx context.Context, workspace string) (func(), error) {
	root, err := gitworktree.RootFor(s.homes.Files.Root())
	if err != nil {
		return func() {}, nil // no worktrees root: no checkout there can be swept either
	}
	key := checkoutKey(root, workspace)
	if key == "" {
		return func() {}, nil
	}
	f := &s.checkouts
	f.mu.Lock()
	if f.removing[key] {
		f.mu.Unlock()
		s.log.WarnContext(ctx, "DAG create refused: its workspace is a worker checkout the startup sweep is removing", "module", "dag",
			"workspace", workspace, "cause", "worker_checkout_being_removed", "effect", "no run created; retry once the host has finished starting")
		return nil, invalid("workspace_checkout_being_removed", "The workspace is a worker checkout that is being cleaned up. Retry in a moment.")
	}
	if f.claims == nil {
		f.claims = map[string]int{}
	}
	f.claims[key]++
	f.mu.Unlock()
	release := func() {
		f.mu.Lock()
		defer f.mu.Unlock()
		if f.claims[key]--; f.claims[key] <= 0 {
			delete(f.claims, key)
		}
	}
	// The workspace was read before this claim, so the sweep may have removed the
	// checkout in between (its "removing" mark is gone once it is done). From the
	// claim on the sweep cannot start removing it, so a folder that is missing now
	// is stale for good: refuse, rather than save a run whose workspace is gone.
	if _, statErr := os.Stat(workspace); statErr != nil {
		release()
		if errors.Is(statErr, os.ErrNotExist) {
			s.log.WarnContext(ctx, "DAG create refused: its workspace is a worker checkout that no longer exists", "module", "dag",
				"workspace", workspace, "cause", "worker_checkout_removed", "effect", "no run created; the conversation's workspace points at a checkout the startup sweep already removed")
			return nil, invalid("workspace_checkout_removed", "The workspace is a worker checkout that has been cleaned up and no longer exists. Choose another workspace.")
		}
		s.log.WarnContext(ctx, "DAG create refused: its workspace checkout cannot be read", "module", "dag",
			"workspace", workspace, "cause", "worker_checkout_unreadable", "stat_error", statErr.Error(), "effect", "no run created")
		return nil, invalid("workspace_checkout_unreadable", "The workspace is a worker checkout that cannot be read.")
	}
	return release, nil
}

// beginCheckoutRemoval marks the checkout at path as being removed. It reports
// false, with the reason, when a run creation holds a claim on it.
func (s *Store) beginCheckoutRemoval(path string) (end func(), cause string) {
	root, err := gitworktree.RootFor(s.homes.Files.Root())
	if err != nil {
		return nil, "worktrees_root_unavailable"
	}
	key := checkoutKey(root, path)
	if key == "" {
		return nil, "path_not_a_worker_checkout"
	}
	f := &s.checkouts
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.claims[key] > 0 {
		return nil, "run_create_in_progress_for_checkout"
	}
	if f.removing == nil {
		f.removing = map[string]bool{}
	}
	f.removing[key] = true
	return func() {
		f.mu.Lock()
		defer f.mu.Unlock()
		delete(f.removing, key)
	}, ""
}
