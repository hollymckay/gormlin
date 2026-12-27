//go:build unix

package browser

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/jeffpierce/gormlin/internal/seam"
)

// Class 6: a writerless FIFO must refuse without blocking or touching the page.
func TestTextSourceFIFO(t *testing.T) {
	dir := t.TempDir()
	if err := syscall.Mkfifo(filepath.Join(dir, "pipe"), 0600); err != nil {
		t.Fatal(err)
	}
	root, err := os.OpenRoot(dir)
	if err != nil {
		t.Fatal(err)
	}
	defer root.Close()
	calls := 0
	port := &recordingFillDOM{}
	port.target.Context = seam.BrowserReadContext{BrowserID: 1, FrameID: "f", RendererID: "r", ContextID: "c"}
	f := Family{DOM: port, TextFileRoot: root, Host: measuredInputHost{observe: func(context.Context, string) { calls++ }}}
	done := make(chan error, 1)
	go func() {
		_, err := f.typeIntoSelector(t.Context(), map[string]any{"selector": "input", "text_file": "pipe"})
		done <- err
	}()
	select {
	case err := <-done:
		if err == nil || !strings.Contains(err.Error(), "ERR-BROWSER-TEXT-SOURCE") || !strings.Contains(err.Error(), "regular file") || calls != 0 || len(port.fills) != 0 {
			t.Fatal("expected regular file refusal before input")
		}
	case <-time.After(5 * time.Second):
		t.Fatal("waiting for FIFO writer")
	}
}
