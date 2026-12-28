package onboardinglocal

import (
	"context"
	"errors"
	"testing"
)

// On a Mac the installer keeps its staging folder reserved for the disk image's detach
// while it runs codesign, sw_vers and plutil. After each of them the owner used to retry
// that reservation: nothing was detached, but the status was saved again in the
// background, and the next step met that write and refused itself ("install_staging_failed",
// GitHub's Mac, run 52228913798).
func TestInstallerStepStartsNoRetryOfItsOwnReservedCleanup(t *testing.T) {
	manager, _, _, _ := setupSyntheticManager(t)
	scope, err := manager.ensureStateDelivery().TryReserve("installer-step")
	if err != nil {
		t.Fatal(err)
	}
	defer scope.Release()
	op := &operation{kind: "embedding_setup", stateScope: scope}
	detached := 0
	token, err := manager.reserveRetainedPathCleanup(op, "/staging", func() error { detached++; return errors.New("still mounted") })
	if err != nil {
		t.Fatal(err)
	}
	if !manager.retryRetainedPathsFor(context.Background(), op) {
		t.Fatal("a cleanup whose effect is still running was retried")
	}
	if err := manager.finishRetainedPathCleanup(token, true); err != nil {
		t.Fatal(err)
	}
	if manager.retryRetainedPathsFor(context.Background(), op) {
		t.Fatal("a cleanup that is owed was not retried")
	}
	manager.mu.Lock()
	delete(manager.retainedPaths, "/staging")
	delete(manager.pathCleanup, "/staging")
	delete(manager.retainedPathLocks, "/staging")
	manager.mu.Unlock()
	if detached != 0 {
		t.Fatalf("the detach ran %d times without an observed staging folder", detached)
	}
}
