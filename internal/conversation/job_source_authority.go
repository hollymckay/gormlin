package conversation

import (
	"context"
	"encoding/json"
	"strconv"

	"github.com/jeffpierce/gormlin/internal/config"
	"github.com/jeffpierce/gormlin/internal/seam"
)

var _ seam.JobSourceAuthority = (*Store)(nil)

// QualifyJobProducer re-reads accepted operation, source provenance, exact
// producing usage, and the immutable authority captured at acceptance, and
// stamps a DAG task's command job with its run, task and attempt. Only job
// admission calls it; recovery uses qualifyJobProducer, which keeps the
// job's recorded upstream.
func (s *Store) QualifyJobProducer(ctx context.Context, input seam.JobProducer) (seam.JobProducer, seam.JobParent, error) {
	var out seam.JobParent
	if s == nil {
		return seam.JobProducer{}, out, admissionProtocol("job_source_store", "The job source catalog is unavailable.")
	}
	qualified, parent, err := s.qualifyJobProducer(ctx, input)
	if err != nil {
		s.log.Debug("conversation.job_source.producer_refused", "module", "conversation", "operation_id", input.OperationID, "code", admissionErrorCode(err), "cause_type", admissionErrorCause(err))
		return seam.JobProducer{}, out, err
	}
	// The DAG coordinate comes from this authority, never from the tool call (job_source_upstream.go).
	qualified.Upstream = s.jobUpstream(qualified.Origin, input.OperationID)
	return qualified, parent, nil
}

func (s *Store) qualifyJobProducer(ctx context.Context, input seam.JobProducer) (seam.JobProducer, seam.JobParent, error) {
	var parent seam.JobParent
	if input.OperationID == "" || input.UsageAttemptID == "" || input.ToolCallID == "" ||
		input.StandingAgentID == "" || input.Origin == nil {
		return seam.JobProducer{}, parent, admissionProtocol("job_source_shape", "The accepted job producer coordinates are incomplete.")
	}
	accepted, origin, err := readAcceptedDispatch(ctx, input.OperationID)
	if err != nil {
		return seam.JobProducer{}, parent, err
	}
	normalized := input
	normalizedOrigin := origin
	attribution, projection, err := readTargetUsage(ctx, input.UsageAttemptID, input.OperationID)
	if err != nil {
		return seam.JobProducer{}, parent, err
	}
	policyRenewal := projection.PolicyAuthorization != nil && projection.PolicyAuthorization.Provider != nil
	validationAttribution := attribution
	if policyRenewal {
		if accepted.ProviderSnapshot == nil && accepted.SelectedRouteModel == nil {
			err = qualifyLegacyPolicyProvider(ctx, accepted, attribution.AttemptID, projection, attribution)
			if err == nil {
				validationAttribution, err = originalLegacyPolicyUsage(ctx, accepted, attribution.AttemptID, projection)
			}
		} else {
			validationAttribution, err = acceptedProviderValidationAttribution(attribution, accepted)
		}
		if err != nil {
			return seam.JobProducer{}, parent, err
		}
	}
	revision, err := strconv.ParseUint(accepted.ConfigRevision.String(), 10, 64)
	if err != nil || revision == 0 {
		return seam.JobProducer{}, parent, admissionProtocol("job_source_config_revision", "The accepted configuration revision is invalid.")
	}
	var binding seam.WorkBindingIntent
	if accepted.SelectedRouteModel == nil {
		binding, err = legacyJobSourceBinding(accepted, validationAttribution)
		if err != nil {
			return seam.JobProducer{}, parent, err
		}
		// A still-active original snapshot can add the original source row ID.
		// Never use a later configuration to invent historical provenance.
		if snapshot, readErr := config.ReadActiveRevision(ctx, revision); readErr == nil {
			full, lookupErr := config.WorkBindingIntentFor(snapshot.Config, accepted.SelectedBinding.ModelBindingID)
			if lookupErr == nil && compareAcceptedBinding(accepted.SelectedBinding, full) == nil &&
				full.CredentialReferenceID == binding.CredentialReferenceID && full.BillingLaneID == binding.BillingLaneID {
				binding.CredentialSourceID = full.CredentialSourceID
			}
		}
	}
	// No host-vs-host route/model/payer comparison here: both sides are this
	// operation's own records, a mismatch is never fixable by the caller, and it
	// refused every job-producing tool call (exec) after a legitimate late effort
	// observation updated the dispatch route model (Jeff, gormlin:154 ceremony
	// rule; 'remove all the useless ceremony', 2026-12-01 00:26 PT). The job's
	// parent records the ACCEPTED route model below.
	normalized.Origin = &normalizedOrigin
	parent = seam.JobParent{
		OperationID: accepted.OperationID, CommandID: accepted.CommandID, ReceiptID: accepted.ReceiptID,
		UsageAttemptID: input.UsageAttemptID,
		Conversation:   seam.ConversationCoordinate{ConversationID: accepted.ConversationID, StandingAgentID: accepted.StandingAgentID, HeadID: accepted.ConversationHeadID, Generation: accepted.ExpectedConversationGeneration},
		Binding:        binding, RouteModel: accepted.SelectedRouteModel, ConfigRevision: accepted.ConfigRevision,
	}
	if origin.Work != nil {
		id := origin.Work.WorkOriginID
		parent.ParentWorkOriginID = &id
	}
	return normalized, parent, nil
}

func compareAcceptedBinding(selected seam.BindingCoordinate, binding seam.WorkBindingIntent) error {
	if selected.ModelBindingID != binding.ModelBindingID || selected.AccountID != binding.AccountID ||
		selected.RouteInstanceID != binding.RouteInstanceID || selected.RouteTypeID != binding.RouteTypeID ||
		selected.VendorModelID != binding.VendorModelID || selected.ExecutionMode != binding.ExecutionMode {
		return admissionConflict("job_source_binding", "The accepted binding differs from its immutable configuration snapshot.")
	}
	return nil
}

// QualifyJobActor validates a current endpoint when supplied. Actor authority
// is separate from producer/source authority and may target another operation.
func (s *Store) QualifyJobActor(ctx context.Context, input seam.JobControlActor) (seam.JobControlActor, error) {
	if s == nil {
		return seam.JobControlActor{}, admissionProtocol("job_actor_store", "The job actor catalog is unavailable.")
	}
	return s.qualifyJobActor(ctx, input)
}

func (s *Store) qualifyJobActor(ctx context.Context, input seam.JobControlActor) (seam.JobControlActor, error) {
	if input.OperationID == "" {
		return input, nil
	}
	if input.ToolCallID == "" {
		return seam.JobControlActor{}, admissionProtocol("job_actor_tool", "An accepted operation actor requires its tool call identity.")
	}
	_, origin, err := readAcceptedDispatch(ctx, input.OperationID)
	if err != nil {
		return seam.JobControlActor{}, err
	}
	out := input
	out.Endpoint = origin.Endpoint
	return out, nil
}

func jobResultInput(result seam.JobTerminalResult) (seam.Content, error) {
	raw, err := json.Marshal(struct {
		SchemaVersion string                 `json:"schema_version"`
		Result        seam.JobTerminalResult `json:"result"`
	}{seam.JobTerminalResultSchema, result})
	if err != nil || len(raw) > maxJournalPayload {
		return seam.Content{}, admissionProtocol("job_result_bounds", "The terminal job result exceeds its bounded wake size.")
	}
	return seam.TextContent(string(raw)), nil
}
