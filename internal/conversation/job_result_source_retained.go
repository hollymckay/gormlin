package conversation

import (
	"context"
	"reflect"

	"github.com/jeffpierce/gormlin/internal/seam"
)

// recoverJobProducer gives back a detached job's saved producer and parent.
// The live producer is used when it still matches; nothing is proved against
// the transcript.
func (s *Store) recoverJobProducer(ctx context.Context, producer seam.JobProducer, parent seam.JobParent, qualified bool, _ ...seam.JobTarget) (seam.JobProducer, seam.JobParent, error) {
	if err := ctx.Err(); err != nil {
		return seam.JobProducer{}, seam.JobParent{}, err
	}
	if !qualified {
		liveProducer, liveParent, err := s.qualifyJobProducer(ctx, producer)
		if err == nil && sameLiveJobParent(parent, liveParent) {
			return liveProducer, parent, nil
		}
	}
	return producer, parent, nil
}
func sameLiveJobParent(retained, live seam.JobParent) bool {
	// A legacy job may already retain the source row from its original
	// snapshot. Preserve it when live evidence proves every other field.
	if retained.RouteModel == nil && live.RouteModel == nil && live.Binding.CredentialSourceID == "" {
		retained.Binding.CredentialSourceID = ""
	}
	return reflect.DeepEqual(retained, live)
}

func jobSourceEvidenceUnavailable() error {
	return seam.TypedError{Code: seam.CodeRouteUnavailable, Phase: seam.PhaseRouting, Retryability: seam.RetryAfterUserAction,
		Fallback: seam.FallbackNever, Resumption: seam.ResumptionNone, Presentation: seam.PresentationUserAction,
		Message:         "The detached job's original producer evidence is unavailable. Its result remains retained for recovery.",
		UnderlyingCause: seam.UnderlyingCause{Source: "internal/conversation", Type: "job_result_source_evidence_unavailable"}}
}
