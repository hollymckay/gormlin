package palace

import ()

// autoEmbedState reads a saved memory's automatic embedding job state from the
// store, the same job record the save receipt reports.
func autoEmbedState(store *Store, id int64) (string, string) {
	store.mu.Lock()
	defer store.mu.Unlock()
	engine, err := store.readExistingEngineLocked("main")
	if err != nil {
		return "unreadable", err.Error()
	}
	job := engine.AutoEmbeds[id]
	return job.State, job.Cause
}
