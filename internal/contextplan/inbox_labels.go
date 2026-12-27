package contextplan

import (
	"github.com/jeffpierce/gormlin/internal/seam"
)

// labelInputs names the author above every input the operator did not write.
// An input that came as inbox items is written again from its items, with the
// lines seam.InboxContent wrote into the delivered input; host text without
// an item (a worker's brief, the turn after a compaction) gets the line its
// provenance gives it. The words themselves pass through unchanged, and the
// current turn reads as it will in the history.
func labelInputs(req seam.DispatchRequest) seam.DispatchRequest {
	label := func(content seam.Content, items []seam.InboxItem, by *seam.TranscriptProvenance) seam.Content {
		if len(items) > 0 {
			return seam.InboxContent(items)
		}
		if line := seam.HostInputLabel(by); line != "" {
			return seam.Content{Blocks: append(seam.TextContent(line).Blocks, content.Blocks...)}
		}
		return content
	}
	sequence := func(working *seam.WorkingTurnSequence, items []seam.InboxItem, by *seam.TranscriptProvenance) *seam.WorkingTurnSequence {
		if working == nil {
			return nil
		}
		out := *working
		out.Turns = append([]seam.WorkingTurn(nil), out.Turns...)
		for i := range out.Turns {
			if out.Turns[i].Sequence == 0 {
				out.Turns[i].Content = label(out.Turns[i].Content, items, by)
			}
		}
		return &out
	}

	if req.Purpose == "" { // a summary or sampling request has an input of its own
		by := seam.ProvenanceOf(req.Command.Origin)
		req.Command.Input = label(req.Command.Input, req.Command.InboxBatch, by)
		req.WorkingTurns = sequence(req.WorkingTurns, req.Command.InboxBatch, by)
	}
	req.History.Entries = append([]seam.TranscriptEntry(nil), req.History.Entries...)
	for i := range req.History.Entries {
		entry := &req.History.Entries[i]
		if entry.WorkingTurns == nil {
			entry.Input = label(entry.Input, entry.InboxItems, entry.Provenance)
		}
		entry.WorkingTurns = sequence(entry.WorkingTurns, entry.InboxItems, entry.Provenance)
	}
	return req
}
