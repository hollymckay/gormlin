package imageimport

import (
	"bytes"
	"encoding/binary"
	"image"
	"image/color"
	"image/jpeg"
	"testing"
)

// A 48-megapixel phone photo used to be refused with "image dimensions exceed
// the supported limit" (Jeff, 2026-11-25). It is attached now: scaled to the
// 2000 px a chat takes and turned upright from its EXIF orientation.
func TestBigSidewaysPhoneJPEGIsAttachedUpright(t *testing.T) {
	const w, h = 8064, 6048 // 48 MP, stored sideways with orientation 6
	src := image.NewRGBA(image.Rect(0, 0, w, h))
	for y := 0; y < h; y += 8 {
		for x := 0; x < w; x += 8 {
			src.Set(x, y, color.RGBA{R: uint8(x), G: uint8(y), B: 90, A: 255})
		}
	}
	var body bytes.Buffer
	if err := jpeg.Encode(&body, src, &jpeg.Options{Quality: 80}); err != nil {
		t.Fatal(err)
	}
	data := withOrientation(body.Bytes(), 6)
	info, err := classify("IMG_0308.jpeg", data)
	if err != nil {
		t.Fatalf("refused: %v", err)
	}
	p := info.prepared
	if p == nil || !p.Converted || p.Orientation != 6 {
		t.Fatalf("not converted with orientation: %+v", p)
	}
	// Sideways 8064x6048 displays as portrait: 2000 tall, 1500 wide.
	if info.width != 1500 || info.height != 2000 || len(p.Data) > 5<<20 || info.mediaType != "image/jpeg" {
		t.Fatalf("got %s %dx%d %d bytes", info.mediaType, info.width, info.height, len(p.Data))
	}
}

// withOrientation inserts an APP1 Exif segment carrying only Orientation.
func withOrientation(jpg []byte, orientation uint16) []byte {
	tiff := []byte("II*\x00\x08\x00\x00\x00")
	ifd := make([]byte, 2+12+4)
	binary.LittleEndian.PutUint16(ifd[0:], 1)
	binary.LittleEndian.PutUint16(ifd[2:], 0x0112)
	binary.LittleEndian.PutUint16(ifd[4:], 3)
	binary.LittleEndian.PutUint32(ifd[6:], 1)
	binary.LittleEndian.PutUint16(ifd[10:], orientation)
	payload := append(append([]byte("Exif\x00\x00"), tiff...), ifd...)
	seg := []byte{0xFF, 0xE1, 0, 0}
	binary.BigEndian.PutUint16(seg[2:], uint16(len(payload)+2))
	out := append([]byte{}, jpg[:2]...)
	out = append(out, seg...)
	out = append(out, payload...)
	return append(out, jpg[2:]...)
}
