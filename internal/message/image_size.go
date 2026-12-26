package message

import (
	"context"
	"fmt"
	"os"
	"slices"
	"strings"

	"github.com/jeffpierce/gormlin/internal/imageprep"
	"github.com/jeffpierce/gormlin/internal/objects"
	"github.com/jeffpierce/gormlin/internal/seam"
)

// A provider may refuse a request that carries one image over
// imageprep.MaxSide among more than a number of images and documents, which
// its adapter declares (ManyImagesLimit). Images are scaled when they enter a
// chat; chats from before that still hold larger ones.

const (
	imageSizeNoticeCode    = "NOTICE-IMAGE-SIZE-LIMIT"
	imageSizeNoticeMessage = "Some earlier pictures in this conversation are no longer sent to the model. " +
		"A request with more than %d pictures may not carry one over %d pixels a side, so Gormlin " +
		"replaces the oldest of those with a placeholder. Every picture stays in the saved conversation."
)

type largeImagesRefusedKey struct{}

// withLargeImagesRefused marks a request that is sent again after the provider
// refused its images for their size.
func withLargeImagesRefused(ctx context.Context, refused bool) context.Context {
	return context.WithValue(ctx, largeImagesRefusedKey{}, refused)
}

func largeImagesRefused(ctx context.Context) bool {
	refused, _ := ctx.Value(largeImagesRefusedKey{}).(bool)
	return refused
}

// largeImagesToOmit names the replayed ordinals left out so that the provider
// takes the request: the oldest large images, until at most limit remain.
// After a refusal every large replayed image goes, whatever the count. When a
// large image has to stay (the newest message's own), or the provider refused a
// size not seen here, older images of any size go to get down to
// limit. Only what is sent as an image or a document counts; a provider that
// declares no limit (0) keeps every image.
func (a *Authority) largeImagesToOmit(ctx context.Context, t *imageTally, keepFrom, limit int) map[int]bool {
	refused := largeImagesRefused(ctx)
	count := t.pinnedImages + t.documents
	for i := keepFrom; i < len(t.replayedBlocks); i++ {
		if !t.replayedText[i] {
			count++
		}
	}
	if limit <= 0 || count <= limit && !refused {
		return nil
	}
	omit := map[int]bool{}
	for i := keepFrom; i < len(t.replayedBlocks) && (refused || count > limit); i++ {
		if !t.replayedText[i] && a.largeImage(t.replayedBlocks[i]) {
			omit[i] = true
			count--
		}
	}
	largeStays := refused || slices.ContainsFunc(t.pinnedBlocks, a.largeImage)
	for i := keepFrom; i < len(t.replayedBlocks) && largeStays && count > limit; i++ {
		if !t.replayedText[i] && !omit[i] {
			omit[i] = true
			count--
		}
	}
	return omit
}

// markText records that the provider gets a replayed object as text.
func (t *imageTally) markText(ordinal int) {
	if t.replayedText == nil {
		t.replayedText = map[int]bool{}
	}
	t.replayedText[ordinal] = true
}

// largeImage reads only the stored image's header. One that cannot be read is
// not large: sending it reports what is wrong with it.
func (a *Authority) largeImage(b seam.ContentBlock) bool {
	store, ok := a.imageObjects.(interface {
		Path(objects.Ref) (string, error)
	})
	ref, err := contentObjectRef(b)
	if !ok || err != nil || !strings.HasPrefix(ref.MediaType, "image/") {
		return false
	}
	path, err := store.Path(ref)
	if err != nil {
		return false
	}
	file, err := os.Open(path)
	if err != nil {
		return false
	}
	defer file.Close()
	width, height, err := imageprep.HeaderSize(file)
	return err == nil && max(width, height) > imageprep.MaxSide
}

// omits reports and counts whether a replayed object is left out.
func (h *imageHydrator) omits(ordinal int, size int64) bool {
	switch {
	case ordinal < h.keepFrom:
		h.tally.omit(size, h.current)
	case h.omitLarge[ordinal]:
		h.tally.omittedLarge++
	default:
		return false
	}
	return true
}

func (a *Authority) observeLargeImagesOmitted(ctx context.Context, req seam.DispatchRequest, t imageTally, limit int) {
	if t.omittedLarge == 0 {
		return
	}
	log := a.imageLog(req)
	reason := "many_images_with_a_large_one"
	if largeImagesRefused(ctx) {
		reason = "provider_refused_image_size"
	}
	notice, noticeReason, noticeErr := a.noticeImageOnce(ctx, req, log, imageSizeNoticeCode,
		fmt.Sprintf(imageSizeNoticeMessage, limit, imageprep.MaxSide))
	fields := append(imageFields(t, "context_assembly"), "receipt", true, "reason", reason, "omitted_large_images", t.omittedLarge,
		"limit_side_px", imageprep.MaxSide, "many_images", limit, "notice", notice)
	if noticeReason != "" {
		fields = append(fields, "notice_reason", noticeReason)
	}
	if noticeErr != nil {
		fields = append(fields, "notice_cause", noticeErr)
	}
	log.Info("message: large earlier images omitted from request", fields...)
}
