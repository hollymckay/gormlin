package message

import (
	"strings"

	"github.com/jeffpierce/gormlin/internal/provider"
	"github.com/jeffpierce/gormlin/internal/seam"
)

// block prepares one block, replacing it with text when it is omitted or not
// delivered. In a planning walk b points at canonical content and must not be
// written.
func (h *imageHydrator) block(b *seam.ContentBlock, assistant, inResult bool, toolName string) error {
	image := b.Type == seam.ContentBlockImage
	// An empty result attachment has no media payload to prepare; its
	// reference stays for the adapter's explicit text fallback.
	attachment := inResult && !image && b.Size > 0 && mediaBlockType(b.Type)
	if !image && !attachment {
		if h.planning && !inResult && b.Type == seam.ContentBlockDocument {
			h.tally.documents++
		}
		return nil
	}
	if b.GeneratedWithoutObject() {
		return nil // a named generation failure carries no object to send
	}
	if handled, err := h.childResultImage(b, inResult); handled {
		return err
	}
	switch {
	case image && !inResult && assistant && b.Generated != nil && !h.delivery.sendsGenerated(*b):
		// Model-produced media the adapter does not send back as media (another
		// route's or account's image, or a route that takes none): the adapter
		// sends its text note, so the object is neither read nor budgeted and
		// never refuses the turn. Bytes the host withholds on purpose say why.
		if !h.planning && h.delivery.generatedWithheld != "" {
			b.Data = provider.WithheldGeneratedImageData(h.delivery.generatedWithheld)
		}
		return nil
	case !h.delivery.supported && !inResult:
		return h.notAccepted(b, assistant)
	case !h.delivery.supported || (inResult && !h.delivery.toolResults):
		if !image {
			return nil
		}
		return h.projectNotDelivered(b)
	case !inResult && assistant && b.Generated == nil && !h.delivery.assistant:
		return nil // the adapter leaves assistant images out of its request
	case !image && !strings.HasPrefix(b.URI, objectURIPrefix):
		return nil
	}
	if h.trimComputerUseScreenshot(b, image, inResult, toolName) {
		return nil
	}
	// Planning measures the saved size only. A reference is validated when it
	// is actually sent, so a damaged image that is omitted never blocks.
	size := max(b.Size, 0)
	pinned := h.pinned(image && !inResult && !assistant)
	childImage := !inResult && isSubagentGeneratedImage(b)
	if pinned && !childImage {
		h.tally.pinnedImages++
		h.tally.pinnedBytes += size
		if h.planning {
			h.tally.pinnedBlocks = append(h.tally.pinnedBlocks, *b)
		}
	}
	if childImage && !supportedImageMediaType(b.MediaType) {
		if !h.planning {
			h.childImageNote(b, "unsupported_media_type")
		}
		return nil
	}
	if h.planning {
		if !pinned || childImage {
			if inResult && h.delivery.resultMedia != nil && !h.delivery.resultMedia(*b, h.errorResult) {
				h.tally.markText(len(h.tally.replayed))
			}
			h.tally.replayed = append(h.tally.replayed, size)
			h.tally.replayedBlocks = append(h.tally.replayedBlocks, *b)
		}
		return nil
	}
	if (!pinned || childImage) && !h.native {
		ordinal := h.ordinal
		h.ordinal++
		if h.omits(ordinal, size) {
			if childImage {
				h.childImageNote(b, "request_image_budget")
			} else {
				*b = seam.ContentBlock{Type: seam.ContentBlockText, Text: omittedPlaceholder(*b)}
			}
			return nil
		}
	}
	if childImage {
		return h.hydrateChildImage(b, attachment)
	}
	if image && !inResult && assistant && b.Generated != nil {
		return h.hydrateGenerated(b) // image_generated_unread.go: never refuses the turn
	}
	return h.hydrate(b, attachment)
}

// trimComputerUseScreenshot applies before general request image budgeting.
// Its placeholders exist only on the detached provider projection.
func (h *imageHydrator) trimComputerUseScreenshot(b *seam.ContentBlock, image, inResult bool, toolName string) bool {
	if !image || !inResult || toolName != computerUseToolName || h.computerUsePlan == nil ||
		isSubagentGeneratedImage(b) {
		return false
	}
	index := h.computerUseSeen
	h.computerUseSeen++
	if h.computerUsePlan.keeps(index) {
		if !h.planning {
			h.computerUseTrim.kept++
		}
		return false
	}
	h.computerUseTrim.omitted++
	h.computerUseTrim.omittedBytes += max(b.Size, 0)
	if !h.planning {
		*b = seam.ContentBlock{Type: seam.ContentBlockText,
			Text: "\n[earlier computer_use screenshot omitted: newer screenshot below]\n"}
	}
	return true
}
