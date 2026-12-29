package usage

import "github.com/jeffpierce/gormlin/internal/seam"

// reasonInFlight is the decision reason for a request a reached ceiling
// admitted because its operation was already running.
const reasonInFlight = "in_flight_operation_continues"

// The in-flight rule that decided a request at a reached ceiling, named on the
// admission log line (in_flight_rule).
const (
	ruleNewWorkStops        = "new_work_stops"
	ruleRunningWorkFinishes = "running_work_finishes"
	ruleMoneyStopsRunning   = "money_stops_running_work"
)

type ceilingMeasure int

const (
	measureRequests ceilingMeasure = iota
	measureElapsed
	measureMoney
)

// reachedCeilingAdmits is the in-flight rule for a request whose ceiling is
// reached. Request and elapsed-time ceilings stop new work, not work already
// running: a running operation's request is admitted so the turn or task is
// not left half-done. A money ceiling is the exception: every further request
// spends more past the limit, so it stops the next request even in the middle
// of a turn or task.
func reachedCeilingAdmits(m ceilingMeasure, continuing bool) bool {
	return continuing && m != measureMoney
}

// admissionCeilingRule names which in-flight rule decided this admission, or
// "" when no ceiling was reached.
func admissionCeilingRule(continuing, requestHeld, timeHeld, moneyHeld bool, reasons ...string) string {
	switch {
	case moneyHeld && continuing:
		return ruleMoneyStopsRunning
	case (requestHeld || timeHeld || moneyHeld) && !continuing:
		return ruleNewWorkStops
	}
	for _, reason := range reasons {
		if reason == reasonInFlight {
			return ruleRunningWorkFinishes
		}
	}
	return ""
}

func timeReason(d *seam.TimePolicyDecision) string {
	if d == nil {
		return ""
	}
	return d.Reason
}

func moneyReason(d *seam.MoneyPolicyDecision) string {
	if d == nil {
		return ""
	}
	return d.Reason
}

// operationAdmitted says whether an operation (a turn or a task) is running:
// this process admitted one of its provider requests. An operation whose every
// request so far was held has not started and stays stopped.
func (b *book) operationAdmitted(operation seam.OpaqueID) bool {
	if operation == "" {
		return false
	}
	b.mu.RLock()
	defer b.mu.RUnlock()
	for _, id := range b.byOperation[operation] {
		if e := b.closed[id]; e != nil {
			if e.lane.Outcome != "held" {
				return true
			}
			continue
		}
		if b.attempts[id].view.Outcome != "held" {
			return true
		}
	}
	return false
}
