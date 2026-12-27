//go:build windows || darwin || linux

package cef

import (
	"context"
	"errors"
	"sync"
	"sync/atomic"
	"time"
)

var ErrHostShuttingDown = errors.New("cef: host is shutting down")
var ErrCloseDeclined = errors.New("cef: the matching close was declined")
var nextHostEpoch atomic.Uint64
var nativeHosts sync.Map // Epoch-qualified callback owners survive native shutdown entry.

type ShutdownObservation struct {
	Identity                                      ShutdownIdentity
	Phase                                         LifecyclePhase
	Declined, ShellPermitted, NonShellClosed      bool
	VisibleClosed                                 bool // every tab, popup and window but the shell; hidden browsers may be left
	NativeCallEntered, NativeReturned             bool
	PendingCreations, LiveBrowsers, NativeWindows uint32
	WaitingBrowserID, WaitingHandle, WaitingKind  int
	WaitingClosing                                bool
	Error                                         error
}

type hostLifecycle struct {
	startMu          sync.Mutex
	started          bool
	initializeCalled atomic.Bool
	extensionWindow  atomic.Pointer[ExtensionWindowOpen]
	extensionOutcome atomic.Pointer[func(bool)]
	extensionClosing atomic.Bool
	dispatchBodies   dispatchBodyOwners
	shellObservers   shellObserverBodies
	once             sync.Once
	epoch            uint64
	phase            atomic.Uint32
	mu               sync.Mutex
	sequence         uint64
	attempt          *ShutdownAttempt
	lastPress        time.Time // the last time the window's close was pressed while closing
	browsers         map[Handle]BrowserKey
	creations        map[BrowserKey]CreationObservation
	windowless       map[*WindowlessCreationTicket]struct{}
	nativeProfiles   map[uint64]uint64 // all pending/live BrowserKeys, including popups with no tab handle
	dialogs          map[uint64]Event
	dialogChanged    chan struct{}
	closed           map[BrowserKey]bool
	closes           map[BrowserKey]*CloseTicket
	changed          chan struct{}
	managed          bool
	quit             chan struct{}
	profiles         map[SecureGeneration]*profileState
	profileReleases  map[*profileLeaseGroup]bool

	privatePopupPolicy atomic.Pointer[func() bool]
}

type ShutdownAttempt struct {
	host            *Host
	id              ShutdownIdentity
	state           retainedObservation[ShutdownObservation]
	stepMu          sync.Mutex
	pending         *DispatchTicket
	reopen          *DispatchTicket
	permitRequested bool
	presses         int // host.life.mu; close presses since the quit began
	insisted        chan struct{}
}

func (h *Host) initLifecycle() {
	h.life.once.Do(func() {
		h.axReads.restores = make(chan Handle, maxAXReads)
		h.life.epoch = nextHostEpoch.Add(1)
		h.life.browsers = make(map[Handle]BrowserKey)
		h.life.creations = make(map[BrowserKey]CreationObservation)
		h.life.windowless = make(map[*WindowlessCreationTicket]struct{})
		h.life.nativeProfiles = make(map[uint64]uint64)
		h.life.dialogs = make(map[uint64]Event)
		h.life.dialogChanged = make(chan struct{})
		h.life.closed = make(map[BrowserKey]bool)
		h.life.closes = make(map[BrowserKey]*CloseTicket)
		h.life.changed = make(chan struct{})
		h.life.quit = make(chan struct{}, 1)
		h.life.profiles = make(map[SecureGeneration]*profileState)
		h.life.profileReleases = make(map[*profileLeaseGroup]bool)
		nativeHosts.Store(h.life.epoch, h)
	})
}
func (h *Host) wakeLifecycle() {
	h.initLifecycle()
	h.life.mu.Lock()
	close(h.life.changed)
	h.life.changed = make(chan struct{})
	a := h.life.attempt
	h.life.mu.Unlock()
	if a != nil {
		a.state.update(func(*ShutdownObservation) {})
	}
}
func (h *Host) ManageApplicationLifetime() {
	h.initLifecycle()
	h.life.mu.Lock()
	h.life.managed = true
	h.life.mu.Unlock()
}
func (h *Host) BeginShutdown(reason string) *ShutdownAttempt {
	h.initLifecycle()
	h.life.mu.Lock()
	defer h.life.mu.Unlock()
	if h.life.attempt != nil {
		return h.life.attempt
	}
	h.life.sequence++
	a := &ShutdownAttempt{host: h, id: ShutdownIdentity{h.life.epoch, h.life.sequence}, insisted: make(chan struct{})}
	a.state.value = ShutdownObservation{Identity: a.id, Phase: HostClosing}
	h.life.attempt = a
	h.life.lastPress = time.Now()
	h.life.phase.Store(1)
	h.log.Info("cef.shutdown.requested", "module", moduleBrowser, "receipt", true, "attempt", a.id.String(), "reason", reason)
	return a
}
func (a *ShutdownAttempt) Identity() ShutdownIdentity                      { return a.id }
func (a *ShutdownAttempt) Observe() (ShutdownObservation, <-chan struct{}) { return a.state.observe() }
func (a *ShutdownAttempt) Wait(ctx context.Context) (ShutdownObservation, error) {
	o, err := waitObservation(ctx, &a.state, func(o ShutdownObservation) bool { return o.Phase == HostRetired || o.Declined || o.Error != nil })
	if err != nil {
		return o, err
	}
	if o.Declined {
		return o, ErrCloseDeclined
	}
	return o, o.Error
}
func (h *Host) ValidateShutdownAttempt(a *ShutdownAttempt) error {
	if h == nil || a == nil || a.host != h {
		return errors.New("cef: wrong shutdown owner")
	}
	h.initLifecycle()
	h.life.mu.Lock()
	defer h.life.mu.Unlock()
	if h.life.attempt != a || a.id.epoch != h.life.epoch {
		return errors.New("cef: obsolete shutdown attempt")
	}
	return nil
}
func (h *Host) BrowserKey(handle Handle) (BrowserKey, bool) {
	h.initLifecycle()
	h.life.mu.Lock()
	defer h.life.mu.Unlock()
	k, ok := h.life.browsers[handle]
	return k, ok
}
func (h *Host) Retired() <-chan struct{} { return h.doneCh }
func (h *Host) BrowserClosed(key BrowserKey) bool {
	h.initLifecycle()
	h.life.mu.Lock()
	defer h.life.mu.Unlock()
	return key.Valid() && key.epoch == h.life.epoch && h.life.closed[key]
}
func (h *Host) lifecycleAdmissionError(during bool) error {
	if !during && h.life.phase.Load() != 0 {
		return ErrHostShuttingDown
	}
	return nil
}
