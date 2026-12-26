package message

import (
	"bytes"

	"image"
	"image/color"
	"image/png"

	"testing"
)

// The model-output media contract end to end through the host: a real
// OpenAI adapter decodes a real-shaped Responses stream carrying a hosted
// image_generation_call; the host stores the image in a real object store;
// the stream shows a live card and the image; the committed transcript keeps
// the image block with provenance; the usage facts carry the image for
// pricing. No network: the transport replays the recorded stream.

func witnessPNG(t *testing.T) []byte {
	t.Helper()
	img := image.NewRGBA(image.Rect(0, 0, 64, 48))
	for y := 0; y < 48; y++ {
		for x := 0; x < 64; x++ {
			img.Set(x, y, color.RGBA{uint8(x * 4), uint8(y * 5), 160, 255})
		}
	}
	var out bytes.Buffer
	if err := png.Encode(&out, img); err != nil {
		t.Fatal(err)
	}
	return out.Bytes()
}
