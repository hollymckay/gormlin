package usage

import (
	"context"
	"math/big"

	"github.com/jeffpierce/gormlin/internal/seam"
	"github.com/jeffpierce/gormlin/internal/usagelog"
)

// lineFor is the one durable record of a finished provider request.
func lineFor(st attemptState, cost *usagelog.Cost) usagelog.Line {
	v := st.view
	a := v.Attribution
	b := a.SelectedBinding
	finished := a.AdmittedAt
	if v.FinishedAt != nil {
		finished = *v.FinishedAt
	}
	r := &usagelog.Request{
		Attempt: a.AttemptID, Operation: a.OperationID, Conversation: a.ConversationID,
		Agent: a.StandingAgentID, AgentRun: a.AgentRunID, Purpose: a.Purpose, RequestedBy: a.RequestedBy,
		Generation: a.Generation, DispatchOrdinal: a.DispatchOrdinal,
		Account: b.AccountID, AccountLabel: a.Metadata.AccountLabel, Vendor: a.Metadata.VendorID,
		Route: b.RouteInstanceID, RouteGeneration: b.RouteGeneration, RouteType: b.RouteTypeID,
		Binding: b.ModelBindingID, Model: b.VendorModelID, Mode: b.ExecutionMode,
		Lane: a.Metadata.BillingLaneID, Class: a.Metadata.IntendedClass,
		Outcome: v.Outcome, Coverage: v.Coverage, Reason: v.Reason, StopReason: v.StopReason, Destination: v.ObservedDestination,
		Admitted: a.AdmittedAt, Effect: v.EffectAt, Dispatched: v.DispatchedAt, Finished: v.FinishedAt,
		UsageCounters: v.Counters, Cost: cost, HostEstimate: v.HostEstimate,
		CredentialRef: a.CredentialReferenceID, CredentialGeneration: a.CredentialGeneration,
		CredentialSource: a.CredentialSource, NativeMode: a.NativeContextMode,
		ThreadBaseline: st.baseline, ThreadTotal: st.cumulative, Observation: v.LastObservation,
		ModelWindow: a.ModelWindow, ReplyMaxTokens: a.ReplyMaxTokens, ContextWindowTokens: a.ContextWindowTokens,
		FullInputWindow: a.FullInputWindow, ContextCompaction: a.ContextCompaction,
	}
	if route := a.SelectedRouteModel; route != nil {
		intent := route.RouteModelIntent
		r.RouteModel = &intent
	}
	if v.ProviderSession != nil {
		r.SessionID, r.TurnID = v.ProviderSession.ProviderSessionID, v.ProviderSession.ProviderTurnID
	}
	return usagelog.Line{Kind: usagelog.KindRequest, At: finished, Request: r}
}

// stateFromLine rebuilds the attempt a line describes. Fields a line does not
// carry (trace, command, message, head) belong to the turn that ended with the
// process they were written in.
func stateFromLine(line usagelog.Line) attemptState {
	r := line.Request
	a := seam.UsageAttribution{
		AttemptID: r.Attempt, OperationID: r.Operation, ConversationID: r.Conversation,
		StandingAgentID: r.Agent, AgentRunID: r.AgentRun, Purpose: r.Purpose, RequestedBy: r.RequestedBy,
		Generation: r.Generation, DispatchOrdinal: r.DispatchOrdinal,
		SelectedBinding: seam.BindingCoordinate{ModelBindingID: r.Binding, AccountID: r.Account,
			RouteInstanceID: r.Route, RouteTypeID: r.RouteType, RouteGeneration: r.RouteGeneration,
			VendorModelID: r.Model, ExecutionMode: r.Mode},
		Metadata: seam.UsageBindingMetadata{VendorID: r.Vendor, AccountLabel: r.AccountLabel,
			BillingLaneID: r.Lane, IntendedClass: r.Class},
		CredentialReferenceID: r.CredentialRef, CredentialGeneration: r.CredentialGeneration,
		CredentialSource: r.CredentialSource, NativeContextMode: r.NativeMode, AdmittedAt: r.Admitted,
		ModelWindow: r.ModelWindow, ReplyMaxTokens: r.ReplyMaxTokens, ContextWindowTokens: r.ContextWindowTokens,
		FullInputWindow: r.FullInputWindow, ContextCompaction: r.ContextCompaction,
	}
	a.RequestedBinding = a.SelectedBinding
	if r.RouteModel != nil {
		a.SelectedRouteModel = &seam.RouteModelCoordinate{RouteModelIntent: *r.RouteModel}
	}
	v := seam.UsageAttemptView{Attribution: a, EffectAt: r.Effect, DispatchedAt: r.Dispatched, FinishedAt: r.Finished,
		NoEffectQualified: false, Outcome: r.Outcome, Coverage: r.Coverage, Reason: r.Reason,
		StopReason: r.StopReason, ObservedDestination: r.Destination,
		Counters: r.UsageCounters, HostEstimate: r.HostEstimate, LastObservation: r.Observation, UsageEvidenceClass: lineEvidenceClass(r.Observation)}
	if r.SessionID != "" {
		v.ProviderSession = &seam.ProviderSession{ProviderSessionID: r.SessionID, ProviderTurnID: r.TurnID}
		a.ProviderSession = v.ProviderSession
		v.Attribution = a
	}
	if o := r.Observation; o != nil {
		v.LastSource, v.UsageEvidenceClass, v.ProviderRequestID = o.Source, o.EvidenceClass, o.ProviderRequestID
		observed := o.ObservedAt
		v.LastObservedAt = &observed
		v.EvidenceCount = 1
		// A line holds its request's one saved observation. It keeps an
		// identity after a restart (the request's own), so the context meter
		// and the native compaction decision still measure from it.
		v.FirstEvidenceID, v.LatestEvidenceID, v.LastObservationID = r.Attempt, r.Attempt, r.Attempt
	}
	if c := r.Cost; c != nil {
		v.RecordedCost = &seam.UsageRecordedCost{Amount: c.Amount, Currency: c.Currency, Coverage: c.Coverage, MissingCategories: c.MissingCategories, ModelDisplayName: c.ModelDisplayName, At: line.At,
			ContextBand: c.ContextBand, ContextThresholdTokens: c.ContextThresholdTokens}
	}
	return attemptState{view: v, baseline: r.ThreadBaseline, cumulative: r.ThreadTotal}
}

// costOf values a finished request through the pricing authority the host
// installed. It returns nil when pricing cannot value the request; the line
// then carries tokens only and cost is recomputed on read.
func (s *Store) costOf(ctx context.Context, v seam.UsageAttemptView) *usagelog.Cost {
	if s.moneyValuator == nil {
		return nil
	}
	reply, err := s.moneyValuator(ctx, []seam.UsageAttemptView{v})
	if err != nil || len(reply.Attempts) != 1 {
		s.log.Debug("usage: cost not valued", "module", "usage", "attempt_id", v.Attribution.AttemptID,
			"decision", "line_without_cost", "cause", errText(err))
		return nil
	}
	item := reply.Attempts[0]
	if item.State != seam.UsageValuationEstimated || item.Estimate == nil || item.Estimate.Currency == nil {
		return nil
	}
	e := item.Estimate
	amount := e.Amount
	if amount == nil {
		amount = e.ValuedSubtotal
	}
	if amount == nil {
		return nil
	}
	if _, ok := new(big.Rat).SetString(*amount); !ok {
		return nil
	}
	return &usagelog.Cost{Amount: *amount, Currency: *e.Currency, Coverage: e.Coverage, MissingCategories: e.MissingCategories, ModelDisplayName: e.ModelDisplayName,
		ContextBand: e.ContextBand, ContextThresholdTokens: e.ContextThresholdTokens,
		ContextBandBasis: e.ContextBandBasis, ContextBandRequestInputTokens: e.ContextBandRequestInputTokens}
}

func errText(err error) string {
	if err == nil {
		return ""
	}
	return err.Error()
}

// lineEvidenceClass restores the evidence class a replayed line carries in its
// retained observation; a line with no observation retained none to restore.
func lineEvidenceClass(o *seam.UsageObservation) string {
	if o != nil && o.EvidenceClass != "" {
		return o.EvidenceClass
	}
	return "unavailable"
}
