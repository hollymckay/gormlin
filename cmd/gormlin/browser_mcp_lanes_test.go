package main

import (
	"bytes"
	"context"
	"fmt"
	"io"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	"github.com/jeffpierce/gormlin/internal/tools"
)

// Class 2: other tabs stay responsive while one page or image is stalled.
func TestBrowserMCPLanes(t *testing.T) {
	for _, scenario := range []string{"capacity", "cancel", "stop"} {
		t.Run(scenario, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				var calls atomic.Int32
				free := make(chan struct{})
				server := browserMCPResultServer(nil, nil, func(context.Context, tools.ToolCall) (tools.ToolResult, error) {
					calls.Add(1)
					<-free
					return tools.ToolResult{Content: "done"}, nil
				})
				ctx, cancel := context.WithCancel(t.Context())
				defer cancel()
				r, w := io.Pipe()
				defer w.Close()
				var out bytes.Buffer
				done := make(chan error, 1)
				go func() { done <- server.serve(ctx, r, &out) }()
				send := func(line string) {
					if _, err := io.WriteString(w, line); err != nil {
						t.Fatal(err)
					}
				}
				check := func(id int, hint string) {
					t.Helper()
					reply := profileReplies(t, out.String())[id]
					if !reply.isError || !strings.Contains(reply.text, hint) {
						t.Errorf("call %d missing refusal: %s", id, hint)
					}
				}
				switch scenario {
				case "capacity":
					for i := range 5 {
						send(profileCall(i, `{"action":"new_tab"}`))
					}
					for i := range 29 {
						send(profileCall(10+i, fmt.Sprintf(`{"action":"read_page","tab_id":"t%d"}`, i/4)))
					}
					for i := range 33 {
						send(profileCall(50+i, fmt.Sprintf(`{"action":"close_tab","tab_id":"t%d"}`, i/4)))
						if i == 3 {
							send(profileCall(90, `{"action":"close_tab","tab_id":"t0"}`))
						}
					}
					synctest.Wait()
					check(4, "4 tab openings")
					check(38, "32 calls")
					check(90, "4 close_tab")
					check(82, "32 close_tab")
					if calls.Load() != 40 {
						t.Error("32 ordinary calls did not leave 32 independent close slots")
					}
				case "cancel":
					for i := range 3 {
						send(profileCall(i, `{"action":"read_page"}`))
					}
					send("{\"jsonrpc\":\"2.0\",\"method\":\"notifications/cancelled\",\"params\":{\"requestId\":1}}\n")
				case "stop":
					send(profileCall(1, `{"action":"read_page"}`))
					synctest.Wait()
					if calls.Load() != 1 {
						t.Fatal("worker not running")
					}
					cancel()
					synctest.Wait()
					if reply := profileReplies(t, out.String())[1]; !reply.isError || reply.text == "" {
						t.Error("stopped run lost the running call's cancellation reply")
					}
				}
				_ = w.Close()
				synctest.Wait()
				close(free)
				if err := <-done; err != nil {
					t.Fatal(err)
				}
				replies := profileReplies(t, out.String())
				switch scenario {
				case "cancel":
					if calls.Load() != 2 || !replies[1].isError || replies[2].text != "done" {
						t.Error("cancelled call ran or EOF lost a waiting reply")
					}
				case "capacity":
					if len(replies) != 68 || replies[50].text != "done" || replies[81].text != "done" {
						t.Error("close_tab refused at ordinary capacity or EOF lost replies")
					}
				}
			})
		})
	}
	n, pool := newFakeHeadlessPool(t)
	client := newFakeMCPClient(t, pool)
	a, b := client.openTab(t), client.openTab(t)
	client.server.store, client.server.resolver = pool.objects, &fakeStoreResolver{}
	f := newImageFixture(t)
	dial, resume := make(chan struct{}), make(chan struct{})
	script := &imageScript{items: [][]map[string]any{{imageInline("ig_one", imagePNG(t, 3))}}, atDial: func() {
		close(dial)
		select {
		case <-resume:
		case <-time.After(5 * time.Second):
			t.Error("image not released")
		}
	}}
	client.server.image = &browserMCPImage{wiring: f.wiring("session-a", script), log: f.log}
	c := (&takeoverMCPSession{server: client.server}).connect(t)
	hold := func() (<-chan struct{}, func()) {
		entered, release := make(chan struct{}), make(chan struct{})
		free := sync.OnceFunc(func() { close(release) })
		t.Cleanup(free)
		page := n.creation(1)
		page.mu.Lock()
		page.inEvaluate = syncOnceHook(entered, release)
		page.mu.Unlock()
		return entered, free
	}
	eval := func(id int, tab, script string) {
		c.call(t, id, fmt.Sprintf(`{"action":"evaluate","tab_id":%q,"script":%q}`, tab, script))
	}
	success := func(id int) takeoverMCPResult {
		t.Helper()
		r := c.result(t, id)
		if r.IsError || len(r.Content) == 0 {
			t.Fatalf("call %d failed", id)
		}
		return r
	}
	started, release := hold()
	eval(1, a, "read")
	wantClosed(t, started, "first evaluation")
	eval(2, a, "key=second")
	eval(3, a, "read")
	eval(4, a, "key=fourth")
	eval(5, b, "read")
	success(5)
	c.call(t, 6, `{"action":"screenshot","tab_id":"`+b+`"}`)
	image := false
	for _, item := range success(6).Content {
		image = image || item.Type == "image"
	}
	if !image {
		t.Fatal("second tab returned no image")
	}
	c.call(t, 7, `{"action":"new_tab"}`)
	tabFromReply(t, success(7).Content[0].Text)
	c.ping(t, 8)
	eval(9, a, "read")
	requireRefusal(t, c.result(t, 9), "this tab already has 4 calls running or waiting; retry after one answers")
	if n.creation(1).evaluations() != 1 {
		t.Fatal("queued evaluation ran before release")
	}
	release()
	success(1)
	success(2)
	if !strings.Contains(success(3).Content[0].Text, "key:second") {
		t.Fatal("read missed preceding write")
	}
	success(4)
	c.send(t, imageCall(10, map[string]any{"prompt": "one image"}))
	wantClosed(t, dial, "image dial")
	eval(11, b, "read")
	success(11)
	for id := 20; id <= 23; id++ {
		c.send(t, imageCall(id, map[string]any{}))
	}
	if r := c.result(t, 23); !r.IsError || !strings.Contains(r.Content[0].Text, "4 image requests") {
		t.Error("fifth image request did not identify the full queue")
	}
	close(resume)
	success(10)
	for id := 20; id <= 22; id++ {
		c.result(t, id)
	}

	started, release = hold()
	eval(12, a, "read")
	wantClosed(t, started, "evaluation before close")
	eval(13, a, "read")
	c.call(t, 14, `{"action":"close_tab","tab_id":"`+a+`"}`)
	success(14)
	release()
	c.result(t, 12)
	requireRefusal(t, c.result(t, 13), "no open tab has this tab_id")
}

func syncOnceHook(entered, release chan struct{}) func(context.Context) {
	var once sync.Once
	return func(context.Context) {
		once.Do(func() {
			close(entered)
			<-release
		})
	}
}
