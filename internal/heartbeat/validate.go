package heartbeat

import (
	"encoding/json"
	"errors"
	"time"

	"github.com/jeffpierce/gormlin/internal/seam"
)

func validID(id seam.OpaqueID) bool { return id != "" && len(id) <= maxIdentitySize }

func validCoordinate(c seam.ConversationCoordinate, agent seam.OpaqueID) bool {
	return validID(c.ConversationID) && validID(c.StandingAgentID) && c.StandingAgentID == agent && validID(c.HeadID) && c.Generation >= 0
}

func validBinding(b seam.WorkBindingIntent) bool {
	return validID(b.ModelBindingID) && validID(b.AccountID) && validID(b.RouteInstanceID) && validID(b.RouteTypeID) &&
		b.VendorModelID != "" && len(b.VendorModelID) <= maxIdentitySize && b.ExecutionMode.Valid() &&
		validID(seam.OpaqueID(b.CredentialReferenceID)) && validID(b.CredentialSourceID) && validID(b.BillingLaneID)
}

func validRouteModel(choice *seam.RouteModelCoordinate) bool {
	return choice != nil && choice.RouteModelIntent.Complete() &&
		len(choice.VendorModelID) <= maxIdentitySize
}

func validSelection(binding seam.WorkBindingIntent, choice *seam.RouteModelCoordinate) bool {
	// A schedule's route is historical provenance only. The shared inbox
	// resolves the conversation's current choice when this occurrence runs.
	if binding == (seam.WorkBindingIntent{}) && choice == nil {
		return true
	}
	if choice == nil {
		return validBinding(binding)
	}
	return binding == (seam.WorkBindingIntent{}) && validRouteModel(choice)
}

// validateScheduleInput checks a schedule's coordinates. A clock schedule
// always has a due time; a trigger schedule's due is the zero time until a
// notice fires it.
func validateScheduleInput(agent seam.OpaqueID, destination seam.ConversationCoordinate, binding seam.WorkBindingIntent, route *seam.RouteModelCoordinate, revision uint64, timing Timing, prompt seam.Content, due time.Time) error {
	if timing == (Timing{}) {
		return errors.New("heartbeat: schedule coordinates are invalid")
	}
	return validateScheduleFields(agent, destination, binding, route, revision, timing.IsTrigger(), prompt, due)
}

// A patch that keeps the saved timing needs only its kind to check the due time.
func validateScheduleFields(agent seam.OpaqueID, destination seam.ConversationCoordinate, binding seam.WorkBindingIntent, route *seam.RouteModelCoordinate, revision uint64, isTrigger bool, prompt seam.Content, due time.Time) error {
	if !validID(agent) || !validCoordinate(destination, agent) || !validSelection(binding, route) || revision == 0 || (due.IsZero() && !isTrigger) {
		return errors.New("heartbeat: schedule coordinates are invalid")
	}
	raw, err := json.Marshal(prompt)
	if err != nil || len(raw) == 0 || len(raw) > maxPromptBytes {
		return errors.New("heartbeat: prompt exceeds the 64 KiB bound")
	}
	if len(prompt.Blocks) == 0 {
		return errors.New("heartbeat: prompt is empty")
	}
	return nil
}
