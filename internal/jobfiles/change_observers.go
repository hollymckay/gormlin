package jobfiles

import (
	"sync"
	"sync/atomic"
)

// kindObservers are in-process owners that act when a job file changes (the DAG executor runs a pass when a
// run file is written, by any writer). They belong to the root, so a write through any wrapper of the same
// root reaches them.
type kindObservers struct {
	mu   sync.Mutex
	next int
	list atomic.Pointer[[]kindObserver]
}

type kindObserver struct {
	id int
	fn func(kind, jobID string)
}

// ObserveChanges registers fn to be told that a job file of a kind was written, moved or deleted, after the
// write is visible. kind is "" when a move or delete does not know it. fn runs on the writer's goroutine and
// must only record the change and return. The returned stop removes it.
func (s *Store) ObserveChanges(fn func(kind string)) (stop func()) {
	if fn == nil {
		return func() {}
	}
	return s.ObserveJobChanges(func(kind, _ string) { fn(kind) })
}

// ObserveJobChanges includes the affected ID; a kind-wide sidecar notice has no ID.
func (s *Store) ObserveJobChanges(fn func(kind, jobID string)) (stop func()) {
	if s == nil || s.rootAuthority == nil || fn == nil {
		return func() {}
	}
	o := &s.rootAuthority.observers
	o.mu.Lock()
	o.next++
	id := o.next
	var current []kindObserver
	if p := o.list.Load(); p != nil {
		current = *p
	}
	next := append(append(make([]kindObserver, 0, len(current)+1), current...), kindObserver{id: id, fn: fn})
	o.list.Store(&next)
	o.mu.Unlock()
	var once sync.Once
	return func() {
		once.Do(func() {
			o.mu.Lock()
			defer o.mu.Unlock()
			var current []kindObserver
			if p := o.list.Load(); p != nil {
				current = *p
			}
			kept := make([]kindObserver, 0, len(current))
			for _, k := range current {
				if k.id != id {
					kept = append(kept, k)
				}
			}
			o.list.Store(&kept)
		})
	}
}

func (o *kindObservers) notify(kind, jobID string) {
	if p := o.list.Load(); p != nil {
		for _, k := range *p {
			k.fn(kind, jobID)
		}
	}
}
