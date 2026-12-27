package main

import (
	"context"
	"errors"
	"sync"
	"time"

	cef "github.com/jeffpierce/gormlin/internal/browser/cef"
	"github.com/jeffpierce/gormlin/internal/browser/library"
)

type browserClosePreparationObservation struct {
	Ready            bool
	Attempt          cef.ShutdownIdentity
	SessionRevision  library.SessionRevision
	SecureGeneration cef.SecureGeneration
	Error            error
}
type browserClosePreparation struct {
	mu            sync.Mutex
	attempt       *cef.ShutdownAttempt
	declined      bool          // protected by browserPersistenceState.mu
	declinedDone  chan struct{} // exact attempt's permanent observer stop, closed with declined
	snapshot      library.Snapshot
	originalError error // first failure is retained even when a retry advances current state
	observation   browserClosePreparationObservation
	changed       chan struct{}
	join          *browserWriterJoin
}

func (p *browserClosePreparation) Observe() (browserClosePreparationObservation, <-chan struct{}) {
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.observation, p.changed
}
func (p *browserClosePreparation) Wait(ctx context.Context) (browserClosePreparationObservation, error) {
	for {
		o, changed := p.Observe()
		if o.Ready || o.Error != nil {
			return o, o.Error
		}
		select {
		case <-ctx.Done():
			return o, ctx.Err()
		case <-changed:
		}
	}
}
func (p *browserClosePreparation) notifyLocked() { close(p.changed); p.changed = make(chan struct{}) }

func (b *browserWiring) PrepareClose(attempt *cef.ShutdownAttempt) (*browserClosePreparation, error) {
	if b.adapter == nil || b.adapter.host == nil {
		return nil, errors.New("browser close host unavailable")
	}
	if err := b.adapter.host.ValidateShutdownAttempt(attempt); err != nil {
		return nil, err
	}
	b.librarySaveMu.Lock()
	defer b.librarySaveMu.Unlock()
	b.persistence.mu.Lock()
	if old := b.persistence.preparation; old != nil && !old.declined {
		b.persistence.mu.Unlock()
		if old.attempt != attempt {
			return nil, errors.New("another browser close preparation is retained")
		}
		o, _ := old.Observe()
		if o.Error != nil {
			return old, b.retryPreparedSession(old)
		}
		return old, o.Error
	}
	p := &browserClosePreparation{attempt: attempt, changed: make(chan struct{}), declinedDone: make(chan struct{}), observation: browserClosePreparationObservation{Attempt: attempt.Identity()}}
	b.persistence.preparation = p
	b.persistence.mu.Unlock()
	snapshot, keys := b.captureSession(b.configuredHomepage())
	var partialStartup bool
	p.snapshot, partialStartup = b.startupRestartSnapshot(snapshot, keys)
	var err error
	if b.libraryStore == nil {
		err = errors.New("browser session persistence unavailable")
	} else {
		var revision library.SessionRevision
		revision, err = b.libraryStore.QueueSession(context.Background(), p.snapshot)
		if partialStartup {
			// This is the complete logical restart intent, not the half-restored
			// native projection. It is safe to drain even when Start is paused.
			b.libraryStore.BeginTabPersistence()
		}
		p.mu.Lock()
		p.observation.SessionRevision = revision
		p.mu.Unlock()
	}
	p.mu.Lock()
	p.observation.Error, p.originalError = err, err
	p.notifyLocked()
	p.mu.Unlock()
	b.startBrowserSettlement(func() { b.prepareSecureClose(p) })
	return p, err
}

// closeSaved reports that this quit's session is on disk and its writers have ended.
func (b *browserWiring) closeSaved() bool {
	b.persistence.mu.Lock()
	p := b.persistence.preparation
	b.persistence.mu.Unlock()
	if p == nil {
		return false
	}
	p.mu.Lock()
	join := p.join
	p.mu.Unlock()
	if join == nil {
		return false
	}
	o, _ := join.Observe()
	return o.Ready
}

// saveSessionNow writes this quit's session, captured now if the quit had not come that far, within lastSaveBound.
func (b *browserWiring) saveSessionNow(attempt *cef.ShutdownAttempt) error {
	ctx, cancel := context.WithTimeout(context.Background(), lastSaveBound)
	defer cancel()
	done := make(chan error, 1)
	go func() {
		p, err := b.PrepareClose(attempt)
		if err == nil {
			o, _ := p.Observe()
			_, err = b.libraryStore.FlushSession(ctx, o.SessionRevision)
		}
		done <- err
	}()
	select {
	case err := <-done:
		return err
	case <-ctx.Done():
		return ctx.Err()
	}
}

// Caller serializes through librarySaveMu. Retry reuses this exact immutable
// restart intent and attempt, never a fresh capture of already-closed tabs.
func (b *browserWiring) retryPreparedSession(p *browserClosePreparation) error {
	b.persistence.mu.Lock()
	current := b.persistence.preparation == p && !p.declined
	b.persistence.mu.Unlock()
	if !current {
		return errors.New("browser close preparation changed")
	}
	var err error
	var revision library.SessionRevision
	if b.libraryStore == nil {
		err = errors.New("browser session persistence unavailable")
	} else {
		_ = b.libraryStore.RetrySessionSave() // may reopen the same known file authority
		revision, err = b.libraryStore.QueueSession(context.Background(), p.snapshot)
	}
	p.mu.Lock()
	p.observation.SessionRevision, p.observation.Error = revision, err
	if p.originalError == nil && err != nil {
		p.originalError = err
	}
	p.notifyLocked()
	p.mu.Unlock()
	if err == nil {
		b.startBrowserSettlement(func() { _, _ = b.libraryStore.FlushSession(context.Background(), revision) })
	}
	b.postState()
	return err
}

func (b *browserWiring) prepareSecureClose(p *browserClosePreparation) {
	s := &b.secure
	for {
		b.persistence.mu.Lock()
		current := b.persistence.preparation == p && !p.declined
		b.persistence.mu.Unlock()
		if !current {
			p.mu.Lock()
			p.observation.Error = errors.New("browser close preparation declined or replaced")
			p.notifyLocked()
			p.mu.Unlock()
			return
		}
		s.mu.Lock()
		busy := s.starting || s.creating > 0
		changed := s.changed
		generation := s.generation
		live := s.mode != ""
		s.mu.Unlock()
		if !busy {
			s.mu.Lock()
			s.signalLocked()
			s.mu.Unlock()
			if live {
				p.mu.Lock()
				p.observation.SecureGeneration = generation
				p.mu.Unlock()
				ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
				save := b.saveSecureCookies(ctx, "close_preparation")
				b.startBrowserSettlement(func() { _, _ = save.Wait(context.Background()); cancel() })
			}
			p.mu.Lock()
			p.observation.Ready = true
			p.notifyLocked()
			p.mu.Unlock()
			return
		}
		if changed == nil {
			s.mu.Lock()
			if s.changed == nil {
				s.changed = make(chan struct{})
			}
			s.mu.Unlock()
			continue
		}
		select {
		case <-changed:
		case <-p.declinedDone:
		}
	}
}

func (b *browserWiring) Declined(attempt *cef.ShutdownAttempt) (*browserClosePreparation, error) {
	if b.adapter == nil || b.adapter.host == nil {
		return nil, errors.New("browser close host unavailable")
	}
	if err := b.adapter.host.ValidateShutdownAttempt(attempt); err != nil {
		return nil, err
	}
	b.persistence.mu.Lock()
	p := b.persistence.preparation
	if p == nil || p.attempt != attempt {
		b.persistence.mu.Unlock()
		return nil, errors.New("browser close preparation changed")
	}
	if !p.declined {
		p.declined = true
		close(p.declinedDone)
	}
	b.persistence.mu.Unlock()
	b.secure.mu.Lock()
	b.secure.signalLocked()
	b.secure.mu.Unlock()
	// This consumes only exact retained native close facts, never a timeout.
	b.reconcileQuitCancelled(b.adapter.host)
	b.watchSecureIdleAfterStay()
	p.mu.Lock()
	p.notifyLocked()
	p.mu.Unlock()
	return p, nil
}
