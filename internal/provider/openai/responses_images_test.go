package openai

import (
	"testing"
)

// The Responses image_generation_call wire contract: usage facts for pricing,
// a named failure row for a failed call, and replay in the form OpenAI takes
// back with store=false (a user-side input_image) to any model that takes
// images (generated_image_replay_test.go); otherwise a text note.

// The one rejection that makes the message authority send a request again
// with the note: HTTP 400 unsupported_parameter on input for a request that
// replayed a generated image (an organization with Zero Data Retention,
// 2026-11-11). The same answer for a request that replayed none is not it.
func TestGeneratedImageReplayRejectionIsNamedOnlyWhenAnImageWasReplayed(t *testing.T) {
	refused := &HTTPError{Code: 400, ProviderCode: "unsupported_parameter", Param: "input", ReplayedImages: 1}
	if !refused.GeneratedImageReplayRejected() {
		t.Fatal("the Zero Data Retention answer to a replayed image is not recognised")
	}
	for _, other := range []*HTTPError{
		{Code: 400, ProviderCode: "unsupported_parameter", Param: "input"},
		{Code: 400, ProviderCode: "unsupported_parameter", Param: "tools", ReplayedImages: 1},
		{Code: 400, ProviderCode: "invalid_request_error", Param: "input", ReplayedImages: 1},
		{Code: 429, ProviderCode: "unsupported_parameter", Param: "input", ReplayedImages: 1},
	} {
		if other.GeneratedImageReplayRejected() {
			t.Fatalf("%+v was taken for a replay rejection", *other)
		}
	}
}
