// Package contextcompact exposes controlled rollover and automatic summary
// preparation as one model-facing tool family.
package contextcompact

import (
	"encoding/json"

	"github.com/jeffpierce/gormlin/internal/contextbrief"
	"github.com/jeffpierce/gormlin/internal/tools"
)

const ToolName = "context_compact"

// sessionSummaryDescription and contextbrief.HandoffInstruction tell the two
// documents apart: the handoff is the brief that goes back into context, the
// session summary is the record for the sessions database.
const sessionSummaryDescription = "The record of what happened, for the Palace sessions database; narrative allowed. At most its first line returns to your context, as a Palace subject."

func Definition() tools.ToolDefinition {
	return tools.ToolDefinition{
		Name:        ToolName,
		Description: "Automatic compaction handles ordinary long work: save progress and the next action at task boundaries and keep going. Use compact_controlled for an explicit handoff: it takes session_summary and handoff (the continuation brief its argument description shapes), each up to 64 KiB; after this turn ends the host saves them to the Palace sessions and handoff databases and this same chat continues from the handoff: in place of the earlier history your next request carries a one-line framing, the handoff and Palace subject stubs, beside what every request carries (standing instructions, host notes, skills index, an active goal, your tools) and the continuation turn's input; a native provider thread starts fresh, while the conversation, its tab, goal and inbox stay as they are (a work invocation continues in a successor conversation instead). The host knows the databases, so leave out profile and scope unless the user named others: it takes the workspace .palace.toon, then your own profile, then the last handoff of this chat, else your personal database. compact_summarize has the host write the same brief of this operation before its next model request; if nothing new has arrived since the last summary, it returns that checkpoint instead. Do not use summarize to start a new human turn.",
		InputSchema: json.RawMessage(`{"type":"object","properties":{"action":{"type":"string","enum":["controlled","summarize"]},"session_summary":{"type":"string","minLength":1,"maxLength":65536,"description":` + jsonString(sessionSummaryDescription) + `},"handoff":{"type":"string","minLength":1,"maxLength":65536,"description":` + jsonString(contextbrief.HandoffInstruction) + `},"profile":{"type":"string","minLength":1,"maxLength":512,"description":"Configured role profile; the captured workspace profile is used when omitted."},"scope":{"type":"object","description":"Overrides the named roles only.","properties":{"personal":{"type":"string"},"shared":{"type":"string"},"about":{"type":"string"},"project":{"type":"string"},"sessions":{"type":"string"},"handoff":{"type":"string"}},"additionalProperties":false}},"required":["action"],"additionalProperties":false}`),
	}
}

func jsonString(s string) string {
	raw, _ := json.Marshal(s)
	return string(raw)
}
