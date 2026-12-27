package ownership

import (
	"fmt"

	"github.com/jeffpierce/gormlin/internal/seam"
)

// operatorMark is the person's browser control that acted while an agent
// drove the browser (gormlin:189). The person's control is never refused; the
// driving operation's next browser tool call takes the mark, once, and is told
// the page moved under it, so it re-reads instead of acting blind.
type operatorMark struct {
	operation seam.OpaqueID
	control   string
	tabID     string
	revision  uint64
}

// errOperatorTookOver stops an action already in flight at its next native
// unit, so the rest of a multi-unit input (the remaining keys of a password)
// does not land after the person took the page. The mark itself stays for the
// operation's next browser tool call to take (TakeOperatorMark).
func errOperatorTookOver() error { return fmt.Errorf("browser ownership: operator_took_over") }

// MarkOperatorActed records the person's control against the operation that
// holds or is acquiring browser input, and returns that operation (empty when
// no agent was driving). A newer control replaces an untaken mark. The same
// control on the same tab adds nothing: the untaken mark already says it, and
// one mark per keystroke or click would bury the receipt.
func (a *Authority) MarkOperatorActed(control, tabID string) seam.OpaqueID {
	a.mu.Lock()
	s := a.state
	if s.Owner == nil || (s.State != seam.BrowserOwnerAgent && s.State != seam.BrowserOwnerTransition) {
		a.mu.Unlock()
		return ""
	}
	if mark := a.tookOver; mark != nil && mark.operation == s.Owner.OperationID && mark.tabID == tabID && mark.control == control {
		a.mu.Unlock()
		return mark.operation
	}
	mark := operatorMark{operation: s.Owner.OperationID, control: control, tabID: tabID, revision: s.Revision}
	a.tookOver = &mark
	a.mu.Unlock()
	a.log.Info("browser.ownership operator_took_over set", "module", "browser", "receipt", true,
		"operation_id", mark.operation, "control", control, "tab_id", tabID,
		"owner_state", string(s.State), "revision", s.Revision)
	return mark.operation
}

// TakeOperatorMark hands the mark to operation's browser tool call, once.
// refused says whether that call is being turned away (an action) or goes on
// (a read is already the re-read the mark asks for).
func (a *Authority) TakeOperatorMark(operation seam.OpaqueID, action string, refused bool) (string, bool) {
	if operation == "" {
		return "", false
	}
	a.mu.Lock()
	mark := a.tookOver
	if mark == nil || mark.operation != operation {
		a.mu.Unlock()
		return "", false
	}
	a.tookOver = nil
	a.mu.Unlock()
	a.log.Info("browser.ownership operator_took_over consumed", "module", "browser", "receipt", true,
		"operation_id", operation, "control", mark.control, "tab_id", mark.tabID, "revision", mark.revision,
		"action", action, "action_refused", refused)
	return mark.control, true
}
