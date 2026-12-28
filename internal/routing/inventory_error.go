package routing

import (
	"errors"
	"strings"

	"github.com/jeffpierce/gormlin/internal/seam"
)

// InventoryError preserves the actual underlying failure without putting raw
// provider responses, paths or credentials into the picker. Diagnostic is a
// redacted producer description; Cause remains a stable machine token.
type InventoryError struct {
	Cause, Message, Diagnostic string
	Err                        error
}

func (e *InventoryError) Error() string { return e.Message }
func (e *InventoryError) Unwrap() error { return e.Err }

func inventoryErrorMessage(err error) string {
	var inventory *InventoryError
	if errors.As(err, &inventory) {
		return inventory.Message
	}
	var ref *RefError
	if errors.As(err, &ref) {
		return ref.Message
	}
	var typed seam.TypedError
	if errors.As(err, &typed) {
		return typed.Message
	}
	return "The selected account route could not be read. Check its configuration in Admin."
}

func inventoryDiagnostic(err error) string {
	var inventory *InventoryError
	if errors.As(err, &inventory) {
		return inventory.Cause + ": " + inventory.Diagnostic
	}
	return "route inventory read failed"
}

// Listing causes are fixed tokens, not prose. Convert them once for every
// operator consumer; keep the original token in diagnostics.
func inventoryListingMessage(cause string) string {
	parts := strings.Split(cause, ":")
	detail := parts[len(parts)-1]
	switch detail {
	case "credential_rejected":
		return "The provider rejected this route's credential. Check the account in Admin and refresh its model list."
	case seam.CauseChatGPTSignInAgain:
		return seam.ChatGPTSignInAgainMessage
	case "credential_absent":
		return "This route has no available credential. Connect the account in Admin and refresh its model list."
	case "provider_unreachable":
		return "The provider could not be reached. Check the connection and refresh its model list."
	case "invalid_inventory":
		return "The provider returned an unusable model list. Refresh the list or check the provider's status."
	case "discovery_unsupported":
		return "This route does not support model discovery, so Auto cannot select from its models."
	case "listing_request_invalid":
		return "The route's model-list endpoint is invalid. Check its endpoint in Admin."
	case "runtime_closed":
		return "The provider runtime has stopped. Reconnect the account before using Auto."
	case "model_listing_in_progress":
		return "This account's model list is still loading. Auto will become available when it arrives."
	case "model_list_not_read":
		return "This account's model list has not been read yet. Refresh it in the model picker."
	case "model_inventory_unavailable":
		return "This session has no model inventory for the account. Check the provider setup in Admin."
	}
	if strings.HasPrefix(detail, "provider_http_") {
		status := strings.TrimPrefix(detail, "provider_http_")
		if len(status) == 3 && status[0] >= '1' && status[0] <= '5' && status[1] >= '0' && status[1] <= '9' && status[2] >= '0' && status[2] <= '9' {
			return "The provider refused the model-list request (HTTP " + status + "). Check its status and refresh the model list."
		}
	}
	return "The account's model list could not be read. Refresh it in the model picker; check the account in Admin if it still fails."
}
