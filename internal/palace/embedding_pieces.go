package palace

// embedding_pieces.go — how a memory becomes embedding inputs.
//
// A memory whose input (subject, newline, content; content alone when the
// subject is empty) is at most seam.PalaceEmbeddingPieceBytes is ONE piece,
// and its input is byte for byte the "subject+content-v2" input every stored
// vector was made from, so no stored vector of such a memory goes stale.
//
// A larger memory is several pieces. Each piece's input is the subject cut to
// embeddingSubjectBytes, a newline, and one slice of the content of at most
// embeddingContentPieceBytes, so every input is at most
// 512 + 1 + 3583 = 4096 bytes. Consecutive slices overlap by
// embeddingPieceOverlap bytes, so a passage cut at one piece's end is whole in
// the next. A slice ends at the last blank line, else newline, else sentence
// end (". ", "! ", "? "), else space, in the second half of its window; with
// none of those it ends at the last UTF-8 character boundary. The rule reads
// only bytes, never what they mean.
//
// The pieces are a pure function of the subject and content: the same record
// always gives the same pieces, so a piece's byte range in the content is
// recomputed from the record (embeddingPieceRanges) rather than stored.
//
// Bounds: a slice ends at least half a window past its start, and the next
// starts embeddingPieceOverlap before that end, so each piece advances at
// least 3583/2 - 358 = 1433 bytes. A memory of seam.PalaceMemoryMaxContentBytes
// (8 MiB) is therefore at most 5,855 pieces.

import (
	"strings"
	"unicode/utf8"

	"github.com/jeffpierce/gormlin/internal/seam"
)

const (
	embeddingSubjectBytes      = 512
	embeddingContentPieceBytes = seam.PalaceEmbeddingPieceBytes - embeddingSubjectBytes - 1 // 3583: the newline is the 1
	embeddingPieceOverlap      = embeddingContentPieceBytes / 10                            // 358
)

// embeddingInputBytes is the total size of the memory's piece inputs
// (embeddingPieceInputs), without building them.
func embeddingInputBytes(subject, content string) int {
	if embeddingFitsOnePiece(subject, content) {
		if subject == "" {
			return len(content)
		}
		return len(subject) + 1 + len(content)
	}
	prefix, total := len(embeddingSubjectPrefix(subject)), 0
	for _, r := range embeddingPieceRanges(subject, content) {
		total += prefix + r[1] - r[0]
	}
	return total
}

// embeddingFitsOnePiece reports whether the memory's whole input is one piece.
func embeddingFitsOnePiece(subject, content string) bool {
	n := len(content)
	if subject != "" {
		n += len(subject) + 1
	}
	return n <= seam.PalaceEmbeddingPieceBytes
}

// embeddingPieceCount is len(embeddingPieceRanges(subject, content)), without
// building the list for a memory that is one piece.
func embeddingPieceCount(subject, content string) int {
	if embeddingFitsOnePiece(subject, content) {
		return 1
	}
	return len(embeddingPieceRanges(subject, content))
}

// embeddingPieceRanges returns each piece's byte range [start, end) in content.
// A one-piece memory's range is the whole content.
func embeddingPieceRanges(subject, content string) [][2]int {
	if embeddingFitsOnePiece(subject, content) {
		return [][2]int{{0, len(content)}}
	}
	var out [][2]int
	for start := 0; ; {
		end := start + embeddingContentPieceBytes
		if end >= len(content) {
			return append(out, [2]int{start, len(content)})
		}
		cut := embeddingPieceCut(content, start, end)
		out = append(out, [2]int{start, cut})
		next := cut - embeddingPieceOverlap
		for next < cut && !utf8.RuneStart(content[next]) {
			next++
		}
		start = next
	}
}

// embeddingPieceCut is where a slice that starts at start and may run to end
// (end < len(content)) ends: just after the last break found in the second
// half of the window, else at the last character boundary at or before end.
func embeddingPieceCut(content string, start, end int) int {
	low := start + embeddingContentPieceBytes/2
	window := content[low:end]
	for _, brk := range []string{"\n\n", "\n", ". ", "! ", "? ", " "} {
		if i := strings.LastIndex(window, brk); i >= 0 {
			return low + i + len(brk)
		}
	}
	for end > low && !utf8.RuneStart(content[end]) {
		end--
	}
	return end
}

// embeddingPieceInputs returns the input of every piece, in order.
func embeddingPieceInputs(subject, content string) []string {
	if embeddingFitsOnePiece(subject, content) {
		if subject == "" {
			return []string{content}
		}
		return []string{subject + "\n" + content}
	}
	prefix := embeddingSubjectPrefix(subject)
	ranges := embeddingPieceRanges(subject, content)
	inputs := make([]string, len(ranges))
	for i, r := range ranges {
		inputs[i] = prefix + content[r[0]:r[1]]
	}
	return inputs
}

// embeddingSubjectPrefix is a several-piece memory's subject cut to
// embeddingSubjectBytes at a character boundary, and a newline; empty for an
// empty subject.
func embeddingSubjectPrefix(subject string) string {
	if subject == "" {
		return ""
	}
	if len(subject) > embeddingSubjectBytes {
		end := embeddingSubjectBytes
		for end > 0 && !utf8.RuneStart(subject[end]) {
			end--
		}
		subject = subject[:end]
	}
	return subject + "\n"
}

// memoryVectorMissing reports a memory without a vector for every piece: no
// Vector, or another number of PieceVectors than it has pieces (a whole-input
// vector stored before the memory was split is one such).
func memoryVectorMissing(memory Memory) bool {
	if len(memory.Vector) == 0 {
		return true
	}
	if len(memory.PieceVectors) == 0 && embeddingFitsOnePiece(memory.Subject, memory.Content) {
		return false
	}
	return len(memory.PieceVectors) != embeddingPieceCount(memory.Subject, memory.Content)-1
}

// memoryVectorsComplete reports whether memory holds a usable vector for every
// piece: Vector is the first piece's, PieceVectors the rest, all valid and of
// one size. A memory with only some of them (or a whole-input vector made
// before it was split) is not indexed: every count, search and index run
// treats it as missing.
func memoryVectorsComplete(memory Memory) bool {
	if !validEmbeddingVector(memory.Vector) || memoryVectorMissing(memory) {
		return false
	}
	for _, v := range memory.PieceVectors {
		if len(v) != len(memory.Vector) || !validEmbeddingVector(v) {
			return false
		}
	}
	return true
}

// memoryPieceRange is piece i's byte range in memory's content, or nil for a
// memory that is one piece (its whole content).
func memoryPieceRange(memory Memory, i int) *seam.PalaceTextRange {
	if len(memory.PieceVectors) == 0 {
		return nil
	}
	ranges := embeddingPieceRanges(memory.Subject, memory.Content)
	if i < 0 || i >= len(ranges) {
		return nil
	}
	return &seam.PalaceTextRange{Start: ranges[i][0], End: ranges[i][1]}
}
