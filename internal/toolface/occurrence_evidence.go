package toolface

// occurrence_evidence.go — the occurrence check's decision rules and small
// helpers, split out of occurrence_on_save.go at the 300-line file boundary so
// the service and the evidence rules can be read apart.
//
// The approved baseline (the project lead's ruling, 2026-12-09 17:30 PT) links
// a new memory `occurrence_of` an existing one only when the keyword arm and
// the meaning arm AGREE on the same memory; otherwise the save receipt lists
// "possibly an occurrence of X". These thresholds are that baseline.

import (
	"context"
	"errors"
	"fmt"
	"unicode/utf8"

	"github.com/jeffpierce/gormlin/internal/seam"
)

const (
	occurrenceRelation = "occurrence_of"
	// occurrenceQueryContentBytes bounds how much of the new memory's body the
	// recall query carries; the subject leads it.
	occurrenceQueryContentBytes = 600
	occurrenceRecallLimit       = 6
	occurrenceDenseLink         = 0.68
	occurrenceDenseSuggest      = 0.60
	occurrenceSuggestionLimit   = 3
	occurrenceGraphEdgeLimit    = 25
)

// The four outcomes, as they appear in seam.PalaceOccurrenceOutcome.Outcome.
const (
	occurrenceLinked      = "linked"
	occurrenceSuggested   = "suggested"
	occurrenceNone        = "none"
	occurrenceUnavailable = "unavailable"
)

// occurrenceExcludedTypes are memory types that never earn an automatic
// occurrence_of edge: operational records whose repetition says nothing about
// a lesson or a fact recurring.
var occurrenceExcludedTypes = map[string]bool{
	"handoff": true, "session-summary": true, "session": true, "report": true,
	"log": true, "cursor": true, "checkpoint": true, "receipt": true,
	"measurement": true, "archive": true,
}

func occurrenceQuery(memory seam.PalaceMemory) string {
	content := memory.Content
	if len(content) > occurrenceQueryContentBytes {
		cut := occurrenceQueryContentBytes
		for cut > 0 && !utf8.RuneStart(content[cut]) {
			cut--
		}
		content = content[:cut]
	}
	return memory.Subject + "\n" + content
}

func occurrenceEvidence(item seam.PalaceRecallItem) (dense float64, lexical bool) {
	if item.Evidence == nil {
		return 0, false
	}
	return item.Evidence.DenseRawCosine, len(item.Evidence.BM25FMatchedFields) > 0
}

func occurrenceHasArm(item seam.PalaceRecallItem) bool {
	dense, lexical := occurrenceEvidence(item)
	return lexical || dense >= occurrenceDenseSuggest
}

// occurrenceAgrees is the approved baseline: the keyword arm and the meaning
// arm agree on the same memory, it is the same kind of memory as the new one,
// and that kind is one where a repetition means something.
func occurrenceAgrees(item seam.PalaceRecallItem, newType string) bool {
	dense, lexical := occurrenceEvidence(item)
	if !lexical || dense < occurrenceDenseLink {
		return false
	}
	if newType == "" || item.Memory.MemoryType != newType {
		return false
	}
	return !occurrenceExcludedTypes[newType]
}

func occurrenceCandidate(item seam.PalaceRecallItem) seam.PalaceOccurrenceCandidate {
	dense, lexical := occurrenceEvidence(item)
	return seam.PalaceOccurrenceCandidate{
		MemoryID: item.Memory.ID, Subject: item.Memory.Subject, MemoryType: item.Memory.MemoryType,
		Lexical: lexical, DenseCosine: dense,
	}
}

// occurrenceCommandID is deterministic per (database, new, target), so a replay
// of the same save finds the edge already present instead of writing a second
// one. A database name is at most 64 bytes on the tool face, which keeps this
// inside the store's 128-byte command id bound.
func occurrenceCommandID(database string, source, target int64) string {
	return fmt.Sprintf("occurrence-on-save-%s-%d-%d", database, source, target)
}

// occurrenceCause names the short typed reason a check could not run, never its
// message: a refusal message can carry caller content.
func occurrenceCause(err error) string {
	var typed seam.TypedError
	if errors.As(err, &typed) {
		if typed.UnderlyingCause.Type != "" {
			return typed.UnderlyingCause.Type
		}
		if typed.Code != "" {
			return string(typed.Code)
		}
	}
	var typedPtr *seam.TypedError
	if errors.As(err, &typedPtr) && typedPtr != nil {
		if typedPtr.UnderlyingCause.Type != "" {
			return typedPtr.UnderlyingCause.Type
		}
		if typedPtr.Code != "" {
			return string(typedPtr.Code)
		}
	}
	if errors.Is(err, context.Canceled) {
		return "cancelled"
	}
	if errors.Is(err, context.DeadlineExceeded) {
		return "deadline_exceeded"
	}
	return "error"
}
