//go:build linux

package cef

/*
#cgo CFLAGS: -std=c11 -D_GNU_SOURCE
#cgo pkg-config: x11 xext
#include <sys/syscall.h>
#include <sys/types.h>
#include <stdlib.h>
#include "shim.h"
int shim_set_pre_init_switches(const char* list, int len);
extern long syscall(long number, ...);
static unsigned long long shim_thread_id(void) {
  return (unsigned long long)syscall(SYS_gettid);
}
*/
import "C"

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"os"
	"path/filepath"
	"regexp"
	"runtime"
	"strings"
	"sync"
	"sync/atomic"
	"unsafe"
)

type Handle int32
type Rect struct{ X, Y, W, H int32 }

type Options struct {
	Title          string
	ParentHWND     uintptr // legacy field; CEF Views never consumes it on Linux
	CachePath      string
	ShellCachePath string
	LogPath        string
	Log            *slog.Logger
	// PreInitSwitches are Chromium switches, "name" or "name=value" without the
	// leading dashes, that Start puts on the browser process's command line
	// before CEF initializes; a switch read at initialization, such as
	// ozone-platform, has no later route.
	PreInitSwitches []string
	// StarterOwnsShutdown makes the caller of Start this host's only shutdown
	// owner: RunMainThread starts no shutdown of it when the application
	// returns, and reports a host its owner left attached.
	StarterOwnsShutdown bool
}

// ErrStarterShutdownIncomplete is RunMainThread's result when the application
// returned with a host whose starter owns its shutdown still attached.
var ErrStarterShutdownIncomplete = errors.New("cef: the host's starter returned before its shutdown completed")

// preInitSwitchForm keeps a switch to the ASCII the shim widens byte by byte
// and to the lengths its buffers hold (shim_process_switches_linux.c).
var preInitSwitchForm = regexp.MustCompile(`^[a-z0-9][a-z0-9-]{0,62}(=[A-Za-z0-9_.,:/+-]{1,190})?$`)

// applyPreInitSwitches hands the list to the shim, which appends it in
// on_before_command_line_processing during cef_initialize.
func applyPreInitSwitches(switches []string) error {
	for _, item := range switches {
		if !preInitSwitchForm.MatchString(item) {
			return fmt.Errorf("cef: pre-init switch %q is not name or name=value in the accepted characters", item)
		}
	}
	list := strings.Join(switches, "\x00")
	raw := C.CString(list)
	defer C.free(unsafe.Pointer(raw))
	if C.shim_set_pre_init_switches(raw, C.int(len(list))) == 0 {
		return fmt.Errorf("cef: pre-init switches need %d bytes, more than the shim holds", len(list))
	}
	return nil
}

var (
	ErrHostBusy   = errors.New("cef: host command queue is full")
	ErrHostClosed = errors.New("cef: host is closed")
)

type Host struct {
	life  hostLifecycle
	opts  Options
	log   *slog.Logger
	pump  *pump
	views bool

	cmdCh                chan *doRequest
	browserStopCh        chan *doRequest
	events               chan Event
	reads                readState
	axReads              axReadState
	dispatchMu           sync.Mutex
	dispatchClosing      bool
	shutdownAdmission    bool
	shutdownActive       bool
	nativeCloseGate      bool
	nativeQuitAsking     bool // the shell's close waits on pages that may ask the person
	dispatchSequence     atomic.Uint64
	pagePermissionPolicy atomic.Pointer[pagePermissionPolicyReader]
	shutdownMu           sync.Mutex

	stopCh            chan struct{}
	doneCh            chan struct{}
	stopOnce          sync.Once
	windowClosing     chan struct{}
	windowClosingOnce sync.Once
	windowClosed      chan struct{}
	windowClosedOnce  sync.Once
	closeAttemptSeq   atomic.Uint64
	closeAttemptWake  chan struct{}
	windowBounds      chan WindowBounds
	threadID          uint64
	startStage        atomic.Uint32

	mu              sync.Mutex
	handles         map[Handle]struct{}
	closeWaiters    map[Handle][]chan struct{}
	closedAcks      map[Handle]struct{}
	rendererGone    map[Handle]RenderGoneInfo
	shellObserverMu sync.Mutex
	shellObserver   *shellEventObserver
}

// Start marshals CEF initialization onto RunMainThread's locked process-main
// thread. Callers must use the returned Host for every subsequent CEF action.
func AllocateHost(opts Options) (*Host, error) {
	if err := validateContextOptions(&opts); err != nil {
		return nil, err
	}
	if opts.Log == nil {
		opts.Log = slog.Default()
	}
	h := &Host{
		opts: opts, log: opts.Log, pump: newPump(opts.Log),
		cmdCh: make(chan *doRequest, 64), browserStopCh: make(chan *doRequest, browserStopQueueCapacity), events: make(chan Event, 256),
		stopCh: make(chan struct{}), doneCh: make(chan struct{}),
		windowClosing:    make(chan struct{}),
		windowClosed:     make(chan struct{}),
		closeAttemptWake: make(chan struct{}, 1),
		windowBounds:     make(chan WindowBounds, 1),
		handles:          make(map[Handle]struct{}),
		closeWaiters:     make(map[Handle][]chan struct{}),
		closedAcks:       make(map[Handle]struct{}),
		rendererGone:     make(map[Handle]RenderGoneInfo),
	}
	h.initLifecycle()
	return h, nil
}

func Start(ctx context.Context, opts Options) (*Host, error) {
	h, err := AllocateHost(opts)
	if err != nil {
		return nil, err
	}
	return h, h.Start(ctx)
}

// Start's stages, in the order it enters them; a start that stops names the
// last one it entered, so a reader sees where a bounded start ran out.
const (
	stageMainThreadDispatch uint32 = iota
	stageProfileStore
	stagePreInitSwitches
	stageShimStart
	stageRequestContexts
)

var startStageNames = [...]string{"main-thread-dispatch", "profile-store", "pre-init-switches", "shim-start", "request-contexts"}

// enterStartStage records the stage and writes its cef.host.start.stage receipt.
func (h *Host) enterStartStage(stage uint32) {
	h.startStage.Store(stage)
	h.log.Info("cef.host.start.stage", "module", moduleBrowser, "receipt", true, "stage", startStageNames[stage])
}

func (h *Host) startStopped(err error) error {
	return fmt.Errorf("cef: start stopped in stage %s: %w", startStageNames[h.startStage.Load()], err)
}

func (h *Host) Start(ctx context.Context) error {
	opts := h.opts
	h.life.startMu.Lock()
	if h.life.started {
		h.life.startMu.Unlock()
		return errors.New("cef: host already started")
	}
	h.life.started = true
	h.life.startMu.Unlock()
	if err := h.claimProcessLifetime(); err != nil {
		h.closeDispatch()
		return err
	}
	ready := make(chan error, 1)
	h.enterStartStage(stageMainThreadDispatch)
	err := dispatchOnMain(func() {
		if err := ctx.Err(); err != nil {
			h.closeDispatch()
			ready <- err
			return
		}
		loop := activeMainThread.Load()
		if loop == nil || loop.host != nil || loop.engineState != cefEngineNotStarted {
			h.closeDispatch()
			ready <- errors.New("cef: main thread already owns a host")
			return
		}
		loop.host = h
		h.threadID = uint64(C.shim_thread_id())
		setActiveHost(h)
		h.enterStartStage(stageProfileStore)
		profileStore, storeErr := prepareProfileStore(ctx)
		if storeErr != nil {
			clearActiveHost(h)
			loop.host = nil
			h.closeDispatch()
			ready <- storeErr
			return
		}
		h.enterStartStage(stagePreInitSwitches)
		if switchErr := applyPreInitSwitches(opts.PreInitSwitches); switchErr != nil {
			clearActiveHost(h)
			loop.host = nil
			h.closeDispatch()
			ready <- switchErr
			return
		}
		cache := utf16Units(opts.CachePath)
		root := utf16Units(filepath.Dir(opts.CachePath))
		shell := utf16Units(opts.ShellCachePath)
		logf := utf16Units(opts.LogPath)
		h.enterStartStage(stageShimStart)
		C.shim_lifecycle_initialize(C.uint64_t(h.life.epoch))
		rc := int(C.shim_start(u16ptr(cache), C.int(len(cache)),
			u16ptr(root), C.int(len(root)), u16ptr(shell), C.int(len(shell)),
			u16ptr(logf), C.int(len(logf))))
		runtime.KeepAlive(cache)
		runtime.KeepAlive(root)
		runtime.KeepAlive(shell)
		runtime.KeepAlive(logf)
		if rc != 0 {
			startErr := fmt.Errorf("cef: Linux shim_start failed rc=%d native_error=%d",
				rc, uint32(C.shim_last_error()))
			if rc == -1001 {
				// shim_start returns -1001 only when Bootstrap never loaded the library.
				startErr = fmt.Errorf("%w: %w", ErrEngineMissing, startErr)
			}
			ready <- startErr
			var state C.shim_lifecycle_snapshot_t
			C.shim_lifecycle_snapshot(&state)
			if state.initialized != 0 {
				loop.engineState = cefEngineActive
			} else {
				clearActiveHost(h)
				loop.host = nil
				h.closeDispatch()
			}
			return
		}
		loop.engineState = cefEngineActive
		h.log.Info("cef.host.signals", "module", moduleBrowser, "receipt", true,
			"effect", "Go quit-signal handlers restored after CEF initialization",
			"replaced_mask", int(C.shim_signals_replaced()), "mask_bits", "1=SIGTERM 2=SIGINT",
			"onstack_added", onstackAddedSignals(),
			"onstack_effect", "CEF signal handlers now run on the thread's signal stack, not on a goroutine stack")
		h.log.Info("cef.host.start", "module", moduleBrowser, "receipt", true,
			"thread_id", h.threadID, "content_cache_path", opts.CachePath,
			"shell_cache_path", opts.ShellCachePath,
			"remote_debugging_port", 0, "window_owner", "cef_views",
			"profile_store", profileStore.Store, "profile_store_cause", profileStore.Cause,
			"process_switches", callhomeSwitches(), "pre_init_switches", strings.Join(opts.PreInitSwitches, ","),
			"net_log", os.Getenv(EnvNetLog),
			"location_provider", "enable-features="+linuxLocationFeatures())
		ready <- nil
	})
	if err != nil {
		h.closeDispatch()
		return h.startStopped(err)
	}
	select {
	case err := <-ready:
		if err != nil {
			return h.startStopped(err)
		}
		h.enterStartStage(stageRequestContexts)
		if err := h.waitRequestContexts(ctx); err != nil {
			return h.startStopped(err)
		}
		return nil
	case <-ctx.Done():
		return h.startStopped(ctx.Err())
	}
}

func (h *Host) Events() <-chan Event { return h.events }
