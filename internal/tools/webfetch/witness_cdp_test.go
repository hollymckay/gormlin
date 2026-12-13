package webfetch

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
	"unicode/utf16"

	"github.com/gorilla/websocket"

	"github.com/jeffpierce/gormlin/internal/browser/dom"
	"github.com/jeffpierce/gormlin/internal/seam"
)

// cdpOpener stands in for cefFetchOpener in the witness: each Open is a new
// headless Edge tab (one CDP target), each Close closes it. Read and Extract
// run the real dom readers through an evaluator that keeps the CEF read
// bridge's limits (64K-unit expressions, 128K-unit results).
type cdpOpener struct {
	conn    *websocket.Conn
	writeMu sync.Mutex
	next    atomic.Int64
	mu      sync.Mutex
	pending map[int64]chan cdpMessage
	events  map[string]*cdpSession // by CDP session id
	opens   atomic.Int64
	closes  atomic.Int64
	lastMu  sync.Mutex
	last    dom.Extraction // the most recent whole extraction (the witness reference)
}

type cdpMessage struct {
	ID        int64           `json:"id"`
	Method    string          `json:"method"`
	SessionID string          `json:"sessionId"`
	Params    json.RawMessage `json:"params"`
	Result    json.RawMessage `json:"result"`
	Error     *struct {
		Message string `json:"message"`
	} `json:"error"`
}

func launchCDPOpener(t *testing.T) *cdpOpener {
	t.Helper()
	edge := os.Getenv("GORMLIN_FETCH_WITNESS_EDGE")
	if edge == "" {
		edge = `C:\Program Files (x86)\Microsoft\Edge\Application\msedge.exe`
	}
	profile := t.TempDir()
	cmd := exec.Command(edge, "--headless=new", "--remote-debugging-port=0", "--user-data-dir="+profile,
		"--no-first-run", "--no-default-browser-check", "--disable-extensions", "--disable-gpu", "about:blank")
	if err := cmd.Start(); err != nil {
		t.Fatalf("start edge: %v", err)
	}
	t.Cleanup(func() { _ = cmd.Process.Kill(); _, _ = cmd.Process.Wait() })
	var port string
	for deadline := time.Now().Add(20 * time.Second); port == "" && time.Now().Before(deadline); time.Sleep(200 * time.Millisecond) {
		if file, err := os.Open(filepath.Join(profile, "DevToolsActivePort")); err == nil {
			scanner := bufio.NewScanner(file)
			if scanner.Scan() {
				port = strings.TrimSpace(scanner.Text())
			}
			file.Close()
		}
	}
	if port == "" {
		t.Fatal("edge wrote no DevToolsActivePort")
	}
	var version struct {
		WS string `json:"webSocketDebuggerUrl"`
	}
	response, err := http.Get("http://127.0.0.1:" + port + "/json/version")
	if err != nil {
		t.Fatalf("version: %v", err)
	}
	defer response.Body.Close()
	if err := json.NewDecoder(response.Body).Decode(&version); err != nil {
		t.Fatalf("decode version: %v", err)
	}
	conn, _, err := websocket.DefaultDialer.Dial(version.WS, nil)
	if err != nil {
		t.Fatalf("dial browser: %v", err)
	}
	conn.SetReadLimit(64 << 20)
	o := &cdpOpener{conn: conn, pending: map[int64]chan cdpMessage{}, events: map[string]*cdpSession{}}
	t.Cleanup(func() { conn.Close() })
	go o.readLoop()
	return o
}

func (o *cdpOpener) readLoop() {
	for {
		var m cdpMessage
		if err := o.conn.ReadJSON(&m); err != nil {
			return
		}
		o.mu.Lock()
		if m.ID != 0 {
			if ch := o.pending[m.ID]; ch != nil {
				delete(o.pending, m.ID)
				ch <- m
			}
		} else if s := o.events[m.SessionID]; s != nil {
			s.event(m)
		}
		o.mu.Unlock()
	}
}

func (o *cdpOpener) call(ctx context.Context, session, method string, params any) (json.RawMessage, error) {
	id := o.next.Add(1)
	ch := make(chan cdpMessage, 1)
	o.mu.Lock()
	o.pending[id] = ch
	o.mu.Unlock()
	msg := map[string]any{"id": id, "method": method, "params": params}
	if session != "" {
		msg["sessionId"] = session
	}
	o.writeMu.Lock()
	err := o.conn.WriteJSON(msg)
	o.writeMu.Unlock()
	if err != nil {
		return nil, err
	}
	select {
	case m := <-ch:
		if m.Error != nil {
			return nil, fmt.Errorf("%s: %s", method, m.Error.Message)
		}
		return m.Result, nil
	case <-ctx.Done():
		o.mu.Lock()
		delete(o.pending, id)
		o.mu.Unlock()
		return nil, ctx.Err()
	}
}

func (o *cdpOpener) Open(ctx context.Context, url, _ string) (Session, error) {
	o.opens.Add(1)
	raw, err := o.call(ctx, "", "Target.createTarget", map[string]any{"url": "about:blank"})
	if err != nil {
		return nil, err
	}
	var target struct {
		TargetID string `json:"targetId"`
	}
	_ = json.Unmarshal(raw, &target)
	raw, err = o.call(ctx, "", "Target.attachToTarget", map[string]any{"targetId": target.TargetID, "flatten": true})
	if err != nil {
		return nil, err
	}
	var attached struct {
		SessionID string `json:"sessionId"`
	}
	_ = json.Unmarshal(raw, &attached)
	s := &cdpSession{o: o, target: target.TargetID, id: attached.SessionID, out: make(chan Event, 16),
		rc: seam.BrowserReadContext{BrowserID: o.opens.Load(), FrameID: "main", RendererID: "witness", ContextID: "ctx-" + attached.SessionID[:8]}}
	o.mu.Lock()
	o.events[s.id] = s
	o.mu.Unlock()
	for _, m := range []string{"Page.enable", "Network.enable"} {
		if _, err := o.call(ctx, s.id, m, map[string]any{}); err != nil {
			return nil, err
		}
	}
	if _, err := o.call(ctx, s.id, "Page.navigate", map[string]any{"url": url}); err != nil {
		return nil, err
	}
	return s, nil
}

type cdpSession struct {
	o          *cdpOpener
	target, id string
	out        chan Event
	status     int
	rc         seam.BrowserReadContext
}

// event runs under o.mu on the read loop.
func (s *cdpSession) event(m cdpMessage) {
	switch m.Method {
	case "Network.responseReceived":
		var p struct {
			Type     string `json:"type"`
			Response struct {
				Status int `json:"status"`
			} `json:"response"`
		}
		if json.Unmarshal(m.Params, &p) == nil && p.Type == "Document" {
			s.status = p.Response.Status
		}
	case "Page.loadEventFired":
		select {
		case s.out <- Event{Kind: EventLoadEnd, Aux: s.status}:
		default:
		}
	}
}

func (s *cdpSession) Events() <-chan Event { return s.out }

func (s *cdpSession) bridge(ctx context.Context, expected *seam.BrowserReadContext, expression string) (string, seam.BrowserReadContext, error) {
	if expected != nil && *expected != s.rc {
		return "", s.rc, errors.New("witness bridge: stale_context")
	}
	if len(utf16.Encode([]rune(expression))) > 64*1024 {
		return "", s.rc, errors.New("witness bridge: expression over 64K units")
	}
	raw, err := s.o.call(ctx, s.id, "Runtime.evaluate", map[string]any{"expression": expression, "returnByValue": true})
	if err != nil {
		return "", s.rc, err
	}
	var reply struct {
		Result struct {
			Value any `json:"value"`
		} `json:"result"`
		Exception *struct {
			Text string `json:"text"`
		} `json:"exceptionDetails"`
	}
	if err := json.Unmarshal(raw, &reply); err != nil || reply.Exception != nil {
		return "", s.rc, fmt.Errorf("witness bridge: evaluation failed: %v %v", err, reply.Exception)
	}
	text, ok := reply.Result.Value.(string)
	if !ok {
		return "", s.rc, errors.New("witness bridge: result_type")
	}
	if len(utf16.Encode([]rune(text))) > 128*1024 {
		return "", s.rc, errors.New("witness bridge: result_too_large")
	}
	return text, s.rc, nil
}

func (s *cdpSession) Read(ctx context.Context) (Page, error) {
	p, err := dom.NativeReadPage(ctx, s.bridge, "text", nil)
	if err != nil {
		return Page{}, err
	}
	return Page{URL: p.URL, Title: p.Title, Text: p.Text, Truncated: p.Truncated, TruncationReasons: p.TruncationReasons, DocumentReadyState: p.DocumentReadyState}, nil
}

func (s *cdpSession) Extract(ctx context.Context, selector string) (dom.Extraction, error) {
	ex, err := dom.NativeExtract(ctx, s.bridge, dom.ExtractRequest{Kind: dom.ExtractKindText, Selector: selector}, nil)
	if err == nil {
		s.o.lastMu.Lock()
		s.o.last = ex
		s.o.lastMu.Unlock()
	}
	return ex, err
}

func (s *cdpSession) Close(ctx context.Context) error {
	s.o.closes.Add(1)
	s.o.mu.Lock()
	delete(s.o.events, s.id)
	s.o.mu.Unlock()
	_, err := s.o.call(ctx, "", "Target.closeTarget", map[string]any{"targetId": s.target})
	return err
}
