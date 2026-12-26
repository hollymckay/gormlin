package joboutput

import (
	"context"

	"strings"

	"testing"

	"github.com/jeffpierce/gormlin/internal/seam"
)

// What earlier jobs kept never costs a new job its output. A shared total of
// 256 MiB once did: with that much retained, every new command came back with
// empty output and a global_quota gap (gormlin_bugs:387). Here the retained
// jobs hold 320 MiB between them (more than that total) and a new capture
// keeps every byte.
func TestRetainedOutputNeverStarvesNewCapture(t *testing.T) {
	r := newCaptureRig(t)
	for i := 0; i < 40; i++ {
		r.retain(8 << 20)
	}
	target := r.admit()
	c, err := r.out.Open(context.Background(), target, r.owner)
	if err != nil {
		t.Fatal(err)
	}
	const text = "main\n6f7ba56f7 the output a command printed\n"
	c.Offer(seam.JobStdout, []byte(text))
	cov, err := c.Finish(context.Background(), true)
	if err != nil {
		t.Fatal(err)
	}
	if cov.RetainedBytes != int64(len(text)) || cov.DroppedBytes != 0 || len(cov.LossReasons) != 0 {
		t.Fatalf("a new job lost output to what old jobs retained: %+v", cov)
	}
	page, err := r.out.Read(context.Background(), seam.JobOutputQuery{JobTarget: target, MaxBytes: seam.JobOutputQueryBytes})
	if err != nil || len(page.Parts) != 1 || page.Parts[0].Gap || string(page.Parts[0].Data) != text {
		t.Fatalf("the retained output did not read back: %+v %v", page, err)
	}
	if strings.Contains(r.log.String(), "job output loss") {
		t.Fatalf("a loss was logged:\n%s", r.log.String())
	}
}
