package main

// link_test.go — the -link flag's syntax and its write path: occurrence_of
// edges land in the snapshot the run opened, through Store.MutateGraph, and a
// repeated edge reports already_present instead of writing twice.

import (
	"bytes"
	"context"
	"fmt"
	"io"
	"log/slog"
	"strings"
	"testing"

	"github.com/jeffpierce/gormlin/internal/palace"
	"github.com/jeffpierce/gormlin/internal/seam"
)

func TestApplyLinksWritesOccurrenceEdges(t *testing.T) {
	ctx := context.Background()
	store, err := palace.Open(ctx, t.TempDir(), "prime", slog.New(slog.NewTextHandler(io.Discard, nil)))
	if err != nil {
		t.Fatal(err)
	}
	for i := 0; i < 2; i++ {
		if _, err := store.MutateMemory(ctx, seam.PalaceMemoryMutation{CommandID: fmt.Sprintf("link-test-%d", i),
			Database: "prime", Action: "save",
			Memory: seam.PalaceMemory{MemoryType: "note", Subject: fmt.Sprintf("note %d", i+1), Content: "body"}}); err != nil {
			t.Fatal(err)
		}
	}
	var out bytes.Buffer
	if err := applyLinks(ctx, store, "prime:2>1", &out); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(out.String(), "prime:2>1 occurrence_of added added=1") {
		t.Fatalf("first link output = %q, want one added edge", out.String())
	}
	out.Reset()
	if err := applyLinks(ctx, store, "prime:2>1", &out); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(out.String(), "already_present") {
		t.Fatalf("second link output = %q, want already_present", out.String())
	}
	view, err := store.AcquireView(ctx, "prime")
	if err != nil {
		t.Fatal(err)
	}
	defer view.Release()
	edges := view.OutEdges(2)
	if len(edges) != 1 || edges[0].TargetID != 1 || edges[0].RelationType != palace.RelationOccurrenceOf || edges[0].Class != palace.EdgeClassSemantic {
		t.Fatalf("stored edges = %+v, want one semantic occurrence_of edge 2>1", edges)
	}
	if _, err := parseLinks("prime:2"); err == nil {
		t.Fatal("parseLinks accepted an entry with no target")
	}
}
