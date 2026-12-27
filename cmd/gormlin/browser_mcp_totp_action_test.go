//go:build linux

package main

// browser_mcp_totp_action_test.go covers authenticator view closure.

import (
	"io"
	"log/slog"
	"slices"
	"strings"
	"testing"
	"time"
)

// Class 6: after a fill no way out of this connection, nor of the next one, shows what a page shows until the code's next period has ended.
func TestBrowserMCPTOTPActionClosedView(t *testing.T) {
	r := newTOTPRig(t)
	c := r.connect(t, "alpha")
	second := c.open(t)
	reply, _ := c.call(t, totpFill)
	if want := `{"action":"fill_totp","confirmed":false,"issuer":"A","label":"x","outcome":"placed"}`; reply != want || r.site.typedNow() != "287082" {
		t.Fatalf("fill_totp = %q typing %q, want %s typing 287082", reply, r.site.typedNow(), want)
	}
	r.site.popup = true
	for _, way := range []string{
		`{"action":"read_page"}`, `{"action":"read_page","format":"elements"}`, `{"action":"read_page","cursor":"before"}`,
		`{"action":"screenshot"}`, `{"action":"scroll","direction":"down"}`, `{"action":"type_into_selector","selector":"#code","text":""}`,
		`{"action":"select_option","selector":"#s","option_text":"a"}`, `{"action":"back"}`, `{"action":"forward"}`, `{"action":"reload"}`,
		`{"action":"stop"}`, totpFill, `{"action":"fill_totp","selector":"#code","label":"nobody"}`,
	} {
		for _, tab := range []string{c.tab, second} {
			if text, isError := c.on(t, tab, way); !isError || !strings.Contains(text, totpClosed) || !strings.Contains(text, "60 s") {
				t.Errorf("%s = %q (error %v), want the refusal naming 60 s", way, text, isError)
			} else {
				totpClean(t, way, text)
			}
		}
	}
	text, _ := c.call(t, `{"action":"evaluate","script":"1"}`)
	totpClean(t, "evaluate", text)
	r.site.slow = 2 * time.Second
	start := r.clock.mono()
	hit, hitError := c.call(t, `{"action":"click_selector","selector":"#code"}`)
	r.clock.waited(t)
	hitTook := r.clock.mono().Sub(start)
	start = r.clock.mono()
	miss, missError := c.call(t, `{"action":"click_selector","selector":"#miss"}`)
	r.clock.waited(t)
	if missTook := r.clock.mono().Sub(start); hitTook != missTook || !slices.Equal(r.clock.waits, []time.Duration{6 * time.Second, 6 * time.Second}) {
		t.Errorf("click answered after %v on a hit and %v on a miss, asking the clock for %v; want one fixed time", hitTook, missTook, r.clock.waits)
	}
	if hit != miss || hitError != missError || !strings.Contains(hit, totpClosed) {
		t.Errorf("click hit = %q (%v), miss = %q (%v), want one fixed answer", hit, hitError, miss, missError)
	}
	totpClean(t, "click", hit+miss)
	// A popup the page opens only after the click has answered.
	r.site.popups.Add(1)
	if text, _ = c.call(t, totpFill); strings.Contains(text, "new window") {
		t.Errorf("a refused fill_totp told a popup of the closed view: %q", text)
	}
	r.site.popups.Add(1)
	r.clock.waits = nil
	var gone []string
	var took []time.Duration
	for _, url := range []string{"https://other.test/", "https://other.test/never"} {
		start = r.clock.mono()
		text, _ = c.call(t, `{"action":"navigate","url":"`+url+`"}`)
		r.clock.waited(t)
		gone, took = append(gone, text), append(took, r.clock.mono().Sub(start))
	}
	if took[0] != took[1] || !slices.Equal(r.clock.waits, []time.Duration{6 * time.Second, 6 * time.Second}) {
		t.Errorf("navigate answered after %v (load ends, load never ends), asking the clock for %v; want one fixed time", took, r.clock.waits)
	}
	if gone[0] != gone[1] || !strings.Contains(gone[0], totpClosed) {
		t.Errorf("navigate = %q, want one fixed answer", gone)
	}
	totpClean(t, "navigate", gone[0]+gone[1])
	r.site.popups.Add(1)
	r.site.document++
	if text, _ = c.on(t, second, `{"action":"read_page"}`); !strings.Contains(text, totpClosed) {
		t.Errorf("a tab on a new document read %q", text)
	}
	totpClean(t, "log", r.logs.String())
	r.site.popup = false
	r.site.popups.Add(1) // no call takes it before the view opens
	r.clock.set(90)
	if text, _ = c.call(t, `{"action":"click_selector","selector":"#code"}`); strings.Contains(text, "new window") {
		t.Errorf("a popup of the closed view was told later: %q", text)
	}
	r.site.popups.Add(1)
	if text, _ = c.call(t, `{"action":"click_selector","selector":"#code"}`); !strings.Contains(text, "new window") {
		t.Errorf("a popup after the opening was not told: %q", text)
	}
	c.end()

	r.clock.set(89)
	next := r.connect(t, "alpha")
	if text, _ = next.call(t, `{"action":"read_page"}`); !strings.Contains(text, totpClosed) || !strings.Contains(text, " 1 s") {
		t.Fatalf("a new connection 1 s before the end read %q", text)
	}
	r.clock.set(90)
	if next.closed(t) {
		t.Fatal("the view did not open at the end of the next period")
	}
}

// totpPanicLine gives a closed call its time once the view has logged the panic.
type totpPanicLine struct{ clock *totpClock }

func (l totpPanicLine) Write(line []byte) (int, error) {
	if strings.Contains(string(line), "closed view panicked") {
		l.clock.act(l.clock.clicked)
	}
	return len(line), nil
}

// Class 4 and 6: a closed step that panics leaves the server running, answers as ever and logs nothing of the panic's value.
func TestBrowserMCPTOTPActionPanic(t *testing.T) {
	r := newTOTPRig(t)
	r.pool.log = slog.New(slog.NewTextHandler(io.MultiWriter(r.logs, totpPanicLine{r.clock}), nil))
	c := r.connect(t, "alpha")
	c.filled(t)
	var texts []string
	for _, selector := range []string{"#panic", "#code"} {
		text, _ := c.call(t, `{"action":"click_selector","selector":"`+selector+`"}`)
		r.clock.waited(t)
		texts = append(texts, text)
	}
	if texts[0] != texts[1] || !strings.Contains(texts[0], totpClosed) ||
		!slices.Equal(r.clock.waits, []time.Duration{6 * time.Second, 6 * time.Second}) {
		t.Errorf("click = %q asking the clock for %v; want one fixed text at one fixed time", texts, r.clock.waits)
	}
	if !strings.Contains(r.logs.String(), "closed view panicked") {
		t.Error("the panic was not logged")
	}
	totpClean(t, "log", r.logs.String())
}

// Class 6: a closed close_tab answers at one fixed time with one fixed text, whether the tab retired at once or is held.
func TestBrowserMCPTOTPActionCloseTab(t *testing.T) {
	r := newTOTPRig(t)
	c := r.connect(t, "alpha")
	var tabs []string
	var creations []*fakeHeadlessCreation
	for range 2 {
		tabs = append(tabs, c.open(t))
		n, _ := r.native.counts()
		creations = append(creations, r.native.creation(n-1))
	}
	c.filled(t)
	var texts []string
	for i, held := range []bool{false, true} {
		r.native.manual = held // a manual creation does not retire on its own
		reply := make(chan string, 1)
		go func() { text, _ := c.on(t, tabs[i], `{"action":"close_tab"}`); reply <- text }()
		select {
		case <-r.clock.asked:
			if held {
				totpAwait(t, creations[i].abandoned)
			} else {
				totpAwait(t, creations[i].retired)
			}
			if len(reply) != 0 {
				t.Errorf("held %v: close_tab answered before its time", held)
			}
			r.clock.act(r.clock.clicked)
			texts = append(texts, <-reply)
			r.clock.waited(t)
		case text := <-reply:
			t.Errorf("held %v: close_tab answered %q without asking for a fixed time", held, text)
			texts = append(texts, text)
		}
	}
	r.native.manual = false
	creations[1].retire()
	creations[1].exitPump()
	if texts[0] != texts[1] || !strings.Contains(texts[0], totpClosed) ||
		!slices.Equal(r.clock.waits, []time.Duration{6 * time.Second, 6 * time.Second}) {
		t.Errorf("close_tab = %q asking the clock for %v; want one fixed text at one fixed time", texts, r.clock.waits)
	}

	// new_tab is refused alike with one tab and with four of which one is closing: the tab count tells nothing.
	newTab := func() string {
		text, isError := c.call(t, `{"action":"new_tab"}`)
		if !isError {
			t.Errorf("new_tab while closed = %q", text)
		}
		return text
	}
	r.clock.set(40) // 50 s before the first fill's end
	one := newTab()
	r.clock.set(120)
	held := c.open(t)
	n, _ := r.native.counts()
	creation := r.native.creation(n - 1)
	c.open(t)
	c.open(t)
	c.filled(t)
	r.native.manual = true
	reply := make(chan string, 1)
	go func() { text, _ := c.on(t, held, `{"action":"close_tab"}`); reply <- text }()
	totpAwait(t, r.clock.asked)
	totpAwait(t, creation.abandoned)
	r.clock.act(r.clock.clicked)
	<-reply
	r.clock.set(130) // 50 s before the second fill's end
	if four := newTab(); four != one || !strings.Contains(one, totpClosed) {
		t.Errorf("new_tab while closed = %q with one tab and %q with four, one closing", one, four)
	}
	r.native.manual = false
	creation.retire()
	creation.exitPump()
}
