package browser

import (
	"context"
	"fmt"
	"os"
	"strconv"
	"strings"

	"github.com/jeffpierce/gormlin/internal/browser/dom"
	"github.com/jeffpierce/gormlin/internal/browser/readsnap"
	"github.com/jeffpierce/gormlin/internal/objects"
	"github.com/jeffpierce/gormlin/internal/tools"
)

const (
	// FamilyName is the tool name advertised to the provider.
	FamilyName = "browser"

	// Typed error codes. CodeUnknown/CodeDenied reuse the fs family's exact
	// stable strings (internal/tools/fs/family.go) since both are the same
	// tools-contract vocabulary (ERR-TOOL-*). CodeTarget and CodeCapture are
	// new to this family (hazard refusal and
	// black-capture rules).
	CodeUnknown = "ERR-TOOL-UNKNOWN"
	CodeDenied  = "ERR-TOOL-DENIED"
	CodeTarget  = "ERR-BROWSER-TARGET"
	CodeCapture = "ERR-BROWSER-CAPTURE"
	// CodeInputRefused identifies the native input unit the host declined
	// before dispatch.
	CodeInputRefused = "ERR-BROWSER-INPUT-REFUSED"
	// CodeInputDeliveryUnconfirmed means the unit was sent and its effect is uncertain.
	CodeInputDeliveryUnconfirmed = "ERR-BROWSER-INPUT-DELIVERY-UNCONFIRMED"
)

// Error is this family's typed error, matching the fs family's shape
// (internal/tools/fs/family.go's Error) so callers can errors.As across both
// families identically.
type Error struct {
	Code    string
	Action  string
	Message string
	Hazard  string // set only for CodeTarget: HazardCovered/HazardOffViewport/HazardDisabled
	Cause   error
	// Uncertain: some input may have reached the page (Error.EffectUncertain).
	Uncertain bool
}

func (e *Error) Error() string {
	if e == nil {
		return "<nil>"
	}
	if e.Hazard != "" {
		return fmt.Sprintf("%s (%s): %s [hazard=%s]", e.Code, e.Action, e.Message, e.Hazard)
	}
	if e.Action != "" {
		return fmt.Sprintf("%s (%s): %s", e.Code, e.Action, e.Message)
	}
	return fmt.Sprintf("%s: %s", e.Code, e.Message)
}

func (e *Error) Unwrap() error { return e.Cause }

func newError(code, action, message string, cause error) *Error {
	return &Error{Code: code, Action: action, Message: message, Cause: cause}
}

func newTargetError(action string, target Target) *Error {
	return &Error{
		Code:    CodeTarget,
		Action:  action,
		Message: fmt.Sprintf("target is not safe to drive: %s", target.Reason),
		Hazard:  target.Hazard,
	}
}

// FamilyDefinition describes the visible browser and its spawned workers.
func FamilyDefinition() tools.ToolDefinition {
	return tools.ToolDefinition{
		Name: FamilyName,
		Description: "Drive the embedded browser: navigate, read_page, read_accessibility_tree, audit_accessibility, measure_contrast, " +
			"click_selector, type_into_selector, select_option, evaluate, scroll, screenshot, batch, new_tab, list_tabs, switch_tab, close_tab, handle_dialog, back, forward, reload, stop, home. " +
			"Interactive and root runs drive the operator's visible browser. A spawned child or DAG worker gets its own invisible one-page browser with a fresh profile (no operator logins or tabs), released when its run ends; new_tab, read_accessibility_tree, audit_accessibility, measure_contrast, webmcp_list and webmcp_call are unavailable there. " +
			"The operator controls input: after Take the wheel or Stop agent, input actions are refused with the cause until they choose Allow agent again. " +
			"The operator's own browser clicks and shortcuts always act, even while you drive; your next action after one is not done and returns operator_took_over: re-read the page, then act. " +
			"navigate (url), back, forward, reload and new_tab (optional url, default about:blank) return when the command is sent, usually before the page finishes loading; call read_page to see the result. A site_blocks entry names a refused request and its rule. A late refusal may appear in a subsequent browser call. " +
			pageReads + "Snapshots last 10 minutes idle, at most 4 per tab, and a cursor works only on its own tab. " + pageActions +
			"batch runs steps in order on the page shown, for example {\"action\":\"batch\",\"actions\":[{\"action\":\"click_selector\",\"selector\":\"#start\"},{\"action\":\"type_into_selector\",\"selector\":\"#start\",\"text\":\"09:00\"}]}; each step is the arguments of one single browser call other than batch. After a step that goes to another page or tab, later steps can read there but not act. " +
			"A step waits up to 5 s for its selector to match. The batch stops at the first failed step, or when a new document replaces the page, and reports every step. " +
			"read_accessibility_tree returns Chromium's main-frame roles, names and states as nodes, paged from one snapshot of the whole tree like read_page (cursor, from_end, limit up to 1000, total_items); it takes no selector (ERR-BROWSER-SELECTOR-UNSUPPORTED: Chromium reads the whole tree), a tree over Chromium's 48 MiB read cap or over 8 MiB of nodes is ERR-BROWSER-SIZE-LIMIT, and a tree not read within 5 s is ERR-BROWSER-TIME-BUDGET (size unknown; reading again will not help): for both, use read_page (format text or elements) with a selector. Any other failed tree read is ERR-BROWSER-AX-UNAVAILABLE with its native cause: use read_page (format text or elements) instead. If the tab navigates while a fresh read is being stored, the read walks again once, then answers ERR-BROWSER-CURSOR-STALE. audit_accessibility runs axe-core; measure_contrast reads computed colors for a selector. " +
			"list_tabs returns each tab's id, url, title, loading, pinned and active state and any open dialog. switch_tab (tab_id) makes that tab the one you drive and the operator sees. close_tab (tab_id) closes it; unpin a pinned tab first, and closing the last tab navigates it home instead. If the page asks before closing, the receipt is pending with error_code close_waits_on_dialog. " +
			"While a tab shows an alert, confirm, prompt or beforeunload dialog, page actions fail with ERR-BROWSER-DIALOG until handle_dialog answers it (dialog_action accept or dismiss; text answers a prompt; tab_id defaults to the active tab). Navigating clears it. " +
			"stop cancels the current load; home opens the operator's home page.",
		InputSchema: []byte(browserSchemaStart + `"navigate","read_page","read_accessibility_tree","audit_accessibility","measure_contrast","click_selector","type_into_selector","scroll","screenshot","new_tab","back","forward","reload","stop","home","list_tabs","switch_tab","close_tab","select_option","evaluate","handle_dialog","batch"]},` +
			`"actions":{"type":"array","minItems":1,"items":{"type":"object"}},` +
			`"dialog_action":{"type":"string","enum":["accept","dismiss"]},` + browserFields("read_page / read_accessibility_tree", "tab", tabField)),
	}
}

const pageReads = "read_page format text (default) reads the main/article region, or the body; format elements reads headings, links, buttons, fields and images (tag, role, label, selector, box). A read without cursor takes a fresh snapshot of the WHOLE content in one walk, kept host-side, and returns one page: content, position, end, page_size, exact total_chars (text, UTF-16 units) or total_items (elements), next_cursor (absent on the last page), prev_cursor (absent on the first), snapshot_taken_at, snapshot_age_ms. " +
	"Pass cursor=next_cursor or prev_cursor (same format) for the neighbouring page of that same snapshot: no new walk, so pages never skip or repeat while the live page changes; read without a cursor to see changes. from_end:true returns the last page (a chat's newest messages); step back with prev_cursor. selector scopes the read to the first match and reports match_count. offset (text) starts the fresh page at that character. limit is the page size: text up to 100000 (default 20000), elements up to 1000 (default 256, about 20000 JSON bytes a page). "

const pageActions = "Refusals (typed; nothing is cut silently): ERR-BROWSER-CURSOR-STALE (reason expired, evicted, navigated, closed, or unknown when the drop is too old to name) and ERR-BROWSER-CURSOR-INVALID (malformed, version, foreign_store after a restart, signature, wrong_owner, wrong_kind, position): read again without a cursor; ERR-BROWSER-SIZE-LIMIT over 8 MiB of content (measured size and cap given) and ERR-BROWSER-TIME-BUDGET when the walk passes 3 s or the page does not answer a read within 5 s: pass a selector; ERR-BROWSER-SELECTOR-NO-MATCH (no element matches) and ERR-BROWSER-SELECTOR-INVALID (empty, over 1024 bytes, or not CSS). " +
	"Element form fields show their current value (checked for checkboxes and radios); password, hidden, file, card, one-time-code and masked fields are withheld with value_withheld and the reason. " +
	"Reads and input act on the current page; if it changed since your last read, a fresh read says page_changed. " +
	"type_into_selector types text into selector (submit:true also submits) and reads the value back: observed, withheld for sensitive fields, or failed. " +
	"For type_into_selector supply exactly one of text or text_file (UTF-8, at most 131072 bytes under the configured text root, one final newline removed). text_file sets the field in one step without typing; submit separately. placed is the document's own report. After a fill attempt, read_page, the element list and readback withhold every text field of that origin until this tab closes (a select still shows its choice); other tabs do not withhold it. Evaluate and screenshot can still show the value. " +
	"scroll takes direction up/down/left/right and amount in CSS pixels, wheels at the viewport center, and reports what moved or scroll_no_effect. " +
	"select_option picks a native select option by option_text and/or option_value (match_mode exact, the default, or contains) and reports whether it took; for a custom dropdown, click_selector the dropdown and then the option. " +
	evaluateHelp

const browserSchemaStart = `{"type":"object","additionalProperties":false,"required":["action"],"properties":{"action":{"type":"string","enum":[`
const tabField = `"tab_id":{"type":"string","minLength":1,"maxLength":128},`

func browserFields(reads, owner, tab string) string {
	return `"direction":{"type":"string","enum":["up","down","left","right"]},` +
		`"amount":{"type":"integer","minimum":1,"maximum":2147483647},` +
		`"url":{"type":"string"},` +
		`"format":{"type":"string","enum":["text","elements"]},` +
		`"offset":{"type":"integer","minimum":0,"description":"read_page format=text only, without cursor: UTF-16 character offset into a fresh snapshot of the whole readable text for the first page served (default 0)."},` +
		`"cursor":{"type":"string","minLength":1,"maxLength":4096,"description":"` + reads + `: next_cursor or prev_cursor from an earlier read of the same ` + owner + `, action and format; serves that page from the stored snapshot."},` +
		`"from_end":{"type":"boolean","description":"` + reads + ` without cursor: return the last page of the fresh snapshot."},` +
		`"limit":{"type":"integer","minimum":1,"maximum":100000,"description":"` + reads + ` page size: text characters (max 100000, default 20000) or items (max 1000, default 256)."},` +
		`"selector":{"type":"string"},` +
		`"text":{"type":"string"},` +
		`"text_file":{"type":"string","maxLength":1024,"description":"Relative path of at most 1024 bytes under the configured text root."},` +
		tab + optionFields
}

var optionFields = `"option_text":{"type":"string"},` +
	`"option_value":{"type":"string"},` +
	`"match_mode":{"type":"string","enum":["exact","contains"]},` +
	`"script":{"type":"string","minLength":1,"maxLength":` + strconv.Itoa(dom.MaxScriptUnits) + `},` +
	`"submit":{"type":"boolean"}` +
	`}}`

// Family holds the resolved dependencies this family's actions need. The
// join constructs one Family (BrowserHost from internal/browser/cef, DOM from
// internal/browser/dom, Objects from the immutable object store) and registers it.
type Family struct {
	TextFileRoot     *os.Root // Nil disables file input.
	AdmitMutation    func(context.Context, string) (context.Context, error)
	ReadHostSnapshot func() ReadHostSnapshot
	Navigation       Navigation
	NewTab           NewTab
	ListTabs         ListTabs
	// Document names the document the bound browser shows; Project-mode page
	// reads and screenshots are refused without it (file_tab_boundary.go).
	Document DocumentReader
	// GuardFileNavigation holds the pages a Project-mode run drives to the read
	// boundary (file_navigation_gate.go).
	GuardFileNavigation GuardFileNavigation
	SwitchTab           TabChange
	CloseTab            TabChange
	// AnswerDialog answers a pending page JavaScript dialog (nil: none can be answered).
	AnswerDialog DialogAnswer
	Host         BrowserHost
	DOM          DOM
	Objects      *objects.Store
	Policy       tools.Policy
	// GuardTarget refuses an action aimed at a secure tab (nil: no secure tabs).
	GuardTarget GuardTarget
	SiteBlocks  func(context.Context, string) SiteBlocks
	BeginAction func(context.Context, string, string) (context.Context, func() error, error)
	// TakeOperatorMark reports the person's browser use since this operation's
	// last call (operator_took_over.go). nil: no person shares this browser.
	TakeOperatorMark TakeOperatorMark
	// Snapshots: read snapshots shared by visible and headless (nil: process default).
	Snapshots *readsnap.Store

	// read remembers the last page read, for the page_changed note.
	read lastRead
	// stopped is a file navigation the read boundary stopped, not yet reported.
	stopped stoppedFiles
}

const (
	takeoverAction    = "request_takeover"
	takeoverReasonMax = 200
	// TakeoverRequired is the whole result of a takeover that ended without the operator's hand-back.
	TakeoverRequired = "takeover_required"
	// TakeoverHandedBack is the result after the operator's trusted hand-back; the parked action is never replayed.
	TakeoverHandedBack = "The operator handed the browser back, so you may continue; re-read the page before acting."
)

// RequestTakeover is the server's typed takeover signal: it parks the call
// on the server-resolved active tab until a trusted hand-back (true) or any
// other end (false); an error means no park was made.
type RequestTakeover func(ctx context.Context, activeTab string) (handedBack bool, err error)

type takeoverKey struct{}

// WithTakeover attaches the server's signal; only the server's own dispatch sets it, so no call argument can supply one.
func WithTakeover(ctx context.Context, signal RequestTakeover) context.Context {
	return context.WithValue(ctx, takeoverKey{}, signal)
}

// takeoverReason accepts one nonblank line of at most takeoverReasonMax bytes.
func takeoverReason(params map[string]any) error {
	reason, ok := params["reason"].(string)
	switch {
	case !ok || strings.TrimSpace(reason) == "":
		return fmt.Errorf("reason is required: one line saying why a person must act")
	case strings.ContainsAny(reason, "\r\n  \u0085"):
		return fmt.Errorf("reason must be one line")
	case len(reason) > takeoverReasonMax:
		return fmt.Errorf("reason exceeds %d bytes", takeoverReasonMax)
	}
	return nil
}

// requestTakeover runs after the permission and target checks and before any
// browser action. The park is bound to the active tab the family resolves,
// never a caller's tab_id, which may only repeat it. After a hand-back the
// person's mark is taken as for any mutating action, so its not-done receipt
// is kept; no AdmitMutation runs because nothing acts on the page.
func (f *Family) requestTakeover(ctx context.Context, params map[string]any, signal RequestTakeover) (tools.ToolResult, error) {
	active := ""
	if f.ListTabs != nil {
		active = f.ListTabs().ActiveTabID
	}
	if active == "" {
		return tools.ToolResult{}, newError(CodeDenied, takeoverAction, "the active tab is unknown, so no takeover can be requested", nil)
	}
	if tab := stringParam(params, "tab_id"); tab != "" && tab != active {
		return tools.ToolResult{}, newError(CodeDenied, takeoverAction, "request_takeover acts on the active tab only; tab_id names another tab", nil)
	}
	handedBack, err := signal(ctx, active)
	if err != nil {
		return tools.ToolResult{}, newError(CodeDenied, takeoverAction, err.Error(), err)
	}
	if !handedBack {
		return tools.ToolResult{Content: TakeoverRequired, IsError: true}, nil
	}
	if err := f.operatorTookOver(ctx, takeoverAction); err != nil {
		return tools.ToolResult{}, err
	}
	return tools.ToolResult{Content: TakeoverHandedBack}, nil
}

// evaluateHelp is apart so a description without the action does not name it.
const evaluateHelp = "evaluate runs one JavaScript expression (use an immediately-invoked function for several statements) with the page's authority and returns the value as JSON text with its type; Promises are not awaited, a throw returns its message, and a parse error is evaluation_failed. "
