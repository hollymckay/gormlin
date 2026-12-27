package singleinstance

import (
	"log/slog"
	"time"
)

// Acquire claims the data for a windowed host and accepts its activations.
func Acquire(root string, log *slog.Logger) (*Holder, error) {
	return stampAcquired(acquire(root, log, true))
}

// AcquireWriter uses the same exclusive claim without promising a window.
// Its listener refuses activations rather than acknowledging undeliverable work.
func AcquireWriter(root string, log *slog.Logger) (*Holder, error) {
	return stampAcquired(acquire(root, log, false))
}

// AcquireLock uses the same exclusive claim and opens no activation socket or
// named pipe: a second launch for the root fails instead of being answered.
// The lock lies in lockDir, which the caller chooses outside the root; Windows ignores it.
func AcquireLock(root, lockDir string, log *slog.Logger) (*Holder, error) {
	return stampAcquired(acquireLockOnly(root, lockDir, log))
}

// stampAcquired records when a primary claim succeeded. Every earlier owner
// of this root had released it by then (it holds ownership through its last
// log flush), so its records are all older than this instant.
func stampAcquired(h *Holder, err error) (*Holder, error) {
	if h != nil && h.role == RolePrimary {
		h.acquiredAt = time.Now().UTC()
	}
	return h, err
}

// AcquiredAt is when this primary claim succeeded; zero for a secondary,
// an unsupported holder, or nil.
func (h *Holder) AcquiredAt() time.Time {
	if h == nil {
		return time.Time{}
	}
	return h.acquiredAt
}

func activationQueue(window bool) chan string {
	if !window {
		return nil
	}
	return make(chan string, activationBuffer)
}
