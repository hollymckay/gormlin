package credentialauthority

import (
	"errors"
	"fmt"

	"github.com/jeffpierce/gormlin/internal/seam"
)

type Hold struct {
	ID      string `json:"hold_id"`
	Action  string `json:"action"`
	Message string `json:"message"`
}

const (
	HoldAnthropicVendorWrite  = "HOLD-CREDENTIAL-ANTHROPIC-VENDOR-WRITE-001"
	HoldAnthropicCLIIsolation = "HOLD-CREDENTIAL-ANTHROPIC-CLI-ISOLATION-001"
	HoldCodexKeyringScope     = "HOLD-CREDENTIAL-CODEX-KEYRING-SCOPE-001"
	HoldCodexRefreshOwner     = "HOLD-CREDENTIAL-CODEX-REFRESH-OWNER-001"
	HoldHistoricalGeneration  = "HOLD-CREDENTIAL-HISTORICAL-GENERATION-001"
	HoldChildMutationFence    = "HOLD-CREDENTIAL-CHILD-MUTATION-FENCE-001"
	HoldConfigAuthority       = "HOLD-CREDENTIAL-CONFIG-AUTHORITY-001"
)

// Hold causes. These are the typed UnderlyingCause.Type values a credential
// hold carries, and they are the authoritative definition: providerhost's
// startup cause allowlist references these constants instead of copying the
// strings.
//
// Every hold used to carry the bare constant "hold" here. That erased the only
// field a consumer can classify on: providerhost.startupCause reads
// UnderlyingCause.Type, its sanitizeCause allowlist has no "hold" entry, so a
// credential hold collapsed to the fallback "startup_operation_failed" and the
// held shell's requalify gate closed. The operator-visible effect was a
// rotated credential reaching the repair surface with zero repair targets,
// even though "Unavailable current material remains a typed hold" and exact
// requalification targets are permitted in exactly that case.
//
// The hold ID alone is not a sufficient discriminator: HoldHistoricalGeneration
// is raised for a rotated fingerprint, for an unreadable fingerprint key, and
// for pin/revision consistency failures, and only the first of those may offer
// a same-source repair button (offering one for a missing/corrupt key is
// forbidden). So the cause is named at each hold site.
const (
	// HoldCauseMaterialChanged: the observed credential no longer matches the
	// pinned generation's fingerprint. Explicit same-source requalification is
	// the remedy.
	HoldCauseMaterialChanged = "credential_material_changed"
	// HoldCauseGenerationUnavailable: the requested saved generation is not
	// readable. Same remedy; already an allowlisted startup cause.
	HoldCauseGenerationUnavailable = "credential_unavailable"
	// HoldCauseFingerprintKey: the fingerprint authority could not be opened.
	// Never offers a repair button — it requires
	// restoring the original key, not a new credential observation.
	HoldCauseFingerprintKey = "fingerprint_key_unavailable"
	// HoldCauseRequalifyUnavailable: the retained generation is not qualified
	// for requalification, so the explicit operation itself cannot run.
	HoldCauseRequalifyUnavailable = "requalification_unavailable"
	// HoldCauseCredentialHold is the bounded fallback for a credential hold
	// that is not a current-material problem: qualification, ownership,
	// mutation-fence, subject and revision-consistency holds. It is typed, so
	// the seam stops reporting them as "startup_operation_failed", and it
	// offers no repair action, because none is proven for them.
	HoldCauseCredentialHold = "credential_hold"
)

type AuthorityError struct {
	Typed    seam.TypedError
	HoldInfo *Hold
}

func (e *AuthorityError) Error() string {
	if e == nil {
		return "credential authority error"
	}
	return e.Typed.Error()
}

func (e *AuthorityError) As(target any) bool {
	switch typed := target.(type) {
	case *seam.TypedError:
		*typed = e.Typed
		return true
	case **seam.TypedError:
		*typed = &e.Typed
		return true
	case **Hold:
		*typed = e.HoldInfo
		return e.HoldInfo != nil
	default:
		return false
	}
}

func newError(code seam.Code, phase seam.Phase, message, kind string) error {
	return &AuthorityError{Typed: seam.TypedError{
		Code: code, Phase: phase, Retryability: seam.RetryExplicitPolicyOnly,
		Fallback: seam.FallbackNever, Resumption: seam.ResumptionManual,
		Presentation: seam.PresentationOperatorAttention, Message: message,
		UnderlyingCause: seam.UnderlyingCause{Source: "credentialauthority", Type: kind, Message: "credential authority action was not completed"},
	}}
}

// holdError keeps the three-argument shape every mutation/validation hold site
// already uses; those sites are authority, ownership and capacity holds, none
// of which is a current-material problem, so they take the bounded fallback
// cause.
func holdError(id, action, message string) error {
	return holdErrorWithCause(id, HoldCauseCredentialHold, action, message)
}

// holdErrorWithCause is holdError with the hold's typed cause named explicitly.
func holdErrorWithCause(id, cause, action, message string) error {
	if cause == "" {
		cause = HoldCauseCredentialHold
	}
	return &AuthorityError{
		Typed:    seam.TypedError{Code: seam.CodeDistributionRestricted, Phase: seam.PhaseCredential, Retryability: seam.RetryNever, Fallback: seam.FallbackNever, Resumption: seam.ResumptionManual, Presentation: seam.PresentationPolicyHold, Message: message, UnderlyingCause: seam.UnderlyingCause{Source: "credentialauthority", Type: cause, Message: "operator or authority qualification is required"}},
		HoldInfo: &Hold{ID: id, Action: action, Message: message},
	}
}

// duplicateSourceFailure refuses a second enrollment of the same sign-in
// (same source kind and locator); the message names the account that has it.
func duplicateSourceFailure(ownerAccountID string) error {
	return newError(seam.CodeCredentialUnavailable, seam.PhaseValidation,
		fmt.Sprintf("this sign-in is already enrolled as account %s; use that account instead of adding it again", ownerAccountID),
		"source_duplicate_locator")
}

func validationFailure(kind string) error {
	return newError(seam.CodeCredentialUnavailable, seam.PhaseValidation, "credential authority request is invalid", kind)
}

func unavailableFailure(kind string) error {
	return newError(seam.CodeCredentialUnavailable, seam.PhaseCredential, "selected credential source is unavailable", kind)
}

func wrongLaneFailure() error {
	return newError(seam.CodeCredentialWrongLane, seam.PhaseCredential, "credential evidence does not match the selected route class", "credential_class_mismatch")
}

func authRejectedFailure() error {
	return newError(seam.CodeAuthRejected, seam.PhaseCredential, "credential source rejected authentication", "source_auth_rejected")
}

func conflictFailure(kind string) error {
	return newError(seam.CodeCommitConflict, seam.PhaseCommit, conflictText(kind), kind)
}

func storageFailure(kind string) error {
	return newError(seam.CodeCredentialUnavailable, seam.PhaseCommit, "credential authority storage action failed", kind)
}

func handleFailure(kind string) error { return unavailableFailure(kind) }
func laneFailure() error              { return wrongLaneFailure() }

// handleApplyFailure keeps the two bounded at-use causes a trusted local source
// reports when it reads its credential file at request time, and collapses every
// other apply error to the stable generic kind - the same treatment
// sourceObservationFailure gives an observation error.
//
// Ruling B requires a missing/unreadable/expired credential file to reach the
// route as a typed cause rather than one opaque apply failure, so that exactly
// that provider's routes report it and nothing else is held. See
// trusted_local_source.go.
func handleApplyFailure(err error) error {
	var typed seam.TypedError
	if errors.As(err, &typed) {
		if typed.UnderlyingCause.Source == "credentialsource.environment" && typed.UnderlyingCause.Type == CauseCredentialAbsent {
			return typed
		}
		switch typed.UnderlyingCause.Type {
		case seam.CauseChatGPTSignInAgain:
			return typed
		case CauseCredentialAbsent:
			return unavailableFailure(CauseCredentialAbsent)
		case CauseCredentialRejected:
			return newError(seam.CodeAuthRejected, seam.PhaseCredential,
				"credential source rejected authentication", CauseCredentialRejected)
		case "credential_target_not_qualified":
			return newError(seam.CodeProtocolUnqualified, seam.PhaseValidation,
				"Gormlin's selected provider route refused its own request target. No provider request was sent.",
				"credential_target_not_qualified")
		}
	}
	return handleFailure("http_apply_failed")
}
