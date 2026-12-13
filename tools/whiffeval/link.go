// Gormlin-native. -link writes occurrence_of edges into the snapshot COPY
// whiffeval opens, through the same Store method the palace graph link tool
// calls (Store.MutateGraph), so an eval run can score the occurrence
// promotion without touching the operator's Palace. The copy is discarded
// when the run ends.
package main

import (
	"context"
	"fmt"
	"io"
	"strconv"
	"strings"

	"github.com/jeffpierce/gormlin/internal/palace"
	"github.com/jeffpierce/gormlin/internal/seam"
)

// linkSpec is one -link entry: "db:from>to", source from, target to.
type linkSpec struct {
	database string
	from, to int64
}

// parseLinks reads the comma-separated -link value.
func parseLinks(spec string) ([]linkSpec, error) {
	if strings.TrimSpace(spec) == "" {
		return nil, nil
	}
	var links []linkSpec
	for _, part := range strings.Split(spec, ",") {
		part = strings.TrimSpace(part)
		database, pair, ok := strings.Cut(part, ":")
		fromText, toText, arrow := strings.Cut(pair, ">")
		if !ok || !arrow || strings.TrimSpace(database) == "" {
			return nil, fmt.Errorf("-link %q: want db:from>to", part)
		}
		from, err := strconv.ParseInt(strings.TrimSpace(fromText), 10, 64)
		if err != nil || from < 1 {
			return nil, fmt.Errorf("-link %q: source id must be a positive integer", part)
		}
		to, err := strconv.ParseInt(strings.TrimSpace(toText), 10, 64)
		if err != nil || to < 1 {
			return nil, fmt.Errorf("-link %q: target id must be a positive integer", part)
		}
		links = append(links, linkSpec{database: strings.TrimSpace(database), from: from, to: to})
	}
	return links, nil
}

// applyLinks writes every -link edge, one receipt line each, and aborts the
// run on the first refused write.
func applyLinks(ctx context.Context, store *palace.Store, spec string, out io.Writer) error {
	links, err := parseLinks(spec)
	if err != nil {
		return err
	}
	for _, link := range links {
		strength := 1.0
		receipt, err := store.MutateGraph(ctx, seam.PalaceGraphMutation{
			CommandID:    fmt.Sprintf("whiffeval-link-%s-%d-%d", link.database, link.from, link.to),
			Database:     link.database,
			Action:       "link",
			SourceID:     link.from,
			TargetID:     link.to,
			RelationType: string(palace.RelationOccurrenceOf),
			Strength:     &strength,
		})
		if err != nil {
			return fmt.Errorf("-link %s:%d>%d: %w", link.database, link.from, link.to, err)
		}
		outcome := "added"
		if receipt.AlreadyPresent || receipt.Added == 0 {
			outcome = "already_present"
		}
		fmt.Fprintf(out, "link %s:%d>%d occurrence_of %s added=%d removed=%d revision=%d\n",
			link.database, link.from, link.to, outcome, receipt.Added, receipt.Removed, receipt.GraphRevision)
	}
	return nil
}
