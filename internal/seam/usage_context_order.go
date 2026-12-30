package seam

// ContextEstimateLookback bounds the context meter's recent request search.
const ContextEstimateLookback = 6

// ContextAttemptBefore reports whether request a was sent before request b in
// one conversation. Order comes from sequences, not the wall clock (a clock
// step back must not make a newer request look older):
//   - the conversation's committed generation the request was made on
//     (Generation): an operation's turn commits before the next one starts;
//   - inside one operation, its dispatch ordinal (1-based, DispatchOrdinal).
//
// A request with no recorded ordinal (a usage-log line written before the
// ordinal was saved) is older than every request that has one. The clock, then
// the attempt id, decide only what no sequence orders: two such old lines, or
// two operations on one committed head. basis names the rule that decided, for
// the caller's log line.
func ContextAttemptBefore(a, b UsageAttribution) (before bool, basis string) {
	aSeq, bSeq := a.DispatchOrdinal > 0, b.DispatchOrdinal > 0
	switch {
	case aSeq && bSeq && a.Generation != b.Generation:
		return a.Generation < b.Generation, "conversation_generation"
	case aSeq && bSeq && a.OperationID == b.OperationID && a.DispatchOrdinal != b.DispatchOrdinal:
		return a.DispatchOrdinal < b.DispatchOrdinal, "dispatch_ordinal"
	case aSeq != bSeq:
		return bSeq, "unrecorded_sequence_older"
	case !a.AdmittedAt.Equal(b.AdmittedAt):
		return a.AdmittedAt.Before(b.AdmittedAt), "admitted_at_no_sequence"
	}
	return a.AttemptID < b.AttemptID, "attempt_id"
}
