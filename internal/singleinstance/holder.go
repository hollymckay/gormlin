package singleinstance

import (
	"context"
	"errors"
	"log/slog"
	"sync"
	"sync/atomic"
	"time"
)

// activationBuffer bounds queued activations. A human clicking toasts cannot
// outrun this; a stuck consumer drops with a logged cause rather than blocking
// the listener, because a blocked listener would also block Close.
const activationBuffer = 16

// Holder is this process's single-instance standing for one data root.
//
// It is constructed by Acquire. A primary owns the OS objects and publishes
// forwarded activations on Activations(). A secondary owns nothing and its
// Activations channel stays empty; the caller forwards with Forward and exits.
type Holder struct {
	names Names
	role  Role
	log   *slog.Logger

	// staleSocketRemoved records that a primary claim on macOS/Linux found
	// and removed its previous owner's activation socket.
	staleSocketRemoved bool

	// acquiredAt is when a primary claim succeeded (stampAcquired).
	acquiredAt time.Time

	activations chan string

	deliveryMu sync.RWMutex
	childrenMu sync.Mutex
	children   map[string]*Holder
	closed     atomic.Bool

	// shuttingDown is set by the host once it has decided to quit; forwards that
	// arrive then get the typed shutting_down reply instead of an ack for work
	// nobody will do. shutdownReplies counts them so only the first is INFO.
	shuttingDown      atomic.Bool
	leaveQuestionOpen atomic.Bool // a page of the quitting host asks the person Leave or Stay
	shutdownReplies   atomic.Int64
	closeOnce         sync.Once
	closeErr          error
	stopListener      func() error
	release           func() error
	prepareRoot       func() error
	prepareStage      func(string) error
	stop              chan struct{}
	stopped           sync.WaitGroup
}

// Role reports the observed standing: primary, secondary, or unsupported.
func (h *Holder) Role() Role {
	if h == nil {
		return RoleUnsupported
	}
	return h.role
}

// Primary reports whether this process owns the data root.
func (h *Holder) Primary() bool { return h != nil && h.role == RolePrimary }

// StaleSocketRemoved reports whether this primary claim removed an activation
// socket left by a previous owner of the profile. The claim holds the root
// lock, so that owner exited without releasing it: a crash, a kill, or a force
// quit. Acquire runs before the log file opens; boot reports this afterwards.
func (h *Holder) StaleSocketRemoved() bool { return h != nil && h.staleSocketRemoved }

// Names returns the exact OS object names this holder used.
func (h *Holder) Names() Names {
	if h == nil {
		return Names{}
	}
	return h.names
}

// Activations delivers each activation payload forwarded by a secondary
// process, in arrival order. It is nil-safe and never closed while the holder
// lives, so a consumer select can own it for the whole process lifetime.
func (h *Holder) Activations() <-chan string {
	if h == nil || h.activations == nil {
		// A closed channel keeps a consumer's select honest instead of blocking
		// it forever on a capability this host does not have.
		empty := make(chan string)
		close(empty)
		return empty
	}
	return h.activations
}

// Receipt is the durable log payload for this holder's standing.
func (h *Holder) Receipt() []any {
	if h == nil {
		return []any{"module", "singleinstance", "receipt", true, "role", string(RoleUnsupported)}
	}
	return []any{"module", "singleinstance", "receipt", true, "role", string(h.role),
		"root_key", h.names.Key, "mutex", h.names.Mutex, "pipe", h.names.Pipe, "accepts_window_activation", h.activations != nil}
}

// SetShuttingDown records that the host has decided to quit (true) or that the
// quit was declined and the host is staying (false). While set, a forwarded
// activation is answered with the typed shutting_down reply and not delivered.
// Nil-safe.
func (h *Holder) SetShuttingDown(on bool) {
	if h == nil {
		return
	}
	if h.shuttingDown.Swap(on) != on {
		h.shutdownReplies.Store(0)
		if h.log == nil {
			return
		}
		h.log.Info("single instance shutdown state changed", "module", "singleinstance", "receipt", true,
			"root_key", h.names.Key, "shutting_down", on)
	}
}

// SetLeaveQuestionOpen records whether the quit waits for the person's Leave or
// Stay, for probeReply. Nil-safe.
func (h *Holder) SetLeaveQuestionOpen(on bool) {
	if h != nil {
		h.leaveQuestionOpen.Store(on)
	}
}

// probeReply answers a probe with what the host is doing. A launch that waits
// for the root learns from it that the person is still being asked, and that
// the person chose Stay.
func (h *Holder) probeReply() string {
	switch {
	case !h.shuttingDown.Load():
		return ackPayload
	case h.leaveQuestionOpen.Load():
		return leaveQuestionPayload
	}
	return shuttingDownPayload
}

// shutdownReply reports whether a forward must be refused because the host is
// quitting. It logs the refusal (first one INFO, repeats DEBUG: a waiting
// second launch polls).
func (h *Holder) shutdownReply(payloadBytes int) bool {
	if h == nil || !h.shuttingDown.Load() {
		return false
	}
	if h.log == nil {
		return true
	}
	level := slog.LevelDebug
	if h.shutdownReplies.Add(1) == 1 {
		level = slog.LevelInfo
	}
	h.log.Log(context.Background(), level, "single instance forward refused: shutting down", "module", "singleinstance",
		"root_key", h.names.Key, "payload_bytes", payloadBytes, "ack", shuttingDownPayload,
		"effect", "activation_not_delivered_the_forwarder_waits_for_the_root_to_be_released")
	return true
}

// Close releases the OS objects and stops the listener. It is idempotent and
// safe on a nil or secondary holder.
func (h *Holder) Close() error {
	if h == nil {
		return nil
	}
	h.closeOnce.Do(func() {
		h.deliveryMu.Lock()
		h.closed.Store(true)
		if h.stop != nil {
			close(h.stop)
		}
		h.deliveryMu.Unlock()
		if h.stopListener != nil {
			h.closeErr = errors.Join(h.closeErr, h.stopListener())
		}
		h.closeErr = errors.Join(h.closeErr, h.closeChildren())
		if h.release != nil {
			h.closeErr = errors.Join(h.closeErr, h.release())
		}
		h.stopped.Wait()
	})
	return h.closeErr
}

// deliver publishes one activation payload. A full buffer is a dropped
// activation with a named cause, never a blocked listener.
func (h *Holder) deliver(payload string) bool {
	if h == nil {
		return false
	}
	h.deliveryMu.RLock()
	defer h.deliveryMu.RUnlock()
	if h.closed.Load() {
		return false
	}
	if h.activations == nil {
		h.log.Warn("singleinstance activation refused", "module", "singleinstance", "receipt", true,
			"root_key", h.names.Key, "cause", "writer_has_no_window",
			"effect", "launch_not_delivered_stop_the_nonwindow_writer_before_opening_a_window")
		return false
	}
	select {
	case h.activations <- payload:
		return true
	default:
		h.log.Warn("singleinstance activation dropped", "effect", "the second launch's request is dropped and this instance is not brought forward", "module", "singleinstance",
			"root_key", h.names.Key, "error_type", "activation_queue_full",
			"queue_capacity", activationBuffer)
		return false
	}
}

// OwnsRoot verifies a live primary claim for the resolved directory identity.
// Adoption uses it before mutation and publication; a closed or secondary
// holder cannot authorize replacing a profile.
func (h *Holder) OwnsRoot(root string) bool {
	if !h.Primary() || h.closed.Load() {
		return false
	}
	resolved, err := ResolveRoot(root)
	return err == nil && h.names.Key == NamesFor(resolved).Key
}

// PrepareRoot requalifies the published directory against previous releases'
// inode-local lock after adoption and before any runtime writer opens it.
func (h *Holder) PrepareRoot(root string) error {
	if !h.OwnsRoot(root) {
		return errors.New("singleinstance: profile ownership is not held")
	}
	if h.prepareRoot != nil {
		return h.prepareRoot()
	}
	return nil
}

// LegacyLockFilename is process-owned coordination, never profile content.
const LegacyLockFilename = ".gormlin-singleinstance.lock"

// PrepareAdoptionStage holds the future published inode's legacy claim before
// atomic rename, so an older executable cannot win a publication-to-open gap.
func (h *Holder) PrepareAdoptionStage(target, stage string) error {
	if !h.OwnsRoot(target) {
		return errors.New("singleinstance: adoption target ownership is not held")
	}
	if h.prepareStage != nil {
		return h.prepareStage(stage)
	}
	return nil
}
