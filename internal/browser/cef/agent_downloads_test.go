//go:build windows || darwin || linux

package cef

// agent_downloads_test.go covers download admission.

import (
	"slices"
	"testing"
	"time"
)

// Class 3 and 6: in every order of CEF's calls a download gets its path only after a first update, ends once, is cancelled when it is dropped and leaves no callback held.
func TestAgentDownloadTable(t *testing.T) {
	running, complete, stopped := agentDownloadStatus{}, agentDownloadStatus{complete: true}, agentDownloadStatus{stopped: true}
	restarted := agentDownloadStatus{interrupted: true}
	for name, run := range map[string]func(*downloadCase){
		"order": func(c *downloadCase) {
			c.update(1, running)
			before, held := c.before(1, false)
			if !held || len(before.continued) != 0 || len(c.begun) != 1 || c.begun[0].updates != 0 {
				c.t.Fatalf("before-download: held %v, continued %v", held, before.continued)
			}
			c.update(1, running)
			c.update(1, running)
			if !slices.Equal(before.continued, []string{"/store/part-0"}) || before.releases != 1 || c.begun[0].updates != 2 {
				c.t.Fatalf("continued %v, released %d, updates %d", before.continued, before.releases, c.begun[0].updates)
			}
			c.update(1, complete)
			late := c.update(1, running)
			c.begun[0].cancel()
			c.runQueued()
			c.ends(0, true)
			for _, r := range c.refs {
				if r.cancels != 0 {
					c.t.Fatal("a callback was cancelled after a complete download")
				}
			}
			if late.releases != 1 || c.begun[0].updates != 2 {
				c.t.Fatal("an update after the end reached the store")
			}
		},
		"refused at an update": func(c *downloadCase) {
			for id, updates := range []int{1, 2} {
				before, _ := c.before(uint32(id), false)
				var item *downloadRef
				for n := range updates {
					c.begun[id].refuse = n == updates-1
					r := c.update(uint32(id), running)
					if item == nil {
						item = r
					}
					if c.begun[id].refuse && r.cancels != 1 {
						c.t.Fatalf("download %d: the refused update cancelled %d times", id, r.cancels)
					}
				}
				c.runQueued()
				if updates == 1 && (len(before.continued) != 0 || before.releases != 0) {
					c.t.Fatal("a refused first update continued or released the held callback")
				}
				c.update(uint32(id), running)
				if c.begun[id].updates != updates || item.releases != 0 {
					c.t.Fatal("a dropped download was updated or lost its callback")
				}
				c.update(uint32(id), stopped)
				c.ends(id, false)
				if item.releases != 1 {
					c.t.Fatal("the dropped entry did not leave at its cancelled update")
				}
			}
		},
		"a fifth": func(c *downloadCase) {
			for id := range uint32(4) {
				c.before(id, false)
			}
			if _, held := c.before(4, false); held {
				c.t.Fatal("a fifth download of the page was held")
			}
			c.ends(4, false)
			c.table.close(c.page)
		},
		"close before the first update": func(c *downloadCase) {
			c.before(1, false)
			c.table.close(c.page)
			c.ends(0, false)
			if _, held := c.before(2, false); held || len(c.begun) != 1 {
				c.t.Fatal("a closed page kept its sink")
			}
		},
		"close while stalled": func(c *downloadCase) {
			c.before(1, false)
			item := c.update(1, running)
			c.table.close(c.page)
			c.runQueued()
			c.ends(0, false)
			if item.cancels != 1 {
				c.t.Fatalf("the close cancelled %d times", item.cancels)
			}
		},
		"end then close": func(c *downloadCase) {
			c.before(1, false)
			item := c.update(1, running)
			c.update(1, complete)
			c.table.close(c.page)
			c.ends(0, true)
			if item.cancels != 0 {
				c.t.Fatal("an ended download was cancelled")
			}
		},
		"another path": func(c *downloadCase) {
			c.before(1, false)
			item := c.update(1, agentDownloadStatus{path: "/tmp/elsewhere"})
			c.runQueued()
			if item.cancels != 1 || c.begun[0].updates != 0 {
				c.t.Fatalf("cancelled %d times, %d updates", item.cancels, c.begun[0].updates)
			}
			c.ends(0, false)
			c.update(1, complete)
			c.ends(0, false)
		},
		"a complete file at another path": func(c *downloadCase) {
			outside := 0
			c.table.outside = func() { outside++ }
			c.before(1, false)
			c.update(1, agentDownloadStatus{complete: true, path: "/tmp/elsewhere"})
			c.before(2, false)
			c.update(2, agentDownloadStatus{path: "/tmp/elsewhere"})
			c.update(2, agentDownloadStatus{complete: true, path: "/tmp/elsewhere"})
			c.ends(0, false)
			c.ends(1, false)
			if outside != 2 {
				c.t.Fatalf("%d of 2 files outside the store were logged", outside)
			}
		},
		"a second before-download": func(c *downloadCase) {
			c.before(1, false)
			item := c.update(1, running)
			if _, held := c.before(1, false); held || item.cancels != 1 || len(c.begun) != 1 {
				c.t.Fatalf("held %v, cancelled %d times", held, item.cancels)
			}
			c.ends(0, false)
		},
		"a cancel from another goroutine": func(c *downloadCase) {
			c.before(1, false)
			item := c.update(1, running)
			done := make(chan struct{})
			go func() {
				c.begun[0].cancel()
				close(done)
			}()
			select {
			case <-done:
			case <-time.After(5 * time.Second):
				c.t.Fatal("the cancel waited for CEF's thread")
			}
			if item.cancels != 0 {
				c.t.Fatal("the cancel ran off CEF's thread")
			}
			c.runQueued()
			if item.cancels != 1 {
				c.t.Fatalf("cancelled %d times", item.cancels)
			}
			c.update(1, stopped)
			c.ends(0, false)
		},
		"a restart": func(c *downloadCase) {
			for id := range uint32(2) {
				c.before(id, false)
				c.update(id, running)
				item := c.update(id, restarted)
				if item.cancels != 1 || c.begun[id].updates != 1 {
					c.t.Fatalf("cancelled %d times, %d updates", item.cancels, c.begun[id].updates)
				}
				c.ends(int(id))
				if id == 0 {
					if _, held := c.before(id, true); held {
						c.t.Fatal("the restarted target was held")
					}
				} else {
					c.table.close(c.page)
				}
				c.ends(int(id), false)
			}
		},
		"a reason at before-download": func(c *downloadCase) {
			if _, held := c.before(1, true); held || len(c.begun) != 1 {
				c.t.Fatal("an interrupted item was held or not told to the store")
			}
			c.ends(0, false)
		},
	} {
		t.Run(name, func(t *testing.T) {
			c := &downloadCase{t: t, table: newAgentDownloads(nil), page: BrowserKey{epoch: 1, token: 1}, queued: make(chan func(), 16)}
			c.table.later = func(fn func()) { c.queued <- fn }
			c.table.allow(c.page, c)
			run(c)
			c.runQueued()
			for n, r := range c.refs {
				if r.releases != 1 {
					t.Errorf("callback %d was released %d times", n, r.releases)
				}
			}
		})
	}
}
