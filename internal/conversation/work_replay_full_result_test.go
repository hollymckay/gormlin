package conversation

import (
	"testing"
)

// dropProcessChildState ends this process's child assignment state for the
// store's data root, as a restart does. Child state is owned per data root, so
// a new Store on the same root otherwise keeps the earlier load and its
// boot-loaded origin set.
func dropProcessChildState(t *testing.T, s *Store) {
	t.Helper()
	root, err := s.childCapturePendingRoot()
	if err != nil {
		t.Fatal(err)
	}
	childStates.mu.Lock()
	state := childStates.byRoot[root]
	delete(childStates.byRoot, root)
	for store, candidate := range childStates.byStore {
		if store == s || candidate == state {
			delete(childStates.byStore, store)
		}
	}
	childStates.mu.Unlock()
}
