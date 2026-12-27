package provider

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"log/slog"
	"sort"
	"strings"

	"github.com/jeffpierce/gormlin/internal/imageprep"
	"github.com/jeffpierce/gormlin/internal/seam"
)

// Why an earlier model-generated image went to the model as the text note, or
// was shrunk before it went as an image. Closed codes, logged per dispatch.
const (
	ReplayModelNoImageInput  = "model_no_image_input"
	ReplayCapabilityUnknown  = "capability_unknown"
	ReplayTooLargeDownscaled = "too_large_downscaled"
	ReplayTooLargeNote       = "too_large_note"
	ReplayBytesMissing       = "bytes_missing"
	ReplayFailureImage       = "failure_image"
	// ReplayProviderRefused: the provider refused this account's earlier
	// generated image as replayed input, so the host withholds the bytes for
	// the rest of the process (message/images.go, WithheldGeneratedImageData).
	ReplayProviderRefused = "provider_refused_replay"
	// ReplayCallWithoutResult: the image was held for a user-side message
	// after a tool call that never got its result, so it could not be placed
	// without splitting that call from its result.
	ReplayCallWithoutResult = "call_without_result"
)

// WithheldGeneratedImageData is the detached provider-view payload the host
// puts on an earlier generated image it deliberately did not read, naming
// why, so the adapter's note carries that reason rather than bytes_missing.
func WithheldGeneratedImageData(reason string) json.RawMessage {
	raw, _ := json.Marshal(map[string]string{"encoding": "withheld", "reason": reason})
	return raw
}

// ModelImageInputFact reads the selected model's recorded input modalities.
// A reported list is known (with or without "image"); none reported is
// unknown. Never guessed from the model's name.
func ModelImageInputFact(route *seam.RouteModelCoordinate) (accepts, known bool) {
	if route == nil || route.Capabilities == nil || len(route.Capabilities.InputModalities) == 0 {
		return false, false
	}
	for _, modality := range route.Capabilities.InputModalities {
		if modality == "image" {
			return true, true
		}
	}
	return false, true
}

// GeneratedImageGate is the one rule (Jeff, 2026-12-01: "any model that takes
// image input gets the pixels") for an earlier model-generated image in an
// assistant turn, whatever model, account or route made it: it goes back as
// image input when the current model's recorded capabilities take images and
// the block has a stored object; otherwise the reason it becomes the note.
// The host reads exactly the blocks this passes (DeliversAssistantImage).
func GeneratedImageGate(route *seam.RouteModelCoordinate, block seam.ContentBlock) (send bool, reason string) {
	g := block.Generated
	if block.Type != seam.ContentBlockImage || g == nil {
		return false, ReplayBytesMissing
	}
	if g.Failure != nil {
		return false, ReplayFailureImage
	}
	switch accepts, known := ModelImageInputFact(route); {
	case !known:
		return false, ReplayCapabilityUnknown
	case !accepts:
		return false, ReplayModelNoImageInput
	}
	if block.URI == "" {
		return false, ReplayBytesMissing
	}
	return true, ""
}

// GeneratedImageBytes returns the base64 bytes and media type to send for a
// block that passed the gate, from the host-hydrated payload. An image over
// maxBytes is downscaled (aspect ratio kept) or, failing that, refused with
// ReplayTooLargeNote. reason is "" or ReplayTooLargeDownscaled when ok.
func GeneratedImageBytes(block seam.ContentBlock, maxBytes int) (data, mediaType, reason string, ok bool) {
	var payload struct {
		Encoding string `json:"encoding"`
		Data     string `json:"data"`
		Reason   string `json:"reason"`
	}
	if len(block.Data) > 0 && json.Unmarshal(block.Data, &payload) == nil && payload.Encoding == "withheld" &&
		payload.Reason == ReplayProviderRefused {
		return "", "", ReplayProviderRefused, false
	}
	if len(block.Data) == 0 || json.Unmarshal(block.Data, &payload) != nil || payload.Encoding != "base64" || payload.Data == "" {
		return "", "", ReplayBytesMissing, false
	}
	switch block.MediaType {
	case "image/png", "image/jpeg", "image/gif", "image/webp":
	default:
		return "", "", ReplayBytesMissing, false
	}
	decoded, err := base64.StdEncoding.Strict().DecodeString(payload.Data)
	if err != nil || len(decoded) == 0 {
		return "", "", ReplayBytesMissing, false
	}
	if len(decoded) <= maxBytes {
		return payload.Data, block.MediaType, "", true
	}
	// imageprep is the composer's own converter: it keeps the aspect ratio
	// and re-encodes at most imageprep.MaxSide px a side within imageprep.MaxBytes.
	smaller, err := imageprep.Prepare(decoded)
	if err != nil || !smaller.Converted || len(smaller.Data) > maxBytes {
		return "", "", ReplayTooLargeNote, false
	}
	return base64.StdEncoding.EncodeToString(smaller.Data), smaller.MediaType, ReplayTooLargeDownscaled, true
}

// GeneratedImageAttachedNote goes in the user-side message that carries an
// earlier generated image, so the model knows it is its own earlier output,
// which model drew it, and that the user did not send it.
func GeneratedImageAttachedNote(block seam.ContentBlock, downscaled bool) string {
	g := block.Generated
	parts := []string{}
	if g.Model != "" {
		parts = append(parts, "by "+g.Model)
	}
	if g.Generator != "" {
		parts = append(parts, "drawn with "+seam.GeneratorDisplay(g.Generator))
	}
	if g.Width > 0 && g.Height > 0 {
		parts = append(parts, fmt.Sprintf("%dx%d", g.Width, g.Height))
	}
	note := "[Gormlin: the image attached here was generated earlier in this conversation by the assistant"
	if len(parts) > 0 {
		note += " (" + strings.Join(parts, ", ") + ")"
	}
	note += ". It is re-attached so you can see it; the user did not send it."
	if downscaled {
		note += " It was downscaled to fit this provider's image size limit."
	}
	if prompt := clip(g.RevisedPrompt, 600); prompt != "" {
		note += " Prompt it was drawn from: " + fmt.Sprintf("%q", prompt)
	}
	return note + "]"
}

// GeneratedImageReplay counts how one request carried earlier generated
// images: as image input or as the note, with the reason for each note or
// downscale, and which models made them.
type GeneratedImageReplay struct {
	InputImages int
	Notes       int
	Reasons     map[string]int
	MadeBy      map[string]int
}

// Sent records one image sent as image input; reason is "" or a downscale.
func (r *GeneratedImageReplay) Sent(block seam.ContentBlock, reason string) {
	r.InputImages++
	r.record(block, reason)
}

// Noted records one image sent as the text note, and why. An assistant image
// with no generation record is not an earlier generated image and is not counted.
func (r *GeneratedImageReplay) Noted(block seam.ContentBlock, reason string) {
	if block.Generated == nil {
		return
	}
	r.Notes++
	r.record(block, reason)
}

// HeldGeneratedImage is one earlier generated image an encoder holds for a
// user-side message until every tool call so far has its result. It is
// counted when placed (Placed) or, if a call never gets its result, sent as
// the note instead (Unplaced), so the count matches what the request carries.
type HeldGeneratedImage struct {
	Block      seam.ContentBlock
	SizeReason string // "" or ReplayTooLargeDownscaled
}

// Placed counts held images that went into the request as image input.
func (r *GeneratedImageReplay) Placed(held []HeldGeneratedImage) {
	for _, h := range held {
		r.Sent(h.Block, h.SizeReason)
	}
}

// Unplaced counts held images that could not be placed and returns their
// notes, which the encoder sends in their place.
func (r *GeneratedImageReplay) Unplaced(held []HeldGeneratedImage) []string {
	notes := make([]string, 0, len(held))
	for _, h := range held {
		r.Noted(h.Block, ReplayCallWithoutResult)
		notes = append(notes, GeneratedMediaNote(h.Block))
	}
	return notes
}

func (r *GeneratedImageReplay) record(block seam.ContentBlock, reason string) {
	if reason != "" {
		if r.Reasons == nil {
			r.Reasons = map[string]int{}
		}
		r.Reasons[reason]++
	}
	maker := "unknown"
	if g := block.Generated; g != nil && g.Model != "" {
		maker = g.Model
	}
	if r.MadeBy == nil {
		r.MadeBy = map[string]int{}
	}
	r.MadeBy[maker]++
}

// Log writes the one INFO line per dispatch that carried any earlier
// generated image. Counts, codes and ids only; never bytes or prompts.
func (r GeneratedImageReplay) Log(ctx context.Context, log *slog.Logger, adapter string, req seam.DispatchRequest) {
	if log == nil || r.InputImages+r.Notes == 0 {
		return
	}
	modalities := "not_reported"
	if req.RouteModel != nil && req.RouteModel.Capabilities != nil && len(req.RouteModel.Capabilities.InputModalities) > 0 {
		modalities = strings.Join(req.RouteModel.Capabilities.InputModalities, ",")
	}
	log.InfoContext(ctx, "history carried earlier generated images", "receipt", true, "adapter", adapter,
		"decision_point", "generated_image_replay", "operation_id", req.Command.OperationID, "trace_id", req.Command.TraceID,
		"account_id", req.Binding.AccountID, "route_type_id", req.Binding.RouteTypeID, "receiving_model", req.Binding.VendorModelID,
		"receiving_input_modalities", modalities, "made_by_models", countList(r.MadeBy),
		"replayed_as_input_image", r.InputImages, "sent_as_text_note", r.Notes, "reasons", countList(r.Reasons))
}

func countList(counts map[string]int) string {
	if len(counts) == 0 {
		return "none"
	}
	keys := make([]string, 0, len(counts))
	for key := range counts {
		keys = append(keys, key)
	}
	sort.Strings(keys)
	for i, key := range keys {
		keys[i] = fmt.Sprintf("%s=%d", key, counts[key])
	}
	return strings.Join(keys, ",")
}
