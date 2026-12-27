package browser

import (
	"bytes"
	"fmt"
	"image"
	"image/jpeg"
	_ "image/png"

	"github.com/jeffpierce/gormlin/internal/imageprep"
)

// screenshotJPEGQuality is the JPEG quality for browser::screenshot.
const screenshotJPEGQuality = 75

// screenshotJPEG re-encodes the captured PNG as the JPEG the model is sent,
// within the size a chat takes, and returns the size sent.
func screenshotJPEG(png []byte) ([]byte, image.Point, error) {
	img, _, err := image.Decode(bytes.NewReader(png))
	if err != nil {
		return nil, image.Point{}, fmt.Errorf("decode captured PNG: %w", err)
	}
	img = imageprep.ScaleToFit(img, imageprep.MaxSide)
	var out bytes.Buffer
	if err := jpeg.Encode(&out, img, &jpeg.Options{Quality: screenshotJPEGQuality}); err != nil {
		return nil, image.Point{}, fmt.Errorf("encode JPEG: %w", err)
	}
	return out.Bytes(), img.Bounds().Size(), nil
}
