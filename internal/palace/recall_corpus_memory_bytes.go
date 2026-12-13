package palace

// recall_corpus_memory_bytes.go - Gormlin-native. The heap a retained corpus's
// pool keeps alive through its Memory values.
//
// The pool is the only owner of that heap once the recall's View is released:
// acquireViewLocked decodes a private snapshot per View, and nothing else holds
// it after Release. Measured on the 12:46 snapshot (w2fix review D2), dropping
// six retained corpora freed 59.0 MB while a count without the pool's text and
// vectors said 48.5 MB; this file is what that count left out.

import (
	"unsafe"

	"github.com/jeffpierce/gormlin/internal/seam"
)

// memoryHeapBytes splits what one pooled Memory keeps alive outside the pool
// map's own slots: text is Subject and Content, vectors is Vector, and other
// is every remaining string, list and pointed-to value.
func memoryHeapBytes(m Memory) (text, vectors, other int64) {
	text = goNoscanBytes(int64(len(m.Subject))) + goNoscanBytes(int64(len(m.Content)))
	vectors = goNoscanBytes(int64(cap(m.Vector)) * 4)
	if m.PieceVectors != nil {
		vectors += goAllocBytes(int64(cap(m.PieceVectors)) * goSliceHeader)
		for _, v := range m.PieceVectors {
			vectors += goNoscanBytes(int64(cap(v)) * 4)
		}
	}
	for _, s := range [...]string{m.InstanceID, m.MemoryType, m.SourceType, m.SourceContext, m.SourceSessionID,
		m.EmbedModel, m.EmbedModelVersion, m.EmbedModelDigest} {
		other += goNoscanBytes(int64(len(s)))
	}
	for _, list := range [...][]string{m.Project, m.Keywords, m.Tags, m.AllowedInstances} {
		other += goAllocBytes(int64(cap(list)) * goStringHeader)
		for _, s := range list {
			other += goNoscanBytes(int64(len(s)))
		}
	}
	if m.ExpiresAt != nil {
		other += goAllocBytes(int64(unsafe.Sizeof(*m.ExpiresAt)))
	}
	for _, stamp := range [...]*seam.WriterStamp{m.CreatedBy, m.UpdatedBy} {
		if stamp == nil {
			continue
		}
		other += goAllocBytes(int64(unsafe.Sizeof(*stamp)))
		for _, s := range [...]string{stamp.Kind, stamp.Principal, stamp.FaceRole, stamp.Provenance, stamp.Refusal,
			stamp.OperationID, stamp.UsageAttemptID, stamp.Model, stamp.Route} {
			other += goNoscanBytes(int64(len(s)))
		}
	}
	return text, vectors, other
}

// goNoscanBytes is one pointer-free allocation (string bytes, a float32
// backing array): under 16 bytes Go's tiny allocator packs several into one
// block, so those cost about their length; larger ones take a size class.
func goNoscanBytes(n int64) int64 {
	if n < 16 {
		return n
	}
	return goAllocBytes(n)
}
