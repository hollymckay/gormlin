package message

import (
	"context"
	"errors"
	"strings"

	"github.com/jeffpierce/gormlin/internal/objects"
	"github.com/jeffpierce/gormlin/internal/outcome"
	"github.com/jeffpierce/gormlin/internal/provider"
	"github.com/jeffpierce/gormlin/internal/seam"
)

// ImageObjectReader resolves exact immutable references, never page-supplied
// filesystem paths or arbitrary URLs. Implemented by objects.Store.
type ImageObjectReader interface {
	Read(context.Context, objects.Ref) ([]byte, error)
}

// hydrateImages prepares the detached provider view of a request's images.
// A planning walk first measures only the images the selected adapter will
// actually send as media. Ordinary images in the newest user message are
// pinned; subagent images can join replay so a tight budget turns them into
// notes instead of refusing the parent. When replay does not fit, the most
// recent images are kept and older ones become placeholders in this view only.
// On a model that does not accept images, a newest admitted ordinary image is
// refused by name and other images become placeholders naming the model.
// providerRejected says the provider already refused this operation's images,
// so they are handled the same way. The durable transcript and canonical
// request content are never changed. The report says what to tell the user
// once dispatch has decided whether history was replayed.
func (a *Authority) hydrateImages(ctx context.Context, adapter seam.ProviderAdapter, req seam.DispatchRequest, providerRejected bool) (seam.DispatchRequest, imageReplayReport, error) {
	// An adapter that does not replay history as media (Codex: a resumed
	// thread holds its own history, a new thread names earlier attachments and
	// images in text) never sends earlier objects, so they are neither read
	// nor expanded: an unreadable earlier image cannot refuse the send, and an
	// earlier attached file is not inflated into text the context estimate
	// never counted. History passes through unchanged.
	if adapterReplaysHistory(adapter, req) {
		return a.hydrateRequestImages(ctx, adapter, req, providerRejected)
	}
	history := req.History.Entries
	req.History.Entries = nil
	hydrated, report, err := a.hydrateRequestImages(ctx, adapter, req, providerRejected)
	hydrated.History.Entries = history
	return hydrated, report, err
}

func (a *Authority) hydrateRequestImages(ctx context.Context, adapter seam.ProviderAdapter, req seam.DispatchRequest, providerRejected bool) (seam.DispatchRequest, imageReplayReport, error) {
	req, err := a.materializeAttachmentDocuments(ctx, adapter, req)
	if err != nil {
		return req, imageReplayReport{}, err
	}
	delivery := imageDeliveryFor(adapter, req)
	newest := findNewestMessage(req)
	model, basis := req.Binding.VendorModelID, imageBasis(adapter, req)
	if providerRejected {
		delivery.supported, basis = false, outcome.ImageBasisProvider
	}
	if _, refused := a.imageReplayRefused.Load(req.Binding.AccountID); refused {
		// The provider refused this account's generated images as replayed items
		// (image_replay_rejection.go): none is read, so each goes as the text note,
		// marked so the adapter logs reason provider_refused_replay.
		delivery.generated = func(seam.ContentBlock) bool { return false }
		delivery.generatedWithheld = provider.ReplayProviderRefused
	}
	computerUsePlan, err := planComputerUseScreenshots(ctx, req, delivery)
	if err != nil {
		return req, imageReplayReport{}, err
	}
	plan := &imageHydrator{ctx: ctx, delivery: delivery, model: model, basis: basis, limit: requestImageLimit,
		planning: true, newest: newest, toolNames: make(map[seam.OpaqueID]string), computerUsePlan: computerUsePlan}
	if _, err := plan.request(req); err != nil {
		return req, imageReplayReport{}, err
	}
	keepFrom, err := plan.tally.keepFrom(requestImageLimit)
	if err != nil {
		return req, imageReplayReport{}, err
	}
	omitLarge := a.largeImagesToOmit(ctx, &plan.tally, keepFrom, delivery.manyImages)
	req.HostTools = a.attachImageResultHydration(adapter, req, req.HostTools)
	h := &imageHydrator{ctx: ctx, reader: a.imageObjects, delivery: delivery, model: model, basis: basis,
		limit: requestImageLimit, keepFrom: keepFrom, omitLarge: omitLarge, newest: newest,
		toolNames: make(map[seam.OpaqueID]string), computerUsePlan: computerUsePlan}
	hydrated, err := h.request(req)
	h.logChildImages(ctx, a.imageLog(req), req.Command.OperationID)
	if err != nil {
		return req, imageReplayReport{}, err
	}
	a.logGeneratedUnread(ctx, a.imageLog(req), req, h.generatedUnread)
	a.observeImagesNotAccepted(ctx, req, h.tally, basis)
	a.observeLargeImagesOmitted(ctx, req, h.tally, delivery.manyImages)
	report := a.observeRequestImages(ctx, req, h.tally, adapterReplaysHistory(adapter, req))
	report.computerUse = h.computerUseTrim
	return hydrated, report, nil
}

// adapterReplaysHistory reads the optional capability of an adapter that may
// continue a provider-held thread instead of sending history (Codex resumes a
// native thread). Undeclared adapters send the history they are given.
func adapterReplaysHistory(adapter seam.ProviderAdapter, req seam.DispatchRequest) bool {
	if c, ok := adapter.(interface {
		ReplaysHistoryFor(seam.DispatchRequest) bool
	}); ok {
		return c.ReplaysHistoryFor(req)
	}
	return true
}

func (a *Authority) attachImageResultHydration(adapter seam.ProviderAdapter, req seam.DispatchRequest, control *seam.HostToolControl) *seam.HostToolControl {
	if control == nil || !adapterSupportsImageInput(adapter, req) {
		return control
	}
	copy := *control
	previous := copy.HydrateImages
	copy.HydrateImages = func(ctx context.Context, result seam.ToolResult) (seam.ToolResult, error) {
		if previous != nil {
			var err error
			result, err = previous(ctx, result)
			if err != nil {
				return result, err
			}
		}
		// A native tool reply is one result, bounded on its own as before.
		h := imageHydrator{ctx: ctx, reader: a.imageObjects, limit: nativeReplyImageLimit, native: true,
			delivery: imageDelivery{supported: true, toolResults: true, assistant: true}}
		content, err := h.visit(result.Content, 0, false, true, "")
		if err != nil {
			return result, err
		}
		result.Content = content
		return result, nil
	}
	return &copy
}

// adapterSupportsImageInput is the one image gate admission, the hydrator and
// tool replies share. A model whose retained facts list input modalities
// without "image" takes none on any route, whatever its adapter declares: the
// composer labels that model "Text only, no images" from the same fact.
// Otherwise the adapter decides, and unknown modalities stay its call.
func adapterSupportsImageInput(adapter seam.ProviderAdapter, req seam.DispatchRequest) bool {
	if modelReportsNoImageInput(req.RouteModel) {
		return false
	}
	if capability, ok := adapter.(interface {
		SupportsImageInputFor(seam.DispatchRequest) bool
	}); ok {
		return capability.SupportsImageInputFor(req)
	}
	capability, ok := adapter.(interface{ SupportsImageInput() bool })
	return ok && capability.SupportsImageInput()
}

// imageDelivery names which image positions the selected adapter's vendor
// request carries as media. A position it does not carry is never read for
// the provider and never counted against the request image budget.
type imageDelivery struct {
	supported   bool // the route accepts image input at all
	toolResults bool // images inside tool results are sent as media
	assistant   bool // images in assistant turns are sent as media
	// generated decides one model-produced assistant image (a block with
	// Generated set) when the adapter declares DeliversAssistantImage: only the
	// blocks its encoder replays as media are read and budgeted. Without it,
	// assistant decides for them too.
	generated func(seam.ContentBlock) bool
	// generatedWithheld, when set, is the provider reason code put on every
	// generated image not read for this request (provider.WithheldGeneratedImageData).
	generatedWithheld string
	// manyImages is the number of images and documents above which the provider
	// refuses a request with one large image (image_size.go); 0 is no such limit.
	manyImages int
	// resultMedia reports whether an object in a tool result counts to manyImages.
	resultMedia func(block seam.ContentBlock, isError bool) bool
}

// sendsGenerated reports whether the adapter sends this model-produced
// assistant image back as media.
func (d imageDelivery) sendsGenerated(block seam.ContentBlock) bool {
	if d.generated != nil {
		return d.generated(block)
	}
	return d.assistant
}

// imageDeliveryFor reads the optional adapter capabilities. An adapter that
// does not declare them is taken to send every image it is given.
func imageDeliveryFor(adapter seam.ProviderAdapter, req seam.DispatchRequest) imageDelivery {
	d := imageDelivery{supported: adapterSupportsImageInput(adapter, req), toolResults: true, assistant: true}
	if c, ok := adapter.(interface {
		DeliversToolResultImagesFor(seam.DispatchRequest) bool
	}); ok {
		d.toolResults = c.DeliversToolResultImagesFor(req)
	}
	if c, ok := adapter.(interface {
		DeliversAssistantImagesFor(seam.DispatchRequest) bool
	}); ok {
		d.assistant = c.DeliversAssistantImagesFor(req)
	}
	if c, ok := adapter.(interface {
		DeliversAssistantImage(seam.DispatchRequest, seam.ContentBlock) bool
	}); ok {
		d.generated = func(block seam.ContentBlock) bool { return c.DeliversAssistantImage(req, block) }
	}
	if c, ok := adapter.(interface {
		ManyImagesLimit() int
		SendsToolResultMedia(block seam.ContentBlock, isError bool) bool
	}); ok {
		d.manyImages, d.resultMedia = c.ManyImagesLimit(), c.SendsToolResultMedia
	}
	return d
}

func imageObjectRef(b seam.ContentBlock) (objects.Ref, error) {
	ref, err := contentObjectRef(b)
	if err != nil {
		return objects.Ref{}, err
	}
	if !supportedImageMediaType(ref.MediaType) {
		return objects.Ref{}, errors.New("unsupported image media type")
	}
	return ref, nil
}

func supportedImageMediaType(mediaType string) bool {
	switch mediaType {
	case "image/png", "image/jpeg", "image/gif", "image/webp":
		return true
	default:
		return false
	}
}

const objectURIPrefix = "gormlin-objects://sha256/"

func contentObjectRef(b seam.ContentBlock) (objects.Ref, error) {
	if !strings.HasPrefix(b.URI, objectURIPrefix) {
		return objects.Ref{}, errors.New("image is not an immutable object reference")
	}
	parts := strings.Split(strings.TrimPrefix(b.URI, objectURIPrefix), "/")
	if len(parts) != 3 || len(parts[2]) != 64 || parts[0] != parts[2][:2] || parts[1] != parts[2][2:4] {
		return objects.Ref{}, errors.New("malformed image object reference")
	}
	if b.Size <= 0 || b.Size > objects.MaxSize {
		return objects.Ref{}, errors.New("invalid image object size")
	}
	if b.MediaType == "" || strings.ContainsAny(b.MediaType, "\r\n\x00") {
		return objects.Ref{}, errors.New("invalid attachment media type")
	}
	return objects.Ref{Digest: parts[2], MediaType: b.MediaType, Size: b.Size}, nil
}
