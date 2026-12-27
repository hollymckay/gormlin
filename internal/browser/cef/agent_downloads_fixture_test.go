//go:build windows || darwin || linux

package cef

// agent_downloads_fixture_test.go covers download callback fixtures.

import (
	"fmt"
	"slices"
	"testing"
)

// downloadRef stands for a CEF callback reference; released before Continue it cancels, which calls onRelease as CEF calls the update.
type downloadRef struct {
	t                 *testing.T
	releases, cancels int
	continued         []string
	onRelease         func()
}

func (r *downloadRef) use() {
	if r.releases != 0 {
		r.t.Error("a released callback was used")
	}
}

func (r *downloadRef) Continue(path string) { r.use(); r.continued = append(r.continued, path) }
func (r *downloadRef) Cancel()              { r.use(); r.cancels++ }
func (r *downloadRef) Release() {
	r.releases++
	if nested := r.onRelease; nested != nil && len(r.continued) == 0 {
		r.onRelease = nil
		nested()
	}
}

// storedDownload answers as the store does: a refused Update and an End(false) call the cancel it was given.
type storedDownload struct {
	path    string
	refuse  bool
	updates int
	ends    []bool
	cancel  func()
}

func (d *storedDownload) Path() string { return d.path }
func (d *storedDownload) Update(_, _ int64, cancel func()) bool {
	d.updates++
	d.cancel = cancel
	if d.refuse {
		cancel()
	}
	return !d.refuse
}

func (d *storedDownload) End(complete bool) {
	d.ends = append(d.ends, complete)
	if !complete && d.cancel != nil {
		d.cancel()
	}
}

type downloadCase struct {
	t      *testing.T
	table  *agentDownloads
	page   BrowserKey
	queued chan func()
	refs   []*downloadRef
	begun  []*storedDownload
	asked  []string // the name of each download asked for
}

func (c *downloadCase) BeginDownload(name, _ string, _ int64) AgentDownload {
	c.asked = append(c.asked, name)
	d := &storedDownload{path: fmt.Sprintf("/store/part-%d", len(c.begun))}
	c.begun = append(c.begun, d)
	return d
}

func (c *downloadCase) ref() *downloadRef {
	r := &downloadRef{t: c.t}
	c.refs = append(c.refs, r)
	return r
}

func (c *downloadCase) before(id uint32, interrupted bool) (*downloadRef, bool) {
	r := c.ref()
	r.onRelease = func() { c.update(id, agentDownloadStatus{stopped: true}) }
	held := c.table.before(c.page, id, "f", "", 4, interrupted, r)
	if len(c.begun) == 0 {
		c.t.Fatal("before-download did not ask the sink")
	}
	return r, held
}

func (c *downloadCase) update(id uint32, status agentDownloadStatus) *downloadRef {
	r := c.ref()
	c.table.update(c.page, id, status, r)
	return r
}

func (c *downloadCase) runQueued() {
	for {
		select {
		case fn := <-c.queued:
			fn()
		default:
			return
		}
	}
}

func (c *downloadCase) ends(n int, want ...bool) {
	c.t.Helper()
	if !slices.Equal(c.begun[n].ends, want) {
		c.t.Fatalf("download %d ended %v, want %v", n, c.begun[n].ends, want)
	}
}
