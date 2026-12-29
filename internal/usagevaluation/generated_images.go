package usagevaluation

import (
	"encoding/json"
	"strings"

	"github.com/jeffpierce/gormlin/internal/seam"
)

// generatedImages reads the model-produced image usage an adapter recorded in
// the attempt's usage facts, so the estimate prices it apart from the chat
// tokens (internal/pricing/generated_images.go). Facts are numeric-only; any
// non-integer value is ignored rather than guessed.
func generatedImages(observation *seam.UsageObservation) *seam.PricingGeneratedImages {
	if observation == nil || len(observation.RawFacts) == 0 {
		return nil
	}
	var raw map[string]json.Number
	if json.Unmarshal(observation.RawFacts, &raw) != nil {
		return nil
	}
	facts := make(map[string]int64, len(raw))
	for key, value := range raw {
		if number, err := value.Int64(); err == nil {
			facts[key] = number
		}
	}
	return generatedImagesFromFacts(facts)
}

// generatedImagesFromFacts reads the image usage facts an adapter recorded
// (openai: image_generation_images:<generator>:<quality>:<size>,
// image_generation_partial_images:<generator>; gemini:
// candidates_image_token_count). Nil when there are none.
func generatedImagesFromFacts(facts map[string]int64) *seam.PricingGeneratedImages {
	out := &seam.PricingGeneratedImages{}
	for key, value := range facts {
		switch {
		case strings.HasPrefix(key, "image_generation_images:") && value > 0:
			if out.Images == nil {
				out.Images = map[string]int64{}
			}
			out.Images[strings.TrimPrefix(key, "image_generation_images:")] += value
		case strings.HasPrefix(key, "image_generation_partial_images:") && value > 0:
			if out.PartialImages == nil {
				out.PartialImages = map[string]int64{}
			}
			out.PartialImages[strings.TrimPrefix(key, "image_generation_partial_images:")] += value
		case strings.HasPrefix(key, "image_generation_tool_tokens:") && value > 0:
			if out.ToolTokens == nil {
				out.ToolTokens = map[string]int64{}
			}
			out.ToolTokens[strings.TrimPrefix(key, "image_generation_tool_tokens:")] += value
		case key == "candidates_image_token_count" && value > 0:
			tokens := value
			out.ImageOutputTokens = &tokens
		}
	}
	if out.Images == nil && out.PartialImages == nil && out.ImageOutputTokens == nil && out.ToolTokens == nil {
		return nil
	}
	return out
}
