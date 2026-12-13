package conversation

import (
	"github.com/jeffpierce/gormlin/internal/seam"
)

func queueReplayEpoch(q inboxQueueLine) seam.OpaqueID {
	if q.Replay == nil {
		return ""
	}
	return q.Replay.Epoch
}

func (f *TranscriptFiles) saveLegacyQueueMetadata(id, path string, sum *transcriptSummary, counts, positions, epochs map[string]int) {
	info, err := statTranscript(path)
	if err != nil || info.Size() != sum.Size || info.ModTime().UnixNano() != sum.ModTime {
		return
	}
	b := f.book()
	b.mu.Lock()
	if b.entries[id] != sum {
		b.mu.Unlock()
		return
	}
	updated := *sum
	updated.InboxQueueCounts = copyIntMap(sum.InboxQueueCounts)
	for id, count := range counts {
		updated.InboxQueueCounts[id] = count
	}
	updated.InboxQueuePositions = copyIntMap(positions)
	updated.InboxReplayEpochPositions = copyIntMap(epochs)
	b.entries[id] = &updated
	b.mu.Unlock()
}

func copyIntMap(values map[string]int) map[string]int {
	copy := make(map[string]int, len(values))
	for key, value := range values {
		copy[key] = value
	}
	return copy
}
