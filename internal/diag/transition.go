package diag

import (
	"context"
	"log/slog"
	"sync"

	"github.com/jeffpierce/gormlin/internal/seam"
)

// DefaultTransitionBound is the number of failing keys a zero-value Transition
// tracks at once.
const DefaultTransitionBound = 4096

// Transition is the one repeat rule for a failure that can recur in a loop: the
// first failure under a key logs at the level the caller gives (WARN or
// ERROR), repeats of the same cause log at DEBUG with a repeat count, a changed
// cause starts a new episode at the given level, and the first success after a
// failure logs INFO with recovered=true and the repeat count. A Transition
// that is never recovered is a warn-once. The zero value is ready to use and
// safe for concurrent use; each Transition keeps its own state.
//
// At most the bound number of keys are tracked. When the bound is reached the
// Transition logs one WARN naming the bound and from then on logs failures of
// untracked keys at the caller's level (the loud side) until a tracked key
// recovers and frees a slot.
type Transition struct {
	mu       sync.Mutex
	bound    int
	episodes map[string]*episode
	full     bool // the bound-reached WARN is out and no slot has freed since
}

type episode struct {
	cause   string
	repeats int
}

// NewTransition returns a Transition that tracks at most bound failing keys.
func NewTransition(bound int) *Transition { return &Transition{bound: bound} }

// Fail reports one failure under key. cause identifies the episode (empty when
// the key has only one); it is not logged, so attrs carry it. Fail adds
// "prior_cause" when the cause changed and "repeat" on a repeat.
func (t *Transition) Fail(log *slog.Logger, level slog.Level, key, cause, msg string, attrs ...any) {
	t.FailRepeat(log, level, slog.LevelDebug, key, cause, msg, attrs...)
}

// FailRepeat is Fail with the level that repeats of the same cause log at.
func (t *Transition) FailRepeat(log *slog.Logger, level, repeatLevel slog.Level, key, cause, msg string, attrs ...any) {
	repeat, prior, tracked, boundHit := t.record(key, cause)
	ctx := context.Background()
	if boundHit {
		log.Log(ctx, slog.LevelWarn, "diag.transition_bound_reached", "module", string(seam.ModuleDiag), "bound", t.limit(), "key", key,
			"effect", "failures of keys beyond the bound log at their full level every time until a tracked key recovers")
	}
	switch {
	case !tracked:
		log.Log(ctx, level, msg, attrs...)
	case repeat > 0:
		log.Log(ctx, repeatLevel, msg, append(attrs, "repeat", repeat)...)
	default:
		if prior != "" {
			attrs = append(attrs, "prior_cause", prior)
		}
		log.Log(ctx, level, msg, attrs...)
	}
}

// Recover reports a success under key. It logs INFO and returns true only when
// key was failing; otherwise it is silent.
func (t *Transition) Recover(log *slog.Logger, key, msg string, attrs ...any) bool {
	t.mu.Lock()
	ep, failing := t.episodes[key]
	delete(t.episodes, key)
	if failing {
		t.full = false
	}
	t.mu.Unlock()
	if !failing {
		return false
	}
	attrs = append(attrs, "receipt", true, "recovered", true, "repeats", ep.repeats)
	if ep.cause != "" {
		attrs = append(attrs, "prior_cause", ep.cause)
	}
	log.Log(context.Background(), slog.LevelInfo, msg, attrs...)
	return true
}

// Clear ends key's episode without logging, for callers that report the end
// some other way.
func (t *Transition) Clear(key string) {
	t.mu.Lock()
	if _, ok := t.episodes[key]; ok {
		delete(t.episodes, key)
		t.full = false
	}
	t.mu.Unlock()
}

// record updates key's episode and returns the repeat count (0 for a first
// failure or a changed cause), the prior cause when it changed, whether key is
// tracked, and whether this call reached the bound for the first time.
func (t *Transition) record(key, cause string) (repeat int, prior string, tracked, boundHit bool) {
	t.mu.Lock()
	defer t.mu.Unlock()
	if ep, ok := t.episodes[key]; ok {
		if ep.cause == cause {
			ep.repeats++
			return ep.repeats, "", true, false
		}
		prior, ep.cause, ep.repeats = ep.cause, cause, 0
		return 0, prior, true, false
	}
	if len(t.episodes) >= t.limitLocked() {
		boundHit, t.full = !t.full, true
		return 0, "", false, boundHit
	}
	if t.episodes == nil {
		t.episodes = map[string]*episode{}
	}
	t.episodes[key] = &episode{cause: cause}
	return 0, "", true, false
}

func (t *Transition) limit() int {
	t.mu.Lock()
	defer t.mu.Unlock()
	return t.limitLocked()
}

func (t *Transition) limitLocked() int {
	if t.bound > 0 {
		return t.bound
	}
	return DefaultTransitionBound
}
