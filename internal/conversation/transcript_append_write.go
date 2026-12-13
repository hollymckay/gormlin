package conversation

import (
	"errors"
	"log/slog"
	"os"
	"time"

	"github.com/jeffpierce/gormlin/internal/seam"
)

// The two OS calls an append makes after it opens the file. They are variables
// so a test can make exactly one of them fail.
var (
	transcriptFileWrite = func(file *os.File, body []byte) (int, error) { return file.Write(body) }
	transcriptFileSync  = func(file *os.File) error { return file.Sync() }
)

// transcriptSyncBackoff is how long the background Sync retry waits before each
// attempt; when the last one fails it stops and says so.
var transcriptSyncBackoff = []time.Duration{time.Second, 5 * time.Second, 30 * time.Second, 2 * time.Minute}

// writeTranscriptBytes appends body (whole JSONL lines) to the conversation's
// file. This process is the only writer of its transcripts, so it knows what it
// wrote:
//
//   - It returns an error only when the bytes are not in the file. The file is
//     cut back to the length it had before the write, so a failed write leaves
//     nothing behind and the caller leaves its state alone.
//   - When the write succeeded and only the Sync or the close failed, the bytes
//     are in the file. It returns nil, the caller records the lines in its
//     state like any other append, and the Sync is retried in the background
//     (syncTranscriptInBackground). Nothing reads the file back or re-parses it.
//
// at is where the bytes start in the file (-1 when the size could not be
// read). The caller holds the conversation's state lock.
func (f *TranscriptFiles) writeTranscriptBytes(conversationID, path, entry string, body []byte) (at int64, err error) {
	file, err := os.OpenFile(path, os.O_CREATE|os.O_APPEND|os.O_WRONLY, 0o600)
	if err != nil {
		return -1, err
	}
	before := int64(-1)
	if info, statErr := file.Stat(); statErr == nil {
		before = info.Size()
	}
	_, writeErr := transcriptFileWrite(file, body)
	var syncErr error
	if writeErr == nil {
		syncErr = transcriptFileSync(file)
	}
	closeErr := file.Close()
	if writeErr != nil {
		f.cutFailedWrite(conversationID, path, entry, before, writeErr)
		return -1, writeErr
	}
	if durable := errors.Join(syncErr, closeErr); durable != nil {
		f.syncTranscriptInBackground(conversationID, path, entry, durable)
	}
	return before, nil
}

// cutFailedWrite removes whatever a failed write left in the file, so the next
// append starts from the same bytes this process still holds in memory.
func (f *TranscriptFiles) cutFailedWrite(conversationID, path, entry string, before int64, cause error) {
	var cutErr error
	if before >= 0 {
		cutErr = os.Truncate(path, before)
	} else {
		cutErr = repairTornTranscriptTail(path)
	}
	slog.Default().Warn("conversation transcript write failed; the line is not in the file", "module", string(seam.ModuleConversation),
		"conversation_id", conversationID, "entry_id", entry, "cause", cause.Error(), "cut_error", transcriptErrText(cutErr),
		"effect", "the line was not recorded; the next append writes normally")
}

// syncTranscriptInBackground is called when the bytes are written and only the
// Sync or close failed. It logs one WARN for the conversation with the cause and
// retries the Sync off the request path. While a retry runs, further failures
// for the same conversation add no line.
func (f *TranscriptFiles) syncTranscriptInBackground(conversationID, path, entry string, cause error) {
	f.mapMu.Lock()
	if f.syncing == nil {
		f.syncing = map[string]bool{}
	}
	running := f.syncing[conversationID]
	f.syncing[conversationID] = true
	f.mapMu.Unlock()
	if running {
		return
	}
	slog.Default().Warn("conversation transcript sync failed after the write", "module", string(seam.ModuleConversation),
		"conversation_id", conversationID, "entry_id", entry, "cause", cause.Error(),
		"effect", "the line is in the file and in memory; nothing waits for the sync, it is retried in the background")
	go func() {
		defer func() {
			f.mapMu.Lock()
			delete(f.syncing, conversationID)
			f.mapMu.Unlock()
		}()
		for attempt, wait := range transcriptSyncBackoff {
			time.Sleep(wait)
			err := syncTranscript(path)
			if err == nil {
				slog.Default().Info("conversation transcript synced after retry", "module", string(seam.ModuleConversation),
					"conversation_id", conversationID, "attempts", attempt+1)
				return
			}
			if errors.Is(err, os.ErrNotExist) {
				slog.Default().Info("conversation transcript sync retry stopped; the file is no longer there", "module", string(seam.ModuleConversation),
					"conversation_id", conversationID, "attempts", attempt+1, "cause", err.Error())
				return
			}
			if attempt == len(transcriptSyncBackoff)-1 {
				slog.Default().Warn("conversation transcript sync retry gave up", "module", string(seam.ModuleConversation),
					"conversation_id", conversationID, "attempts", attempt+1, "cause", err.Error(),
					"effect", "the lines stay in the file and in memory; the next append syncs the file again")
			}
		}
	}()
}

func transcriptErrText(err error) string {
	if err == nil {
		return ""
	}
	return err.Error()
}
