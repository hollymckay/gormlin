package codex

import (
	"fmt"
	"log/slog"

	"github.com/jeffpierce/gormlin/internal/seam"
)

func (a *Adapter) finishNativeTurn(log *slog.Logger, session *seam.ProviderSession, sink seam.StreamSink, seq *int64,
	messageID seam.OpaqueID, status string, failure error, host *hostDispatch, reports assistantReportTracker,
	usage *seam.Usage, evidence []seam.Evidence) (seam.DispatchOutcome, error) {
	terminal := seam.StreamMessageFailed
	var terminalErr error
	var cause *seam.UnderlyingCause
	switch status {
	case "completed":
		orphans := host.settleUnjoinedMCPAtTerminal()
		if orphans > 0 || host.inFlight > 0 {
			causeType := hostMCPIntentUnjoined
			if host.inFlight > 0 {
				causeType = "host_tools_pending_at_terminal"
			}
			log.Info("codex: native host-tool terminal decision", "receipt", true,
				"thread_id", session.ProviderSessionID, "turn_id", session.ProviderTurnID,
				"unjoined_count", orphans, "in_flight", host.inFlight, "decision", "completed", "cause_type", causeType)
		}
		// Codex ended its turn, so the turn is complete. Commands it still
		// waited on run on in the background; settle ends the other calls.
		host.moveCommands()
		terminal = seam.StreamMessageCompleted
	case "interrupted":
		terminal = seam.StreamMessageCancelled
	case "failed":
		// The typed failure names Codex's own cause (usage limit, context
		// window, overload, auth...) for the receipt and the visible message.
		terminalErr = failure
		if terminalErr == nil {
			terminalErr = &TurnFailure{Reason: "unreported"}
		}
		if typed, ok := terminalErr.(*TurnFailure); ok {
			value := typed.DispatchCause()
			cause = &value
		}
	default:
		return a.protocolFailure(session, sink, seq, messageID, "terminal_status_unqualified", fmt.Errorf("turn/completed has no supported status"))
	}
	if err := host.settle(a, sink, seq, messageID); err != nil {
		return seam.DispatchOutcome{ProviderSession: session, Usage: usage, Evidence: evidence}, err
	}
	if err := a.emit(sink, seq, messageID, terminal, nil, nil, true, cause); err != nil {
		return seam.DispatchOutcome{ProviderSession: session, Usage: usage, Evidence: evidence}, err
	}
	log.Info("codex: correlated terminal observed", "thread_id", session.ProviderSessionID, "turn_id", session.ProviderTurnID, "status", status)
	evidence = append(evidence, seam.Evidence{Source: "codex.app-server", ProviderStatus: "turn/completed:" + status, RedactionStatus: "redacted"})
	outcome := seam.DispatchOutcome{ProviderSession: session, Usage: usage, Evidence: evidence, TerminalEventType: terminal}
	if terminal == seam.StreamMessageCompleted {
		report, decision := reports.decision()
		selected := 0
		if report != nil {
			selected = len(report.ProviderItemIDs)
		}
		log.Info("codex: native assistant report selection", "thread_id", session.ProviderSessionID,
			"turn_id", session.ProviderTurnID, "selected_item_count", selected, "decision", decision)
		outcome.FinalAssistantReport = report
	}
	return outcome, terminalErr
}
