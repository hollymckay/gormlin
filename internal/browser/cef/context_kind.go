//go:build windows || darwin || linux

package cef

/*
#include "shim_context_kind.h"
*/
import "C"

// ContextKindShell is the Gormlin UI's request context (shim_context_kind.h).
// Event.ContextKind carries a kind; a page tab is tested with
// ContextKindIsPage, never a digit.
const ContextKindShell = int(C.SHIM_CONTEXT_SHELL)

// ContextKindName says what a browser is, for the log.
func ContextKindName(kind int) string {
	switch C.int(kind) {
	case C.SHIM_CONTEXT_CONTENT:
		return "tab_or_popup"
	case C.SHIM_CONTEXT_SHELL:
		return "gormlin_window"
	case C.SHIM_CONTEXT_FETCH:
		return "hidden_page_fetch"
	case C.SHIM_CONTEXT_AGENT:
		return "hidden_agent_browser"
	case C.SHIM_CONTEXT_SECURE:
		return "secure_tab"
	case C.SHIM_CONTEXT_NATIVE_CHROME:
		return "chrome_window"
	case C.SHIM_CONTEXT_PRIVATE:
		return "private_tab"
	}
	return "none"
}

// ContextKindIsPage reports an operator tab showing web content (content or
// secure), the shim's own shim_kind_is_page.
func ContextKindIsPage(kind int) bool {
	return C.shim_kind_is_page(C.int(kind)) != 0
}
