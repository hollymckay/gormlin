package conversation

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/jeffpierce/gormlin/internal/seam"
)

const transcriptFileVersion = 1

// TranscriptFileRef is an address of one append-only JSONL file.
// Content is never copied into this reference.
type TranscriptFileRef struct {
	TranscriptID string `json:"transcript_id"`
	EntryID      string `json:"entry_id"`
}

// TranscriptFileMessage mirrors the persisted transcript fields that Message
// owns, including host metadata that Message intentionally excludes from
// default JSON serialization. Content remains canonical seam.Content JSON.
type TranscriptFileMessage struct {
	MessageID            string                         `json:"message_id"`
	ConversationID       string                         `json:"conversation_id"`
	Generation           int64                          `json:"conversation_generation"`
	Role                 string                         `json:"role"`
	OperationID          string                         `json:"operation_id,omitempty"`
	Outcome              seam.Outcome                   `json:"outcome,omitempty"`
	CreatedAt            time.Time                      `json:"created_at"`
	Content              json.RawMessage                `json:"content"`
	InboxItems           []seam.InboxItem               `json:"inbox_items,omitempty"`
	AcceptedAt           *time.Time                     `json:"accepted_at,omitempty"`
	WorkingTurns         *seam.WorkingTurnSequence      `json:"working_turns,omitempty"`
	Provenance           *seam.TranscriptProvenance     `json:"provenance,omitempty"`
	AgentDefinition      *seam.AcceptedAgentDefinition  `json:"agent_definition,omitempty"`
	FinalAssistantReport *seam.AssistantReportReference `json:"final_assistant_report,omitempty"`
	SentKeyframe         *string                        `json:"sent_keyframe,omitempty"`
	HostPromptAppends    []seam.HostPromptAppend        `json:"host_prompt_appends,omitempty"`
}

type transcriptFileLine struct {
	Version                int                     `json:"version"`
	EntryID                string                  `json:"entry_id"`
	Kind                   string                  `json:"kind"`
	ConversationID         string                  `json:"conversation_id"`
	TranscriptID           string                  `json:"transcript_id"`
	ConversationGeneration int64                   `json:"conversation_generation"`
	OperationID            string                  `json:"operation_id,omitempty"`
	Role                   string                  `json:"role,omitempty"`
	At                     time.Time               `json:"at"`
	Message                *TranscriptFileMessage  `json:"message,omitempty"`
	Result                 json.RawMessage         `json:"result,omitempty"`
	SentKeyframe           *string                 `json:"sent_keyframe,omitempty"`
	HostPromptAppends      []seam.HostPromptAppend `json:"host_prompt_appends,omitempty"`
	// Accepted is the accepted-operation payload (operator input, inbox items,
	// provenance) of an "admission" line, written when the turn is admitted.
	// It is the only durable copy of the input of a turn that commits no user
	// message; a committed turn also keeps its input on its message line.
	Accepted json.RawMessage `json:"accepted,omitempty"`
	// OperatorGrant is private host evidence, never an accepted frame field.
	OperatorGrant *seam.OperatorGrantSnapshot `json:"operator_grant,omitempty"`
	// WorkReplay is present only on new trusted work admission lines.
	WorkReplay *workReplayPayload `json:"work_replay,omitempty"`
	// Origin is the admitted command's origin on an "admission" line (its
	// process-local endpoint is not written), so a turn restored after a
	// restart keeps the origin it was sent from.
	Origin *seam.AcceptedOrigin `json:"origin,omitempty"`
	Fact   string               `json:"fact,omitempty"`
	Value  json.RawMessage      `json:"value,omitempty"`
	// offset is where the line starts in its file, when the reader knew it.
	// History pages name their older cursor by it (transcript_history_chunk.go).
	offset int64
}

// transcriptFileState is one transcript as parsed. Lines are only appended
// to it; a transcript read again from disk gets a new state. What is derived
// from its lines is kept on it at the line count it was derived at: the
// committed projection (transcript_committed_fold.go), the conversation
// list facts (transcript_catalog_facts.go) and the summary fold
// (transcript_summary_fold.go).
type transcriptFileState struct {
	byID                     map[string]transcriptFileLine
	ordered                  []transcriptFileLine
	committed                *committedFold
	catalog                  *catalogFactsMemo
	summary                  *summaryFold
	loadedInboxIdentities    map[seam.OpaqueID]struct{}
	loadedInboxIdentityError error
	// tailUncertain: the file may hold bytes this state does not, a torn final
	// line its parse skipped or a write that failed after it. A reader that must
	// prove absence (strictInboxClaimHistory) reads the file strictly instead.
	tailUncertain bool
	// carryFloor is set on a read window whose context floor was written
	// before floors carried the sticky facts; carryBefore is the offset of its
	// oldest line (transcript_sticky_facts.go).
	carryFloor, carryBefore int64
}

// TranscriptFiles implements the earlier implementation's append-only JSONL generation model
// for a conversation's canonical bodies. ConversationID is the stable logical
// and physical identity here because this domain has no transcript rotation;
// head generation remains an entry coordinate, never a physical file ID.
type TranscriptFiles struct {
	root          string
	placementRoot string // archive views share their active home's placement counter
	// locks are the per-conversation commit and state locks
	// (transcript_conv_locks.go); there is no store-wide transcript lock.
	locks convLocks
	// mapMu guards open, cache and syncing and nothing else. It is held for map
	// operations only, never across I/O or a conversation lock; use the
	// accessors in transcript_conv_locks.go.
	mapMu sync.Mutex
	// open is the parse cache: transcripts parsed in this process, bounded by
	// transcript bytes (transcript_parse_cache.go). A cached state is exactly
	// its file's lines, so a dropped one is parsed again when next asked for.
	// Being cached says nothing about a conversation being in use; that is
	// liveTranscriptPins (transcript_live_pins.go).
	open    map[string]*transcriptFileState
	cache   parseCache
	syncing map[string]bool // a background Sync retry is running for this conversation (transcript_sync_retry.go)
	// quiet marks the read-only view of transcripts/archive/: loading it
	// registers no Discord routes.
	quiet bool
	// boot collects the restart passes' timings for the one boot receipt.
	boot       bootPassTimes
	sharedBoot *bootPassTimes // archive views report into their active view's receipt
	// loads counts transcripts this view parsed into open.
	loads atomic.Int64
}

func (f *TranscriptFiles) bootState() *bootPassTimes {
	if f.sharedBoot != nil {
		return f.sharedBoot
	}
	return &f.boot
}

// NewTranscriptFiles binds the transcript authority to an explicit absolute
// root selected by the profile owner.
func NewTranscriptFiles(root string) (*TranscriptFiles, error) {
	if !filepath.IsAbs(root) {
		return nil, errors.New("conversation transcript root must be an absolute path")
	}
	clean := filepath.Clean(root)
	if err := os.MkdirAll(clean, 0o700); err != nil {
		return nil, fmt.Errorf("create conversation transcript root: %w", err)
	}
	return &TranscriptFiles{root: clean, open: make(map[string]*transcriptFileState)}, nil
}

// TranscriptID follows the earlier gen:<hex identity> convention. The file
// name uses the same bytes without a colon for Windows path compatibility.
func TranscriptID(conversationID string) (string, error) {
	if strings.TrimSpace(conversationID) == "" {
		return "", errors.New("conversation transcript identity is empty")
	}
	return "gen:" + hex.EncodeToString([]byte(conversationID)), nil
}

func (f *TranscriptFiles) path(conversationID string) (string, string, error) {
	id, err := TranscriptID(conversationID)
	if err != nil {
		return "", "", err
	}
	dir := f.root
	if isArchiveRoot(dir) { // an archive view: the transcript is in its month folder (transcript_archive_months.go)
		dir = archiveDirOf(dir, conversationID)
	}
	return filepath.Join(dir, transcriptFileName(conversationID)), id, nil
}

// transcriptFileName is the name of a conversation's transcript file in either home.
func transcriptFileName(conversationID string) string {
	return "gen-" + hex.EncodeToString([]byte(conversationID)) + ".jsonl"
}

func messageEntryID(conversationID string, generation int64, role string) string {
	return digestID(conversationID + "\x00message\x00" + fmt.Sprint(generation) + "\x00" + role)
}

func resultEntryID(conversationID, operationID string, generation int64) string {
	return digestID(conversationID + "\x00result\x00" + operationID + "\x00" + fmt.Sprint(generation))
}

func digestID(value string) string {
	digest := sha256.Sum256([]byte(value))
	return hex.EncodeToString(digest[:])
}

// state is the read window of one conversation (transcript_window.go): its
// head lines and its lines back to the context floor. The caller holds that
// conversation's state lock, which is what makes a cold read single-flight:
// a second request for the same conversation waits for the first, and no other
// conversation waits for either.
func (f *TranscriptFiles) state(conversationID string) (*transcriptFileState, string, string, error) {
	state, path, transcriptID, _, err := f.stateParsed(conversationID)
	return state, path, transcriptID, err
}

// stateParsed is state that also says whether this call parsed the file
// because the cache did not hold it.
//
// A conversation the cache dropped (transcript_parse_cache.go) gets back
// what its first parse in this process derived: the inbox identities retained
// from earlier hosts, and no second registration of its Discord facts, so a
// dropped and re-read transcript answers exactly as the kept one did.
func (f *TranscriptFiles) stateParsed(conversationID string) (*transcriptFileState, string, string, bool, error) {
	path, transcriptID, err := f.path(conversationID)
	if err != nil {
		return nil, "", "", false, err
	}
	if state := f.openState(conversationID); state != nil {
		return state, path, transcriptID, false, nil
	}
	parseStarted := time.Now()
	state, bytes, err := f.readTranscriptWindow(context.Background(), path, conversationID, transcriptID)
	f.loads.Add(1)
	if err != nil {
		return nil, "", "", false, err
	}
	if state.carryFloor > 0 && !f.quiet {
		if carryErr := f.carryOlderStickyFactsHeld(conversationID, path, state, state.carryFloor, state.carryBefore); carryErr != nil {
			slog.Default().Warn("conversation sticky facts could not be carried past the context floor", "module", string(seam.ModuleConversation),
				"conversation_id", conversationID, "covered_generation", state.carryFloor, "cause", carryErr.Error(),
				"effect", "facts written before the floor (title, model choice) read as unset until the next open tries again")
		}
		state.carryFloor, state.carryBefore = 0, 0
	}
	memo, reread := f.takeEvicted(conversationID)
	cacheOutcome := parseKept
	if reread {
		cacheOutcome = parseKeptAgain
		state.loadedInboxIdentities, state.loadedInboxIdentityError = memo.inboxIDs, memo.inboxErr
	} else {
		indexLoadedInboxIdentities(state)
	}
	noteWindowLines(f, conversationID, state)
	f.logParsed(conversationID, bytes, state, time.Since(parseStarted), cacheOutcome)
	f.putOpen(conversationID, state, bytes)
	if !f.quiet && !reread {
		noteDiscordDeliveredLines(conversationID, state)
	}
	return state, path, transcriptID, true, nil
}
