package conversation

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"os"
	"sync"
	"time"

	"github.com/jeffpierce/gormlin/internal/homes"
	"github.com/jeffpierce/gormlin/internal/seam"
)

const contextCheckpointFile = "context/checkpoints.jsonl"

// checkpointAppend orders appends to context/checkpoints.jsonl in this process.
var checkpointAppend sync.Mutex

type checkpointHeader struct {
	ID                seam.OpaqueID `json:"id"`
	ConversationID    seam.OpaqueID `json:"conversation_id"`
	CoveredGeneration int           `json:"covered_generation"`
	CreatedAt         time.Time     `json:"created_at"`
}

func loadContextCheckpoints(l *homes.Homes, log *slog.Logger) {
	if l != nil && l.Files != nil {
		log.Info("conversation: context checkpoint history available on demand", "module", "conversation", "receipt", true,
			"selection", "newest_first")
	}
}

// appendCheckpoint writes one checkpoint record at the end of the file.
func appendCheckpoint(l *homes.Homes, checkpoint seam.ContextCheckpoint) error {
	if l == nil || l.Files == nil {
		return errors.New("conversation: context checkpoint storage is unavailable")
	}
	checkpointAppend.Lock()
	defer checkpointAppend.Unlock()
	return l.Files.AppendJSONL(contextCheckpointFile, checkpoint)
}

// scanCheckpointHistory reads the checkpoint records newest first, in 1 MiB
// chunks from the end of the file, until visit returns false. A record that
// cannot be read is logged and passed over.
func scanCheckpointHistory(ctx context.Context, l *homes.Homes, log *slog.Logger, operation, target string,
	visit func(checkpointHeader, []byte) bool) error {
	if l == nil || l.Files == nil {
		return errors.New("conversation: context checkpoint storage is unavailable")
	}
	if log == nil {
		log = slog.Default()
	}
	path, err := l.Files.Path(contextCheckpointFile)
	if err != nil {
		return err
	}
	file, err := os.Open(path)
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	if err != nil {
		return err
	}
	defer file.Close()
	info, err := file.Stat()
	if err != nil {
		return err
	}
	started, read, lines := time.Now(), int64(0), 0
	defer func() {
		log.Debug("conversation: context checkpoint history read", "module", "conversation", "operation", operation,
			"target_id", target, "bytes_read", read, "records", lines, "elapsed_ms", time.Since(started).Milliseconds())
	}()
	const chunk = 1 << 20
	cursor := info.Size()
	var carry []byte
	for cursor > 0 {
		if err := ctx.Err(); err != nil {
			return err
		}
		start := cursor - chunk
		if start < 0 {
			start = 0
		}
		buf := make([]byte, cursor-start)
		if _, err := file.ReadAt(buf, start); err != nil && !errors.Is(err, io.EOF) {
			return err
		}
		read += int64(len(buf))
		data := append(buf, carry...)
		end := len(data)
		for {
			i := bytes.LastIndexByte(data[:end], '\n')
			if i < 0 {
				break
			}
			raw := bytes.TrimSpace(data[i+1 : end])
			end = i
			if len(raw) == 0 {
				continue
			}
			lines++
			var header checkpointHeader
			if json.Unmarshal(raw, &header) != nil || header.ConversationID == "" {
				log.Warn("conversation: context checkpoint record could not be read; it is skipped", "module", "conversation", "bytes", len(raw))
				continue
			}
			if !visit(header, raw) {
				return nil
			}
		}
		carry = append([]byte(nil), data[:end]...)
		cursor = start
	}
	if raw := bytes.TrimSpace(carry); len(raw) > 0 {
		var header checkpointHeader
		if json.Unmarshal(raw, &header) == nil && header.ConversationID != "" {
			visit(header, raw)
		}
	}
	return nil
}
