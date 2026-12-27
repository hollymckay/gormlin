package anthropic

import (
	"encoding/base64"
	"encoding/json"
	"fmt"

	"github.com/jeffpierce/gormlin/internal/seam"
)

// Anthropic accepts base64 image sources at the request boundary. The host
// hydrator owns artifact access; this adapter only validates the already
// supplied transient bytes and never follows ContentBlock.URI.
// Direct API limits are expressed in encoded bytes, not decoded file size.
// https://platform.claude.com/docs/en/build-with-claude/vision (2026-09-18)
const maxAnthropicImageBytes = 7_500_000
const maxAnthropicImageBase64 = 10_000_000

// maxAnthropicLargeImageRequest is the number of images and documents above
// which a request may not carry an image over 2000 pixels a side (same page).
const maxAnthropicLargeImageRequest = 20

type apiImageSource struct {
	Type      string `json:"type"`
	MediaType string `json:"media_type"`
	Data      string `json:"data"`
}

type hydratedImagePayload struct {
	Encoding string `json:"encoding"`
	Data     string `json:"data"`
}

func translateImageBlock(block seam.ContentBlock) (apiContentBlock, error) {
	if !supportedImageMediaType(block.MediaType) {
		return apiContentBlock{}, refuseDetail("image_type_unsupported", fmt.Sprintf("image media type %q is unsupported", block.MediaType))
	}
	if len(block.Data) == 0 || string(block.Data) == "null" {
		return apiContentBlock{}, refuseDetail("image_data_invalid", fmt.Sprintf("image %q has no hydrated data", block.MediaType))
	}
	var payload hydratedImagePayload
	if err := json.Unmarshal(block.Data, &payload); err != nil {
		return apiContentBlock{}, refuseDetail("image_data_invalid", "decode hydrated image: "+err.Error())
	}
	if payload.Encoding != "base64" {
		return apiContentBlock{}, refuseDetail("image_data_invalid", "hydrated image encoding must be base64")
	}
	if payload.Data == "" {
		return apiContentBlock{}, refuseDetail("image_data_invalid", "hydrated image has empty base64 data")
	}
	if len(payload.Data) > maxAnthropicImageBase64 {
		return apiContentBlock{}, refuseDetail("image_too_large", fmt.Sprintf("hydrated image exceeds %d encoded byte limit", maxAnthropicImageBase64))
	}
	decoded, err := base64.StdEncoding.Strict().DecodeString(payload.Data)
	if err != nil {
		return apiContentBlock{}, refuseDetail("image_data_invalid", "decode hydrated image base64: "+err.Error())
	}
	if len(decoded) == 0 {
		return apiContentBlock{}, refuseDetail("image_data_invalid", "hydrated image has empty decoded data")
	}
	if len(decoded) > maxAnthropicImageBytes {
		return apiContentBlock{}, refuseDetail("image_too_large", fmt.Sprintf("hydrated image exceeds %d byte limit", maxAnthropicImageBytes))
	}
	if block.Size > 0 && int64(len(decoded)) != block.Size {
		return apiContentBlock{}, refuseDetail("image_data_invalid", fmt.Sprintf("hydrated image size %d does not match declared size %d", len(decoded), block.Size))
	}
	return apiContentBlock{
		Type:   "image",
		Source: &apiImageSource{Type: "base64", MediaType: block.MediaType, Data: payload.Data},
	}, nil
}

func supportedImageMediaType(mediaType string) bool {
	switch mediaType {
	case "image/png", "image/jpeg", "image/gif", "image/webp":
		return true
	default:
		return false
	}
}

// SupportsImageInput lets message authority decide whether transient image
// hydration is safe for this adapter before paid dispatch begins.
func (*Adapter) SupportsImageInput() bool { return true }

// ManyImagesLimit declares maxAnthropicLargeImageRequest to the message
// authority, which leaves large earlier images out above it.
func (*Adapter) ManyImagesLimit() int { return maxAnthropicLargeImageRequest }

// SendsToolResultMedia reports whether an object in a tool result goes out as
// media and so counts to that limit: only an image does, and none in an error
// result (translateToolResultContent, textOnlyErrorResult). The rest is text.
func (*Adapter) SendsToolResultMedia(block seam.ContentBlock, isError bool) bool {
	return block.Type == seam.ContentBlockImage && !isError
}

// DeliversAssistantImagesFor: the Messages API takes images from the user
// only. An earlier generated image is decided per block by
// DeliversAssistantImage and moved to a user message
// (request_generated_images.go); any other assistant image is never read.
func (*Adapter) DeliversAssistantImagesFor(seam.DispatchRequest) bool { return false }
