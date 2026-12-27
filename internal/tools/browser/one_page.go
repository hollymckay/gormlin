package browser

import (
	"strconv"
	"strings"

	"github.com/jeffpierce/gormlin/internal/tools"
)

// OnePageDefinition gives discovery and dispatch the same headless action list.
// bound is a page with saved sign-ins: it has no evaluate, because page script
// reads every cookie that is not HttpOnly, and site storage.
func OnePageDefinition(takeover, bound bool) tools.ToolDefinition {
	description := "Call new_tab without a url. Keep its secret tab_id and pass it to every page action, including close_tab. " +
		"Sharing the id grants control. Up to 4 tabs share cookies and site storage, so tabs on one site see the same account. " +
		"Tabs expire after 15 idle minutes. Use navigate (url) to load a page. " +
		"Use back and forward for history and reload to refresh. Call read_page to check the result. " +
		pageReads + "Snapshots last 10 minutes idle, at most 4 for this page. " + pageActions + "stop cancels the current load."
	actions := `"new_tab","close_tab","navigate","read_page","click_selector","type_into_selector","scroll","screenshot","back","forward","reload","stop","select_option"`
	var help, action, fields string
	if bound {
		description = strings.ReplaceAll(strings.ReplaceAll(description, evaluateHelp, ""), "Evaluate and screenshot", "A screenshot")
		description += " This browser may already be signed in. If a site asks for a sign-in, use only a way that the user gave for it " +
			"(a saved password goes in by text_file, never as text); without one, stop and tell the user that this site needs their sign-in again." +
			" fill_totp (selector, label, issuer, submit) types the current code of an enrolled authenticator account into that field, only on the https site it is enrolled for; you never see the code. " +
			"For up to two minutes afterwards this browser shows no page: only close_tab, navigate and click_selector run, and they tell nothing about the page." +
			" A downloaded file is kept for the user; you cannot open it."
		actions += `,"fill_totp"`
		fields = `"label":{"type":"string","maxLength":200,"description":"fill_totp only: the account's label."},` +
			`"issuer":{"type":"string","maxLength":200,"description":"fill_totp only: the account's issuer, needed when two accounts share a label."},`
	} else {
		actions += `,"evaluate"`
	}
	if takeover {
		help = " request_takeover (reason: one line) asks the operator to take over this page for a step only a person can do, such as a sign-in; the call waits, then says you may continue once they hand the browser back, or returns takeover_required when no takeover happened. Never ask for the takeover link or a credential."
		action = `,"request_takeover"`
		fields += `"reason":{"type":"string","minLength":1,"maxLength":` + strconv.Itoa(takeoverReasonMax) + `,"description":"request_takeover only: one line telling the operator why a person must act."},`
	}
	return tools.ToolDefinition{
		Name:        FamilyName,
		Description: description + help,
		InputSchema: []byte(browserSchemaStart + actions + action + `]},` + tabField + fields + browserFields("read_page", "page", "")),
	}
}
