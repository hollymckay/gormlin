package main

// browser_mcp_totp.go covers authenticator session view.

// browser_mcp_totp.go -- fill_totp and the closed view: from the moment a code
// is typed, no reply of this profile carries what a page shows until the period
// after the code's own has ended.

import (
	"context"
	"strings"
	"sync"
	"time"

	"github.com/jeffpierce/gormlin/internal/tools"
	browsertools "github.com/jeffpierce/gormlin/internal/tools/browser"
)

const (
	browserMCPFillTOTP = "fill_totp"
	// browserMCPTOTPClosedName under the profile root holds the view's end in unix seconds, so the next connection starts closed too.
	browserMCPTOTPClosedName = "totp-closed"
	// browserMCPTOTPClosedMax is two of the longest period, the longest a view stays closed.
	browserMCPTOTPClosedMax = 2 * browserMCPTOTPMaxPeriod * time.Second
	// browserMCPTOTPDrain is a screenshot's own bound; a view not closed by then types nothing.
	browserMCPTOTPDrain = browserMCPResolveTimeout
	// browserMCPTOTPMinLeft is the least time a code must still live when it is typed.
	browserMCPTOTPMinLeft = 5 * time.Second
	// A closed click, close_tab or navigate and a submit run under the step timeout and are answered at one later time, so no time tells hit from miss.
	// The closed answer is above close_tab's own 5 s wait and above a click's input units, each bounded by cef's 1 s inputDeliveryTimeout.
	browserMCPTOTPStepTimeout  = 3 * time.Second
	browserMCPTOTPClosedAnswer = 6 * time.Second
	browserMCPTOTPSubmitAnswer = 10 * time.Second
)

type browserMCPTOTPViewKey struct{}

// browserMCPTOTPPage is the page's document pin and native fill; headlessDOM implements it.
type browserMCPTOTPPage interface {
	Document(context.Context) (browsertools.FillDocument, error)
	Fill(context.Context, browsertools.FillDocument, string, string) string
}

// browserMCPTOTPView is one connection's admission of calls that show a page, across all its tabs.
type browserMCPTOTPView struct {
	session *browserMCPSession
	// now is the wall clock of codes; mono and after time the view's end and every wait.
	now, mono func() time.Time
	after     func(time.Duration) <-chan time.Time

	mu      sync.Mutex
	loaded  *headlessLease // whose stored end was read
	until   time.Time      // on mono
	closing bool           // one fill is under way
	hidden  bool           // popup counts from a closed time may still stand
	running int            // admitted calls whose reply may show a page
	idle    chan struct{}  // closed when running reaches 0 under a fill
	last    map[browserMCPTOTPHandle]int64

	told bool // the unconfirmed accounts were named to this connection; memory only, so a kill says it again

	warned bool // this closure has already reported a download failure
}

func newBrowserMCPTOTPView(s *browserMCPSession) *browserMCPTOTPView {
	v := &browserMCPTOTPView{session: s, now: time.Now, mono: time.Now, after: time.After, last: map[browserMCPTOTPHandle]int64{}}
	if s.profile != nil && s.profile.now != nil {
		v.now = s.profile.now
	}
	return v
}

// dispatch admits one call: while closed only close_tab, navigate and click_selector run, with a fixed answer.
func (v *browserMCPTOTPView) dispatch(ctx context.Context, call tools.ToolCall) (tools.ToolResult, error) {
	ctx = context.WithValue(ctx, browserMCPTOTPViewKey{}, v)
	action := browserMCPAction(call.Arguments)
	v.load()
	v.hidePopups(nil)
	notice, _ := ctx.Value(tabPopupKey{}).(*tabPopup)
	defer v.hidePopups(notice)
	if action == browserMCPFillTOTP {
		return v.session.Dispatch(ctx, call)
	}
	v.mu.Lock()
	left := v.until.Sub(v.mono())
	if left <= 0 && !v.closing {
		v.running++
		v.mu.Unlock()
		defer v.done()
		return v.session.Dispatch(ctx, call)
	}
	v.mu.Unlock()
	if action != "navigate" && action != "click_selector" && action != "close_tab" {
		return browserMCPTOTPRefusal(left)
	}
	// close_tab too: a page's handler may hold the tab's retiring; navigate's load goes on after the step's wait ends.
	v.finish(ctx, v.after(browserMCPTOTPClosedAnswer), func(step context.Context) {
		// Its own popup holder: a step that outlives the answer writes nothing the reply reads.
		_, _ = v.session.Dispatch(context.WithValue(step, tabPopupKey{}, &tabPopup{}), call)
	})
	return tools.ToolResult{Content: "browser MCP: " + action + " was handed to the tab; whether it did anything is not told after a TOTP fill"}, nil
}

// notices is one reply's tail: the profile's notices with the accounts, then the tab's downloads.
// A page can name a file after the code, so downloads stay in the book while the view is closed.
func (v *browserMCPTOTPView) notices(tab string, good bool) []string {
	out := v.accountNotices(good)
	v.load()
	v.mu.Lock() // held over the reading, so no fill types a code between the look and the names
	defer v.mu.Unlock()
	if v.closing || v.until.After(v.mono()) {
		if book, ok := v.session.workers.downloads.(interface{ hasFailure() bool }); ok && !v.warned && book.hasFailure() {
			v.warned = true
			out = append(out, "A download did not come through; any available name will follow when the page can be read again.")
		}
		return out
	}
	return append(out, v.session.downloadNotices(tab)...)
}

// accountNotices adds the unconfirmed accounts to the connection's first successful reply outside a closed view.
func (v *browserMCPTOTPView) accountNotices(good bool) []string {
	out := v.session.notices(good)
	if !good {
		return out
	}
	v.load() // a connection's first new_tab is answered before its stored end was read
	v.session.mu.Lock()
	lease := v.session.lease
	v.session.mu.Unlock()
	v.mu.Lock()
	told := v.told
	v.mu.Unlock()
	if told || lease == nil || lease.profile == nil {
		return out
	}
	store, err := lease.profile.totp()
	if err != nil {
		return out
	}
	var names []string
	if store.with(func(record browserMCPTOTPRecord) error {
		names = record.unconfirmed(v.now())
		return nil
	}) != nil {
		return out
	}
	// One step under the closing's lock: a view that closed during the read is told nothing and stays untold.
	v.mu.Lock()
	defer v.mu.Unlock()
	if v.told || v.closing || v.until.After(v.mono()) {
		return out
	}
	v.told = true
	if len(names) == 0 {
		return out
	}
	return append(out, "Authenticator accounts not confirmed: "+strings.Join(names, "; ")+". The site may already ask for their codes. Check there, then use confirm_totp after a sign-in. Only the user can remove one, with their own step on the host. Tell the user.")
}

// hidePopups takes and drops the popup counts while the view is closed, and once more at the first call after it opened;
// a popup that comes between the end time and that call is lost with them.
func (v *browserMCPTOTPView) hidePopups(notice *tabPopup) {
	// The count is taken before the view is looked at, so no later typing can add to what this reply tells.
	if notice != nil && notice.source != nil {
		notice.source = takenPopups(notice.source.takePopups())
	}
	v.mu.Lock()
	defer v.mu.Unlock()
	closed := v.closing || v.until.After(v.mono())
	if closed || v.hidden {
		v.session.dropPopups()
	}
	if closed && notice != nil {
		notice.source = nil
	}
	v.hidden = closed
}

// finish starts step under its own deadline and returns when answer fires, however far step got.
func (v *browserMCPTOTPView) finish(ctx context.Context, answer <-chan time.Time, step func(context.Context)) {
	bounded, cancel := context.WithTimeout(ctx, browserMCPTOTPStepTimeout)
	defer cancel()
	go func() {
		// Outside the registry's recover, a panic here would end the process; its value can carry page text.
		defer func() {
			if recover() != nil {
				v.session.log.Error("browser MCP: a step of a closed view panicked", "module", "browser", "effect", "the step was abandoned", "cause", "panic")
			}
		}()
		step(bounded)
	}()
	select {
	case <-answer:
	case <-ctx.Done():
	}
}

func (v *browserMCPTOTPView) done() {
	v.mu.Lock()
	defer v.mu.Unlock()
	v.running--
	if v.running == 0 && v.idle != nil {
		close(v.idle)
		v.idle = nil
	}
}
