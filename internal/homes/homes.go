// Package homes opens the data root's four plain-file homes
// (transcripts, settings, usage, jobs). Transcripts are opened by the
// conversation package; the Palace by its own server.
package homes

import (
	"log/slog"
	"sync"
	"sync/atomic"

	"github.com/jeffpierce/gormlin/internal/conversationlifecycle"
	"github.com/jeffpierce/gormlin/internal/filestore"
	"github.com/jeffpierce/gormlin/internal/jobfiles"
	"github.com/jeffpierce/gormlin/internal/settingsfile"
	"github.com/jeffpierce/gormlin/internal/usagelog"
)

// Homes is one data root's stores. Each is safe for concurrent use.
type Homes struct {
	lifecycleOnce  sync.Once
	lifecycle      *conversationlifecycle.Gate
	closeMu        sync.Mutex
	closeAttempt   *closeAttempt
	closeHeld      atomic.Bool
	backgroundOnce sync.Once
	bg             *background
	Files          *filestore.Store   // any other plain file under the root
	Settings       *settingsfile.File // settings.json, gormlin.json over it
	Jobs           *jobfiles.Store    // jobs/<kind>/<id>.json and its sidecars (jobfiles/layout.go)
	Usage          *usagelog.Log      // usage/<YYYY-MM>.jsonl
}

// ConversationLifecycle orders local participants using this Homes instance.
// Distinct Homes instances and processes do not share its leases.
func (h *Homes) ConversationLifecycle() *conversationlifecycle.Gate {
	if h == nil {
		return nil
	}
	h.lifecycleOnce.Do(func() { h.lifecycle = &conversationlifecycle.Gate{} })
	return h.lifecycle
}

// Open binds the homes to an absolute root and checks Jobs layout metadata.
// It neither lists job files nor starts or resumes an upgrade.
func Open(root string, log *slog.Logger) (*Homes, error) {
	files, err := filestore.New(root, log)
	if err != nil {
		return nil, err
	}
	jobs, err := jobfiles.Open(files, log)
	if err != nil {
		return nil, err
	}
	return &Homes{
		Files:    files,
		Settings: settingsfile.New(files, log),
		Jobs:     jobs,
		Usage:    usagelog.New(files, log),
	}, nil
}

// Close stops the background work (Go) and waits for it, then detaches the
// Jobs wrapper after its owners and notifications drain. Unresolved explicit
// authority holds remain retained for reconciliation.
func (h *Homes) Close() error {
	if h == nil {
		return nil
	}
	h.stopBackground()
	if h.Jobs == nil {
		return nil
	}
	return h.Jobs.Close()
}
