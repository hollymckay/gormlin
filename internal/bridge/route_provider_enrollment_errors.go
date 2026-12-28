package bridge

import (
	"errors"
	"strings"
	"unicode"
	"unicode/utf8"

	"github.com/jeffpierce/gormlin/internal/seam"
)

const providerEnrollmentPayloadLimit = 16 << 10
const providerEnrollmentCredentialRefreshMessage = "This subscription account needs to sign in again. Sign in to it in the vendor's own app, then try again."
const providerEnrollmentNativeUnavailableMessage = "The Codex program could not be found at the path you chose. Install it at that path, then try again."
const providerEnrollmentNativeMismatchMessage = "This host has already prepared a different Codex executable. Existing work keeps its original executable. Use that same path, or restart Gormlin before preparing a different executable when no enabled Codex route conflicts."

func enrollmentText(value string, limit int, required bool) bool {
	if !utf8.ValidString(value) || len(value) > limit || strings.IndexFunc(value, unicode.IsControl) >= 0 {
		return false
	}
	return !required || strings.TrimSpace(value) != ""
}

func providerEnrollmentError(err error) (seam.Code, string) {
	code := typedCode(err, seam.CodeRouteUnavailable)
	switch providerEnrollmentCause(err) {
	case "chatgpt_signin_cancelled":
		return code, "ChatGPT sign-in cancelled."
	case "chatgpt_signin_superseded":
		return code, "A newer ChatGPT sign-in was started, so this one ended."
	case "chatgpt_store_unavailable":
		return code, "Gormlin could not open its store for sign-ins on this computer. The reason is in Gormlin's log."
	case "chatgpt_save_failed":
		return code, "ChatGPT signed you in, but Gormlin could not save the sign-in on this computer. The reason is in Gormlin's log."
	case "chatgpt_signin_denied", "chatgpt_plan_permission_missing":
		return code, "ChatGPT plan access was not granted. Allow plan access to use this route."
	case "chatgpt_browser_failed":
		return code, "Gormlin could not open the system browser for ChatGPT sign-in."
	case "chatgpt_exchange_failed":
		return code, "ChatGPT could not exchange the sign-in code. Start a fresh sign-in."
	case "chatgpt_identity_failed":
		return code, "Gormlin could not verify the selected ChatGPT account. Check the account and sign in again."
	}
	if message, ok := managedHomeEnrollmentMessage(err); ok {
		return code, message
	}
	if code == seam.CodeRouteUnavailable {
		switch providerEnrollmentCause(err) {
		case "enrollment_process_unavailable", "binary_unavailable":
			return code, providerEnrollmentNativeUnavailableMessage
		case "codex_executable_mismatch":
			return code, providerEnrollmentNativeMismatchMessage
		}
	}
	if code == seam.CodeCredentialUnavailable && providerEnrollmentCause(err) == "credential_refresh_required" {
		return code, providerEnrollmentCredentialRefreshMessage
	}
	// The code and cause go to the log at the caller (provider route enrollment refused).
	switch code {
	case seam.CodeConfigConflict, seam.CodeCommitConflict:
		return code, "Settings changed while this provider was being saved, so it may not have been added. Check Providers, then try again if it is missing."
	case seam.CodeProtocolUnqualified:
		return code, "Some details for this provider connection are not valid. Check them and try again."
	default:
		return code, "This provider connection did not finish. Check Providers, then try again if it is missing."
	}
}

// Only the manager's fixed classifications select text here. Never forward
// wrapped OS errors, paths, arbitrary TypedError.Message, or credential data.
func managedHomeEnrollmentMessage(err error) (string, bool) {
	var typed seam.TypedError
	if !errors.As(err, &typed) || typed.UnderlyingCause.Source != "provider.codex.managedhome" {
		return "", false
	}
	switch typed.UnderlyingCause.Type {
	case "home_storage_changed":
		return "The managed Codex home's storage changed after preparation. Reprepare the same account's route or reopen its exact retained history before retrying. This operation was not redirected or started.", true
	case "manifest_missing_contents_preserved":
		return "The managed Codex home has no identity manifest and contains more than an empty coordination lock. Its contents were preserved. Restore the correct identity or resolve those contents before retry can succeed.", true
	case "manifest_missing_lock_unsafe", "manifest_missing_lock_changed", "home_lock_unsafe", "home_path_unsafe", "symlink_path_rejected", "reparse_path_rejected":
		return "The managed Codex home or its coordination lock is unsafe to initialize. Links, nonempty locks, and unknown entries are preserved. Resolve that path or lock before retry can succeed.", true
	case "manifest_conflict", "home_storage_alias_identity_conflict", "home_initialization_identity_conflict":
		return "The managed Codex home's identity could not be verified. The manifest and existing data were preserved; Gormlin will not reassign them. Resolve the identity conflict before retry can succeed.", true
	case "home_missing", "manifest_missing", "home_storage_alias_manifest_unavailable":
		return "The existing managed Codex home or its identity manifest is missing or unavailable. Gormlin will not recreate retained history. Restore the exact home or resolve its metadata before retry can succeed.", true
	case "home_publication_unsupported", "home_publication_platform_unsupported", "unsupported_platform":
		return "This platform or filesystem could not publish the managed Codex home without replacement. Existing data and private staging were preserved. Resolve filesystem support before retry can succeed.", true
	}
	if typed.Retryability == seam.RetrySafeAfterBackoff {
		return "The managed Codex home could not finish preparing. Existing home data is preserved. Retry after its lock or filesystem is available.", true
	}
	return "The managed Codex home could not be prepared. Existing contents were preserved. Resolve its identity, contents, path, or ownership problem before retry can succeed.", true
}

func providerEnrollmentCause(err error) string {
	var typed seam.TypedError
	if errors.As(err, &typed) && typed.UnderlyingCause.Type != "" {
		return typed.UnderlyingCause.Type
	}
	return "controller_unavailable"
}
