package main

import (
	"context"
	"fmt"
	"sync/atomic"

	cef "github.com/jeffpierce/gormlin/internal/browser/cef"
	"github.com/jeffpierce/gormlin/internal/seam"
)

type tabCreateOptions struct {
	cause                string
	background           bool
	pageOwner            bool
	secure               bool
	private              bool
	privateOpener        *privateTabOpener
	openerHandle         cef.Handle // the tab whose page menu opened this one on a link
	presentationAttempts *atomic.Int32
}

// tabOptionsFromOpener captures the source mode and exact Private opener.
// The caller holds b.mu while reading the tab.
func tabOptionsFromOpener(opener *browserTabState, cause string) tabCreateOptions {
	opts := tabCreateOptions{cause: cause}
	if opener != nil {
		opts.secure, opts.private = opener.Secure, opener.Private
		if opts.private {
			opts.privateOpener = &privateTabOpener{tab: opener, allowed: opener.AgentReadable}
		}
	}
	return opts
}

func (b *browserWiring) createTab(ctx context.Context, url string, pinned bool) (string, error) {
	return b.createTabWith(ctx, url, pinned, tabCreateOptions{})
}

type browserTabCreation struct {
	creation           *cef.CreationTicket
	adoption           *browserPopupAdoption
	ctx                context.Context
	url                string
	pinned             bool
	opts               tabCreateOptions
	done               chan struct{}
	err                error
	cleanup            *tabCloseRequest
	cleanupErr         error
	registered         bool
	navigationAccepted bool
	hide, navigate     *cef.DispatchTicket
}

type tabCreationPendingError struct {
	operation *browserTabCreation
	cause     error
}
type tabCreationResultError struct {
	operation *browserTabCreation
	cause     error
}

func (e *tabCreationResultError) Error() string { return e.cause.Error() }
func (e *tabCreationResultError) Unwrap() error { return e.cause }

func (e *tabCreationPendingError) Error() string {
	return "tab creation outcome pending: " + e.cause.Error()
}
func (e *tabCreationPendingError) Unwrap() error { return e.cause }

// The driver, not its first waiter, owns creation and every subsequent stage.
// A canceled waiter cannot unregister a live child or replay construction.
func (b *browserWiring) createTabWith(ctx context.Context, url string, pinned bool, opts tabCreateOptions) (string, error) {
	work, finish, workErr := b.beginOrdinaryDriver(ctx)
	if workErr != nil {
		return "", workErr
	}
	defer finish()
	ctx = work
	var profile *cef.ProfileLease
	if opts.secure {
		var err error
		profile, err = b.beginSecureSession(ctx)
		if err != nil {
			return "", err
		}
	}
	releaseClaim := func() {
		if opts.secure {
			b.finishSecureCreation()
		}
	}
	b.mu.Lock()
	binding, bound := browserTargetFromContext(ctx)
	changed := bound && (binding.handle != b.activeHandle || binding.targetID != b.targetID || binding.generation != b.generation)
	if changed || b.adapter == nil || b.adapter.host == nil {
		b.mu.Unlock()
		releaseClaim()
		return "", fmt.Errorf("browser target changed before tab creation")
	}
	host, rect := b.adapter.host, b.stageRect
	initialActive, initialTabID := b.activeHandle, b.activeTabID
	b.mu.Unlock()
	renderer, source, err := b.resolveRendererRect(ctx, host, rect)
	if err != nil {
		releaseClaim()
		return "", err
	}
	b.rememberRendererRect(renderer, source)
	cause := opts.cause
	if cause == "" {
		cause = operationCause(ctx, causeOperatorNewTab)
	}
	opts.cause = cause
	tabID := string(seam.NewOpaqueID())
	b.persistence.mu.Lock()
	preparation := b.persistence.preparation
	closing := preparation != nil && !preparation.declined
	b.persistence.mu.Unlock()
	a := &browserPopupAdoption{host: host, tabID: tabID, background: opts.background, secure: opts.secure,
		privateExtension:   opts.private && cause == causeExtensionWindow,
		initialPreparation: preparation, startedClosing: closing, initialActive: initialActive, initialTabID: initialTabID}
	a.activation.host, a.activation.activeID = host, tabID
	operation := &browserTabCreation{adoption: a, ctx: ctx, url: url, pinned: pinned, opts: opts, done: make(chan struct{})}
	if opts.secure {
		operation.creation = host.CreateSecureBrowserWithProfile(ctx, profile, "about:blank", renderer)
	} else if opts.private {
		operation.creation = host.CreatePrivateBrowserTicket(ctx, "about:blank", renderer)
	} else {
		operation.creation = host.CreateBrowserTicket(ctx, "about:blank", renderer)
	}
	b.startBrowserSettlement(func() {
		defer finish()
		defer close(operation.done)
		defer releaseClaim()
		operation.err = b.advanceCreatedTab(operation)
		if operation.err != nil && operation.registered {
			operation.cleanup, operation.cleanupErr = b.failPopupAdoption(a, operation.err)
		}
		b.postState()
	})
	select {
	case <-operation.done:
		if operation.err != nil {
			return tabID, &tabCreationResultError{operation: operation, cause: operation.err}
		}
		return tabID, nil
	case <-ctx.Done():
		select {
		case <-operation.done:
			if operation.err != nil {
				return tabID, &tabCreationResultError{operation: operation, cause: operation.err}
			}
			return tabID, nil
		default:
		}
		b.log.Info("browser tab create waiter ended", "module", "browser", "receipt", true, "tab_id", tabID,
			"effect", "same_native_creation_and_presentation_owner_retained")
		return tabID, &tabCreationPendingError{operation: operation, cause: ctx.Err()}
	}
}
