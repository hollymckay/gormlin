package main

// browser_mcp_gate_test.go covers operator admission.

import (
	"context"
	"encoding/json"
	"flag"
	"io"
	"log/slog"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// While the operator holds a client's browser,
// that client's input actions are refused before they reach the page, its
// reads and captures still succeed, and no other client is refused; returning control admits input again.
func TestBrowserMCPGateOperatorRefuses(t *testing.T) {
	native, pool := newReadableFakeHeadlessPool(t)
	// Class 6: only a configured, separate launch root may supply the session's file input.
	t.Run("text root", func(t *testing.T) {
		dir := t.TempDir()
		private := t.TempDir()
		if err := os.Mkdir(filepath.Join(private, "child"), 0700); err != nil {
			t.Fatal(err)
		}
		arg := "--browser-mcp-text-root=" + dir
		var stderr strings.Builder
		var gate Gate
		if run([]string{arg}, io.Discard, &stderr, gate, nil) != exitUsage || !strings.Contains(stderr.String(), "requires --browser-mcp") {
			t.Fatal("text root alone must refuse")
		}
		var flags cliFlags
		fs := flag.NewFlagSet("browser", flag.ContinueOnError)
		flags.registerBrowserMCP(fs)
		if err := fs.Parse([]string{"--browser-mcp", arg}); err != nil {
			t.Fatal(err)
		}
		for _, bad := range []string{filepath.Dir(private), private, filepath.Join(private, "child"), "relative", filepath.Join(dir, "missing")} {
			if root, err := openBrowserTextRoot(bad, private); err == nil || !strings.Contains(err.Error(), "--browser-mcp-text-root") {
				if root != nil {
					root.Close()
				}
				t.Fatal("invalid launch root accepted or flag missing")
			}
		}
		if err := os.WriteFile(filepath.Join(dir, "input"), nil, 0600); err != nil {
			t.Fatal(err)
		}
		root, err := openBrowserTextRoot(flags.browserMCPTextRoot, private)
		if err != nil {
			t.Fatal(err)
		}
		defer root.Close()
		_, workers := newReadableFakeHeadlessPool(t)
		compose := withBrowserTextRoot(func(headlessHost, string, *slog.Logger) (browserMCPWorker, error) {
			return browserMCPWorker{workers: workers}, nil
		}, root)
		worker, err := compose(nil, private, slog.Default())
		if err != nil {
			t.Fatal(err)
		}
		session := worker.session(t.Context())
		client := fakeMCPClient{session: session, server: &browserMCPServer{}}
		client.server.mountBrowser(session.Dispatch)
		text, failed := client.call(t, map[string]any{"action": "type_into_selector", "selector": "input", "text_file": "input"})
		if !failed || !strings.Contains(text, "non-empty text_file content") {
			t.Fatalf("want configured file's empty-content refusal, got %s", text)
		}
	})
	first, second := newFakeMCPClient(t, pool), newFakeMCPClient(t, pool)
	for _, client := range []*fakeMCPClient{first, second} {
		if text, isError := client.evaluate(t, "open"); isError {
			t.Fatalf("opening call failed: %s", text)
		}
	}
	page := native.creation(1)

	first.session.mu.Lock()
	tab, err := first.session.takeoverTabLocked(takeoverTarget{session: string(first.session.id), tab: "tab-1"})
	first.session.mu.Unlock()
	if err != nil {
		t.Fatal("the requesting tab has no takeover gate")
	}
	tab.gate.enterOperator()
	before := page.evaluations()
	if text, failed := first.call(t, map[string]any{"action": "close_tab"}); !failed || !strings.Contains(text, errBrowserMCPOperator.Error()) {
		t.Fatal("operator-held tab was not protected against close")
	}
	if text, isError := first.evaluate(t, "page.secret=alpha"); !isError || !operatorRefusal(text) {
		t.Fatalf("evaluate in operator state answered %q (error %v), want ERR-TOOL-DENIED with the operator-control cause", text, isError)
	}
	if got := page.evaluations(); got != before {
		t.Fatalf("a refused evaluate reached the page: %d native evaluates, want %d", got, before)
	}
	if text, isError := first.call(t, map[string]any{"action": "read_page"}); !readSucceeded(text, isError) {
		t.Fatalf("read_page in operator state answered %q (error %v), want success with the page text %q", text, isError, readableFixtureText)
	}
	if text, isError := first.call(t, map[string]any{"action": "screenshot"}); !captureSucceeded(text, isError) {
		t.Fatalf("screenshot in operator state answered %q (error %v), want success with the 2x2 capture metadata", text, isError)
	}
	if text, isError := second.evaluate(t, "page.other=beta"); isError {
		t.Fatalf("another client's evaluate answered %q while the first client's operator held its browser, want it admitted", text)
	}

	line, err := stdioExchange(first.server.serve,
		profileCall(7, `{"action":"evaluate","script":"x=1","tab_id":"`+first.tab+`"}`))
	if err != nil {
		t.Fatalf("stdio exchange: %v (reply %q)", err, line)
	}
	var reply struct {
		ID     int `json:"id"`
		Result *struct {
			Content []struct {
				Text string `json:"text"`
			} `json:"content"`
			IsError bool `json:"isError"`
		} `json:"result"`
	}
	if err := json.Unmarshal([]byte(line), &reply); err != nil || reply.ID != 7 || reply.Result == nil || !reply.Result.IsError ||
		len(reply.Result.Content) != 1 || !operatorRefusal(reply.Result.Content[0].Text) {
		t.Fatalf("stdio reply = %q, want id 7 with isError and the operator-control cause", line)
	}
	if got := page.evaluations(); got != before {
		t.Fatalf("the stdio evaluate reached the page: %d native evaluates, want %d", got, before)
	}

	tab.gate.returnToAgent()
	if text, isError := first.evaluate(t, "page.secret=alpha"); isError || page.evaluations() != before+1 {
		t.Fatalf("evaluate after control returned answered %q (error %v) with %d native evaluates, want admitted once", text, isError, page.evaluations()-before)
	}
}

// A transition that completes before a call's
// admission refuses it with no page effect; a call admitted before the
// transition completes runs to its own end.
func TestBrowserMCPGateAdmissionOrder(t *testing.T) {
	t.Run("operator_before_admission", func(t *testing.T) {
		native, pool := newFakeHeadlessPool(t)
		client := newFakeMCPClient(t, pool)
		if text, isError := client.evaluate(t, "open"); isError {
			t.Fatalf("opening call failed: %s", text)
		}
		page := native.creation(1)
		transitioned := make(chan struct{})
		go func() {
			client.gate().enterOperator()
			close(transitioned)
		}()
		select {
		case <-transitioned:
		case <-time.After(5 * time.Second):
			t.Fatal("the operator transition did not complete within 5 s")
		}
		before := page.evaluations()
		if text, isError := client.evaluate(t, "late=1"); !isError || !operatorRefusal(text) || page.evaluations() != before {
			t.Fatalf("evaluate after the transition answered %q (error %v) with %d native evaluates, want the operator refusal and none",
				text, isError, page.evaluations()-before)
		}
	})
	t.Run("admission_before_operator", func(t *testing.T) {
		native, pool := newFakeHeadlessPool(t)
		client := newFakeMCPClient(t, pool)
		if text, isError := client.evaluate(t, "open"); isError {
			t.Fatalf("opening call failed: %s", text)
		}
		page := native.creation(1)
		parked, release := make(chan struct{}), make(chan struct{})
		page.mu.Lock()
		page.inEvaluate = func(ctx context.Context) {
			close(parked)
			select {
			case <-release:
			case <-ctx.Done():
			}
		}
		page.mu.Unlock()
		type answer struct {
			text    string
			isError bool
		}
		answered := make(chan answer, 1)
		go func() {
			text, isError := client.evaluate(t, "admitted=1")
			answered <- answer{text, isError}
		}()
		select {
		case <-parked:
		case <-time.After(5 * time.Second):
			t.Fatal("the admitted evaluate did not reach the page within 5 s")
		}
		client.gate().enterOperator()
		close(release)
		select {
		case got := <-answered:
			if got.isError || !strings.Contains(got.text, "admitted:1") {
				t.Fatalf("the call admitted before the transition answered %q (error %v), want it finished", got.text, got.isError)
			}
		case <-time.After(5 * time.Second):
			t.Fatal("the admitted evaluate did not finish within 5 s of its release")
		}
	})
}
