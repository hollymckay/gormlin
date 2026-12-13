package provider

const standingAgentInstructionHeader = "Gormlin standing-agent replacement policy:\nEarlier instructions supplied by a Gormlin standing-agent definition, including its formatting and task rules, are superseded. Apply only the current standing-agent block below. User requests and unrelated system/developer instructions remain in effect. Do not copy superseded standing-agent prefixes, formatting, or task rules merely because earlier assistant replies used them.\n\n"

// StandingAgentInstructionWrapperFormat is the diagnostic identity of this
// provider-side replacement framing. It is metadata only; instruction bodies
// are never placed in diagnostics.
const StandingAgentInstructionWrapperFormat = "replacement-v2"

// hostContextMeasurementNote keeps the context reading a measurement rather
// than a cue to stop, hold or close out before automatic compaction.
const hostContextMeasurementNote = "Host context note: the ctx reading in the host's [hs ...] line is a measurement, not a reason to stop, hold or wrap up. Keep working on the authorized task across automatic compaction. At natural task boundaries, save completed work, the next action and the ids of work in flight (goal progress, Palace, commits, job ids), then keep going."

// ComposeStandingAgentInstructions makes the current definition authoritative
// without changing its source bytes. An empty, present definition is an
// explicit revocation rather than permission to retain an earlier block.
func ComposeStandingAgentInstructions(instructions string) string {
	if instructions == "" {
		return standingAgentInstructionHeader + "Current standing-agent block: none. No standing-agent instructions apply.\n\n" + hostContextMeasurementNote
	}
	return standingAgentInstructionHeader + "Current standing-agent block begins.\n" + instructions + "\nCurrent standing-agent block ends.\n\n" + hostContextMeasurementNote
}
