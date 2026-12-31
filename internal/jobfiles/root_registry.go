package jobfiles

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"time"
	"weak"

	"github.com/jeffpierce/gormlin/internal/filestore"
	"github.com/jeffpierce/gormlin/internal/seam"
	"github.com/jeffpierce/gormlin/internal/singleinstance"
)

// rootAuthority contains the Jobs mutation authority shared by wrappers for
// the same resolved root. References include wrappers, in-flight leases, and
// each unresolved owner hold and each envelope write in flight.
type rootAuthority struct {
	key        string
	generation string
	identity   os.FileInfo // captured from an open directory handle
	refs       int         // protected by rootAuthorities.Mutex

	preparing  bool      // the offline migrator cannot share a root with normal readers or writers
	layoutOnce sync.Once // read layout metadata once per authority
	layoutErr  error
	kinds      kindSet       // the kinds with a folder (layout.go)
	months     archiveMonths // archive month folder names (archive_months.go)
	kindHints  sync.Map      // id -> kind, lock-free, so an exact read looks in that kind's folders first (read_offlock.go)
	placement  placementGens // per-job placement generation: moving while a mover renames its files (placement_generation.go)

	// A Windows replace cannot proceed while our own read handle is open.
	// Share the job stripes across all wrappers of the same data root.
	sidecarHandles [placementStripeCount]sync.RWMutex

	mu                  sync.Mutex
	active              map[string]*JobSnapshot // active envelopes of the kinds in indexedKinds (index_snapshot.go)
	builds              map[string]*indexBuild  // per kind: the cold index build in flight (index_build.go)
	indexedKinds        map[string]bool         // kinds whose active jobs are all in active
	allIndexed          bool                    // every kind is in active (index_kinds.go)
	indexedBytes        int64                   // bytes the kind builds read since the last drop
	indexDropCause      string                  // why the index was last dropped; read by the next build
	indexReadHook       func()                  // tests only: runs once per build before files are read
	indexTrigger        string                  // who asked for the next build (logged); empty = first listing
	dagSummary          dagSummaryState
	aset                activeSetState         // the unfinished jobs, kept on disk (active_set.go)
	sidecarSets         map[string]*sidecarSet // per extension: ids with a sidecar, by home (index_sidecars.go)
	sidecarGen          map[string]uint64      // bumped on every sidecar change; a scan made across a bump is redone
	inventoryVersion    uint64
	scanReaders         int // unlocked retained scans in flight (retained_scan.go)
	scanSeq             uint64
	scanChanged         map[string]uint64 // ids changed while a scan was reading; nil when no scan runs
	archiveEpoch        string
	archiveRevision     uint64
	clock               func() time.Time // the archive stamp's clock; nil is time.Now (archive_stamp.go)
	retainedEpoch       string
	retainedRevision    uint64
	scanned             map[string]scannedEnvelope // envelopes kept between scans, bounded (retained_scan_cache.go)
	scannedBytes        int64
	scannedCheckedBytes int64 // part of scannedBytes held by validation-only entries, kept in their own 4 MiB reservation (retained_scan_cache.go)
	scannedKindBytes    map[string]int64
	scanReads           uint64
	finalization        map[string]*finalizationWatch
	kindProjections     map[string]any // inert holders; the caller retains a root lease
	kindOperations      map[kindOperationKey]*KindOperation
	kindFences          map[string]struct{} // no production activation until all writers join
	kindControlCount    int
	kindHandoffMu       sync.Mutex
	kindHandoffDrain    *kindHandoffDrain
	activeSidecars      map[string]int
	writesInFlight      map[string]*envelopeWrite // envelope writes in flight only (write_inflight.go); empty whenever no write is running
	rereads             map[string]uint64         // ids whose last write failed and whose file is being re-read (write_failure.go)
	rereadGen           uint64
	releaseReservations int
	releaseDrainMu      sync.Mutex
	releaseDrain        *releaseDrainOwner
	controlMu           sync.Mutex
	controlCount        int
	controlBytes        int64
	controlByID         map[string]*controlCredit
	replayMu            sync.Mutex
	replayKeys          map[string]chan struct{}
	ownerMu             sync.Mutex
	ownerOperations     map[string]*ownerOperationState
	retired             map[string]struct{}

	subscriberMu sync.Mutex
	subscribers  map[weak.Pointer[stateSinkRef]]struct{}
	observers    kindObservers // in-process owners told of every change (change_observers.go)
}

var rootAuthorities = struct {
	sync.Mutex
	byKey map[string]*rootAuthority
}{byKey: make(map[string]*rootAuthority)}

// acquireRoot resolves the same canonical textual root used to open the
// profile. It intentionally makes no claim about drive/UNC/device aliases or
// other processes. A bound directory may not silently be replaced while any
// wrapper or unresolved hold still refers to the old authority.
func acquireRoot(files *filestore.Store, preparing bool) (*rootAuthority, error) {
	if files == nil {
		return nil, errors.New("jobfiles: data root is unavailable")
	}
	resolved, err := singleinstance.ResolveRoot(files.Root())
	if err != nil {
		return nil, fmt.Errorf("jobfiles: resolve data root: %w", err)
	}
	key := filepath.Clean(resolved)
	if runtime.GOOS == "windows" {
		key = strings.ToLower(key)
	}
	identity, err := captureRootIdentity(resolved)
	if err != nil {
		return nil, err
	}

	rootAuthorities.Lock()
	defer rootAuthorities.Unlock()
	root := rootAuthorities.byKey[key]
	if root == nil {
		root = &rootAuthority{key: key, identity: identity, generation: string(seam.NewOpaqueID()), preparing: preparing}
		rootAuthorities.byKey[key] = root
	} else if preparing || root.preparing {
		return nil, errors.New("jobfiles: recovery preparation requires exclusive access to the jobs home")
	} else if root.identity != nil {
		if identity == nil || !os.SameFile(root.identity, identity) {
			return nil, errors.New("jobfiles: data root changed while its existing authority is still in use")
		}
	} else if identity != nil {
		// The first wrapper may have opened an absent root before normal
		// creation. Bind its identity when it is first observed to exist.
		root.identity = identity
	}
	root.refs++
	return root, nil
}

func captureRootIdentity(root string) (os.FileInfo, error) {
	dir, err := os.Open(root)
	if errors.Is(err, os.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, fmt.Errorf("jobfiles: open data root identity: %w", err)
	}
	info, statErr := dir.Stat()
	closeErr := dir.Close()
	if statErr != nil {
		return nil, fmt.Errorf("jobfiles: read data root identity: %w", statErr)
	}
	if closeErr != nil {
		return nil, fmt.Errorf("jobfiles: close data root identity: %w", closeErr)
	}
	if !info.IsDir() {
		return nil, errors.New("jobfiles: data root is not a directory")
	}
	return info, nil
}

// retainRoot returns false for an authority already released from the
// registry. The caller must release each successful reference exactly once.
func retainRoot(root *rootAuthority) bool {
	if root == nil {
		return false
	}
	rootAuthorities.Lock()
	defer rootAuthorities.Unlock()
	if rootAuthorities.byKey[root.key] != root || root.refs < 1 {
		return false
	}
	root.refs++
	return true
}

func releaseRoot(root *rootAuthority) {
	if root == nil {
		return
	}
	rootAuthorities.Lock()
	defer rootAuthorities.Unlock()
	if rootAuthorities.byKey[root.key] != root || root.refs < 1 {
		panic("jobfiles: unbalanced root authority release")
	}
	root.refs--
	if root.refs == 0 {
		delete(rootAuthorities.byKey, root.key)
	}
}

func (root *rootAuthority) attachSink(slot *stateSinkRef) {
	if root == nil || slot == nil {
		return
	}
	root.subscriberMu.Lock()
	defer root.subscriberMu.Unlock()
	if root.subscribers == nil {
		root.subscribers = make(map[weak.Pointer[stateSinkRef]]struct{})
	}
	for prior := range root.subscribers {
		if prior.Value() == nil {
			delete(root.subscribers, prior)
		}
	}
	root.subscribers[weak.Make(slot)] = struct{}{}
}

func (root *rootAuthority) detachSink(slot *stateSinkRef) {
	if root == nil || slot == nil {
		return
	}
	root.subscriberMu.Lock()
	defer root.subscriberMu.Unlock()
	delete(root.subscribers, weak.Make(slot))
}

// sinkSnapshot gives the caller strong references for one delivery only.
// It does not execute user callbacks while holding the subscriber mutex.
func (root *rootAuthority) sinkSnapshot() []*stateSinkRef {
	root.subscriberMu.Lock()
	defer root.subscriberMu.Unlock()
	result := make([]*stateSinkRef, 0, len(root.subscribers))
	for prior := range root.subscribers {
		slot := prior.Value()
		if slot == nil {
			delete(root.subscribers, prior)
			continue
		}
		result = append(result, slot)
	}
	return result
}
