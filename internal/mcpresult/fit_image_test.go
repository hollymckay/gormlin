package mcpresult

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/binary"
	"encoding/json"
	"hash/crc32"
	"image"
	"image/png"
	"runtime"
	"strings"
	"testing"

	"github.com/jeffpierce/gormlin/internal/objects"
	"github.com/jeffpierce/gormlin/internal/seam"
)

// A tool's picture of a few bytes can state any size, and decoding it takes
// that much memory. Over the limit the model gets a line of text instead.
func TestHugeToolImageIsNotDecoded(t *testing.T) {
	var file bytes.Buffer
	if err := png.Encode(&file, image.NewGray(image.Rect(0, 0, 1, 1))); err != nil {
		t.Fatal(err)
	}
	// The IHDR chunk: its type at 12, width at 16, height at 20, checksum at 29.
	data := file.Bytes()
	binary.BigEndian.PutUint32(data[16:], 8001)
	binary.BigEndian.PutUint32(data[20:], 8000)
	binary.BigEndian.PutUint32(data[29:], crc32.ChecksumIEEE(data[12:29]))
	result, err := json.Marshal(map[string]any{"content": []map[string]string{
		{"type": "image", "mimeType": "image/png", "data": base64.StdEncoding.EncodeToString(data)}}})
	if err != nil {
		t.Fatal(err)
	}

	store := objects.Store{Root: t.TempDir()}
	var before, after runtime.MemStats
	runtime.ReadMemStats(&before)
	mapped, err := Mapper{Objects: store}.Map(context.Background(), seam.MCPCallResult{Server: "s", Tool: "t", Result: result})
	runtime.ReadMemStats(&after)
	if err != nil {
		t.Fatal(err)
	}
	if used := after.TotalAlloc - before.TotalAlloc; used > 16<<20 {
		t.Errorf("mapping %d bytes allocated %d MiB: the picture was decoded", len(result), used>>20)
	}
	original := mapped.Canonical.OriginalResult
	blocks := mapped.Canonical.Content.Blocks
	if len(blocks) != 1 || blocks[0].Type != seam.ContentBlockText ||
		!strings.Contains(blocks[0].Text, "8001 x 8000") || !strings.Contains(blocks[0].Text, original.URI) {
		t.Errorf("the model gets %+v, want one text line with the size and %s", blocks, original.URI)
	}
	kept, err := store.Read(context.Background(), objects.Ref{Digest: original.SHA256, Size: original.Size, MediaType: original.MediaType})
	if err != nil || !bytes.Equal(kept, result) {
		t.Errorf("the original result is not kept as it came: %v", err)
	}
}
