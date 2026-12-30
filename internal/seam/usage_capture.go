package seam

import (
	"context"
	"time"
)

// UsageSummaryCapture is a backend-only result. Summary contains the bounded
// wire page; Attempts holds the complete normalized window used to project its
// counters and groups. It must not be serialized into a usage query reply.
// Attempts are frozen snapshots the store shares with this result: read them,
// never modify one or anything it points at. A later provider observation
// replaces the store's state, so it cannot change a capture already returned.
// The wire page and account allowances are copies, safe to keep and modify.
type UsageSummaryCapture struct {
	Summary  UsageSummaryReply  `json:"-"`
	Attempts []UsageAttemptView `json:"-"`
}

type UsageSummaryCapturer interface {
	CaptureSummary(context.Context, UsageSummaryRequest) (UsageSummaryCapture, error)
}

// UsageWindowAttemptReader is a legacy independent read, not a way to recover
// the evidence of an earlier summary. Use UsageSummaryCapturer for that join.
type UsageWindowAttemptReader interface {
	AttemptsInWindow(context.Context, UsageFilter, time.Time, time.Time) ([]UsageAttemptView, error)
}

// The plan needs model subtotals, never attempt detail outside this call.
type UsagePlanCreditCapturer interface {
	CapturePlanCredit(context.Context, UsageSummaryRequest, UsageValuator, func(context.Context, UsageValuator, []UsageAttemptView) (*UsageWindowValuation, string)) ([]UsageModelValuation, int, int, string)
}
