package message

import (
	"fmt"
	"strings"
	"unicode"

	"github.com/jeffpierce/gormlin/internal/objects"
	"github.com/jeffpierce/gormlin/internal/seam"
)

// imageLimit bounds the media objects one provider request carries.
type imageLimit struct {
	objects int
	bytes   int64 // decoded object bytes
}

// requestImageLimit is one request's image budget. Every HTTP adapter caps its
// JSON body near 32 MB (OpenAI and Ollama 32 MiB, Anthropic 32,000,000 bytes)
// and carries images as base64, a third larger than the object. 18 MiB of
// images encodes to 24 MiB, leaving the rest of the body for text and tools.
var requestImageLimit = imageLimit{objects: 32, bytes: 18 << 20}

// nativeReplyImageLimit bounds one native tool reply on its own, unchanged.
var nativeReplyImageLimit = imageLimit{objects: 32, bytes: objects.MaxSize}

// imageTally counts what one walk measured or prepared. Only objects the
// adapter sends as media are counted against the budget.
type imageTally struct {
	pinnedImages   int // ordinary newest-message images: always sent, never omitted
	pinnedBytes    int64
	replayed       []int64 // planning: sizes of other sent objects, oldest first
	sentObjects    int
	sentBytes      int64
	omittedObjects int
	omittedBytes   int64
	omittedCurrent int // omitted images from earlier messages of the current turn
	notDelivered   int // tool-result images the route carries as text only
	notAccepted    int // user/assistant images the model cannot take, sent as placeholders
	notAcceptedB   int64
	notAcceptedNew int // of those, the newest message's own images (delivered mid-turn, never admitted)

	pinnedBlocks   []seam.ContentBlock // planning: the pinned images
	replayedBlocks []seam.ContentBlock // planning: the objects replayed counts
	replayedText   map[int]bool        // planning: replayed ordinals the provider gets as text
	documents      int                 // planning: attached PDFs sent as documents
	omittedLarge   int                 // omitted by omitLarge (image_size.go)
}

func (t *imageTally) omit(size int64, current bool) {
	t.omittedObjects++
	t.omittedBytes += size
	if current {
		t.omittedCurrent++
	}
}

// keepFrom returns the first replayed ordinal that is sent: the most recent
// replayed objects that fit beside ordinary newest-message images. Subagent
// images join the replay list, so an oversized child result becomes a note.
func (t *imageTally) keepFrom(limit imageLimit) (int, error) {
	if t.pinnedImages > limit.objects || t.pinnedBytes > limit.bytes {
		return 0, &imageRefusal{reason: reasonImageAttachmentLimit, err: fmt.Errorf(
			"the newest message attaches %d images (%s); one request carries at most %d images and %s",
			t.pinnedImages, mib(t.pinnedBytes), limit.objects, mib(limit.bytes))}
	}
	count, bytes := t.pinnedImages, t.pinnedBytes
	keep := len(t.replayed)
	for i := len(t.replayed) - 1; i >= 0; i-- {
		if count+1 > limit.objects || bytes+t.replayed[i] > limit.bytes {
			break
		}
		count++
		bytes += t.replayed[i]
		keep = i
	}
	return keep, nil
}

// omittedPlaceholder stands in for an omitted object in the provider view
// only. It sits on its own line, because some encoders join adjacent text
// blocks with no separator, and names the file so the model can still refer
// to it.
func omittedPlaceholder(b seam.ContentBlock) string {
	kind := "attachment"
	if b.Type == seam.ContentBlockImage {
		kind = "image"
	}
	text := "[earlier " + kind + " omitted: request image limit"
	if name := placeholderFilename(b.Filename); name != "" {
		text += "; filename " + name
	}
	return "\n" + text + "]\n"
}

// placeholderFilename keeps a saved filename to one bracket-safe line.
func placeholderFilename(name string) string {
	name = strings.TrimSpace(strings.Map(func(r rune) rune {
		switch {
		case r == '[' || r == ']':
			return '_'
		case unicode.IsControl(r):
			return -1
		}
		return r
	}, name))
	if runes := []rune(name); len(runes) > 80 {
		name = string(runes[:80]) + "..."
	}
	return name
}

func mib(bytes int64) string {
	return fmt.Sprintf("%.1f MiB", float64(bytes)/(1<<20))
}
