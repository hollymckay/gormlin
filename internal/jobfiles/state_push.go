package jobfiles

import (
	"sync/atomic"

	"github.com/jeffpierce/gormlin/internal/seam"
)

type stateSinkBox struct{ sink seam.StateChangeSink }

// stateSinkRef holds the sink without requiring a second store mutex.
type stateSinkRef struct {
	ref   atomic.Pointer[stateSinkBox]
	owner *Store
}

// SetStateChangeSink gives the store the sink the pushed views of the jobs home go through.
func (s *Store) SetStateChangeSink(sink seam.StateChangeSink) {
	if s == nil {
		return
	}
	s.lifeMu.Lock()
	defer s.lifeMu.Unlock()
	if s.closed {
		return
	}
	if sink == nil {
		s.sink.ref.Store(nil)
		s.rootAuthority.detachSink(s.sink)
		return
	}
	s.sink.ref.Store(&stateSinkBox{sink: sink})
	s.rootAuthority.attachSink(s.sink)
}

// SidecarChanged reports a successfully committed kind-owned sidecar update.
// It does not mutate the job envelope or imply a sidecar write succeeded.
func (s *Store) SidecarChanged(kind string) {
	finish, err := s.beginUse()
	if err != nil {
		return
	}
	defer finish()
	s.changed(kind, "")
}

// changed reports that a job file of this kind was written, moved or deleted. A kind of "" means the kind
// is not known at that point (a move, a delete), so every view that reads any kind is told. The jobs home is
// the one place every job write passes through, which is why the topics derived from it are published here.
func (s *Store) changed(kind, id string) {
	s.rootAuthority.observers.notify(kind, id)
	s.publishState(func(sink seam.StateChangeSink) { notifySink(sink, kind) })
}

func (s *Store) publishState(notify func(seam.StateChangeSink)) {
	for _, slot := range s.rootAuthority.sinkSnapshot() {
		finish, err := slot.owner.beginUse()
		if err != nil {
			continue
		}
		box := slot.ref.Load()
		func() {
			defer finish()
			if box != nil && box.sink != nil {
				notify(box.sink)
			}
		}()
	}
}

func notifySink(sink seam.StateChangeSink, kind string) {
	sink.Changed(seam.StateTopicJobs, seam.StateScopeGlobal, 0)
	if kind == "command" || kind == "dag" || kind == "" {
		// The host-wide work count reads running command-job files and DAG holds. A job settling writes no
		// conversation line, so without this the header chip kept its last count until some conversation wrote.
		sink.Changed(seam.StateTopicGlobalWork, seam.StateScopeGlobal, 0)
	}
	if kind == "dag" || kind == "" {
		// DAG runs and holds are job files of this kind (internal/dag persists every run through here).
		sink.Changed(seam.StateTopicDAG, seam.StateScopeGlobal, 0)
	}
	if kind == "dag" || kind == "goal" || kind == "" {
		// The alert list is derived from DAG runs (held, failed, done) and from goals (blocked).
		sink.Changed(seam.StateTopicAlerts, seam.StateScopeGlobal, 0)
	}
}
