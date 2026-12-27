package message

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"sort"

	"github.com/jeffpierce/gormlin/internal/diag"
	"github.com/jeffpierce/gormlin/internal/provider"
	"github.com/jeffpierce/gormlin/internal/seam"
)

type childImageProjectionKey struct {
	operationID string
	mode        string
	cause       string
}

type childImageProjectionCount struct {
	images             int
	bytes              int64
	referenceSizeBytes int64
}

// childResultImage owns the no-refusal projection for a generated image that
// arrived through a subagent tool result. Other images use the regular path.
func (h *imageHydrator) childResultImage(block *seam.ContentBlock, inResult bool) (bool, error) {
	if !inResult || !isSubagentGeneratedImage(block) {
		return false, nil
	}
	if !h.delivery.supported || !h.delivery.toolResults {
		h.tally.notDelivered++
		if h.planning {
			return true, nil
		}
		h.childImageNote(block, "route_does_not_deliver_tool_images")
		return true, nil
	}
	if !supportedImageMediaType(block.MediaType) {
		if !h.planning {
			h.childImageNote(block, "unsupported_media_type")
		}
		return true, nil
	}
	if h.planning {
		return false, nil
	}
	ordinal := h.ordinal
	h.ordinal++
	if h.omits(ordinal, max(block.Size, 0)) {
		h.childImageNote(block, "request_image_budget")
		return true, nil
	}
	return true, h.hydrateChildImage(block, false)
}

func isSubagentGeneratedImage(block *seam.ContentBlock) bool {
	return block != nil && block.Type == seam.ContentBlockImage && block.Generated != nil && block.Generated.SourceOperationID != ""
}

func (h *imageHydrator) hydrateChildImage(block *seam.ContentBlock, attachment bool) error {
	priorBytes := h.tally.sentBytes
	if err := h.hydrate(block, attachment); err != nil {
		if errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded) {
			return err
		}
		cause := "reference_unavailable"
		if errors.Is(err, errImageRequestBudget) {
			cause = "request_image_budget"
		}
		h.childImageNote(block, cause)
		return nil
	}
	h.recordChildImage(block.Generated.SourceOperationID, h.tally.sentBytes-priorBytes, block.Size,
		"image", "route_delivers_tool_images")
	return nil
}

func (h *imageHydrator) childImageNote(block *seam.ContentBlock, cause string) {
	operationID, size := block.Generated.SourceOperationID, block.Size
	note := childImageNoteText(*block, cause)
	*block = seam.ContentBlock{Type: seam.ContentBlockText, Text: note}
	h.recordChildImage(operationID, 0, size, "note", cause)
}

func childImageNoteText(block seam.ContentBlock, cause string) string {
	switch cause {
	case "reference_unavailable":
		return fmt.Sprintf("[Gormlin: a subagent generated an image here (%s, %s), but its stored copy could not be read, so it is not included.]",
			childImageLabel(block.MediaType, "unknown media type"), childImageLabel(block.Filename, "unknown filename"))
	case "unsupported_media_type":
		return fmt.Sprintf("[Gormlin: a subagent generated an image here (%s, %s), but this media type is unsupported, so it is not included.]",
			childImageLabel(block.MediaType, "unknown media type"), childImageLabel(block.Filename, "unknown filename"))
	default:
		return provider.GeneratedMediaNote(block)
	}
}

func childImageLabel(value, fallback string) string {
	if value = placeholderFilename(value); value != "" {
		return value
	}
	return fallback
}

func (h *imageHydrator) recordChildImage(operationID seam.OpaqueID, deliveredBytes, referenceSize int64, mode, cause string) {
	if h.childImages == nil {
		h.childImages = make(map[childImageProjectionKey]childImageProjectionCount)
	}
	key := childImageProjectionKey{operationID: string(operationID), mode: mode, cause: cause}
	count := h.childImages[key]
	count.images++
	count.bytes += max(deliveredBytes, 0)
	if mode == "note" {
		count.referenceSizeBytes += max(referenceSize, 0)
	}
	h.childImages[key] = count
}

func (h *imageHydrator) logChildImages(ctx context.Context, log *slog.Logger, operationID seam.OpaqueID) {
	keys := make([]childImageProjectionKey, 0, len(h.childImages))
	for key := range h.childImages {
		keys = append(keys, key)
	}
	sort.Slice(keys, func(i, j int) bool {
		if keys[i].operationID != keys[j].operationID {
			return keys[i].operationID < keys[j].operationID
		}
		if keys[i].mode != keys[j].mode {
			return keys[i].mode < keys[j].mode
		}
		return keys[i].cause < keys[j].cause
	})
	for _, key := range keys {
		count := h.childImages[key]
		fields := []any{
			"module", "message", "operation_id", string(operationID), "child_operation_id", key.operationID,
			"decision", "projected", "cause", key.cause, "image_count", count.images,
			"bytes", count.bytes, "delivery_mode", key.mode,
		}
		if key.mode == "note" {
			fields = append(fields, "reference_size_bytes", count.referenceSizeBytes)
		}
		diag.Receipt(log).InfoContext(ctx, "child result images projected", fields...)
	}
}
