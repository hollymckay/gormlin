package openaicompat

import (
	"github.com/jeffpierce/gormlin/internal/provider"
	"github.com/jeffpierce/gormlin/internal/provider/openai"
	"github.com/jeffpierce/gormlin/internal/seam"
)

// Image capability of an OpenAI-format host (gormlin_bugs:261, ruling
// gormlin:189). The shared Chat Completions encoder sends user images as
// image_url parts and moves tool-result images into one user message after
// the tool messages. Which model takes images is known only from the host's
// listing (architecture.input_modalities); where a host does not report it,
// images stay text references, logged with cause model_vision_unreported.

// SupportsImageInputFor admits images for a model the host lists as taking them.
func (*Adapter) SupportsImageInputFor(req seam.DispatchRequest) bool {
	return openai.ModelReportsImageInput(req)
}

// SupportsImageInput is false: the route itself does not know whether a model
// takes images, so an unlisted model's placeholder says images are not sent on
// this route rather than that the model cannot take them.
func (*Adapter) SupportsImageInput() bool { return false }

// DeliversToolResultImagesFor sends tool images only to a listed vision model,
// so an automatic tool round never fails on an image the user did not attach;
// otherwise it logs the withheld images and their cause.
func (a *Adapter) DeliversToolResultImagesFor(req seam.DispatchRequest) bool {
	return openai.DeliversChatToolResultImages(a.log, req)
}

// DeliversAssistantImagesFor: Chat Completions takes no assistant images; the
// encoder writes the shared text note, so they are neither read nor budgeted.
func (*Adapter) DeliversAssistantImagesFor(seam.DispatchRequest) bool { return false }

// DeliversAssistantImage: an earlier generated image goes back as a user
// image part to a model the host lists as taking images, like every other
// route (provider.GeneratedImageGate); otherwise it is the shared note.
func (*Adapter) DeliversAssistantImage(req seam.DispatchRequest, block seam.ContentBlock) bool {
	send, _ := provider.GeneratedImageGate(req.RouteModel, block)
	return send
}
