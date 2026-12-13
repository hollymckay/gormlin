// store_transcript.go owns the Store's read side of the seam.MessageStore port: loading a conversation's
// transcript, current or historical (an archived conversation kept readable for retained exports). Moved out
// of store.go, which keeps the Store, its setters, the commit and the receipt.

package conversation

import (
	"context"

	"github.com/jeffpierce/gormlin/internal/seam"
)

// LoadTranscript maps the transcript messages onto
// seam.TranscriptEntry pairs: the user message of a generation is the entry's
// Input and the assistant message of the same generation is its Response.
//
// SEAM GAP, mirrored from internal/message.s own notes: messages carry no
// per-message retry generation, terminal outcome, or receipt reference. MessageGeneration is therefore reported
// as seam.FirstMessageGeneration, Outcome as OutcomeCompleted (only completed
// commits write messages), and ReceiptID stays empty.
func (s *Store) LoadTranscript(ctx context.Context, conversationID seam.OpaqueID) (seam.Transcript, error) {
	var t Transcript
	var err error
	if s.transcriptFiles != nil {
		t, err = loadTranscriptWithFiles(ctx, string(conversationID), s.transcriptFiles)
	} else {
		t, err = LoadTranscript(ctx, s.homes, string(conversationID))
	}
	if err != nil {
		return seam.Transcript{}, err
	}
	return transcriptToSeam(t)
}

// LoadOrdinaryDispatchTranscript skips native continuation evidence that
// the ordinary adapter will never consult.
func (s *Store) LoadOrdinaryDispatchTranscript(ctx context.Context, id seam.OpaqueID, floor int) (seam.Transcript, error) {
	return s.LoadTranscriptAfter(ctx, id, floor)
}

// LoadHistoricalTranscript is LoadTranscript that also reads an archived conversation, for retained exports
// (a Jobs run's transcript evidence) that must keep working after the operator archives the conversation.
//
// An archived transcript does not change, so the transcript read from it is
// kept for the next read of the same archived file (transcript_historical_cache.go);
// the caller must not change what it gets back. An active one is read once
// (transcript_read_once.go): an export reads each conversation once, so what
// it parses is not kept in the parse cache.
func (s *Store) LoadHistoricalTranscript(ctx context.Context, conversationID seam.OpaqueID) (seam.Transcript, error) {
	var key historicalKey
	archived := false
	if s.transcriptFiles != nil {
		if key, archived = archivedKeyOf(s.transcriptFiles, conversationID); archived {
			if kept, ok := cachedHistorical(conversationID, key); ok {
				return kept, nil
			}
		}
	}
	out, err := s.loadTranscriptOnce(ctx, conversationID, "historical_export")
	files := func() (*TranscriptFiles, error) { return settledFiles(s.transcriptFiles) }
	read, err := fromArchive(out, err, files, func(view *TranscriptFiles) (seam.Transcript, error) {
		t, lerr := loadTranscriptWithFiles(ctx, string(conversationID), view)
		if lerr != nil {
			return seam.Transcript{}, lerr
		}
		return transcriptToSeam(t)
	})
	if err == nil && archived {
		keepHistorical(conversationID, key, read)
	}
	return read, err
}
