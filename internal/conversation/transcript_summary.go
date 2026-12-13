package conversation

import (
	"encoding/json"
	"errors"
	"os"

	"github.com/jeffpierce/gormlin/internal/seam"
)

// A transcript summary is a small saved file per transcript, in the
// summaries/ folder beside the transcripts, holding what the conversation list
// and the start passes need to know about that transcript, so neither has to
// parse it. It is a cache and never an authority: it names the size and
// modification time of the transcript it was made from, and one whose
// transcript has another size or time, or that is missing or cannot be read,
// is made again from the transcript (transcript_summary_book.go). This
// process rewrites it after every line it appends.
//
// One file per transcript, not one index for the folder: an append rewrites
// only its own conversation's few hundred bytes, a damaged file costs one
// transcript one parse, and an archived transcript takes its summary along.
const (
	transcriptSummaryVersion = 2
	summaryFolder            = "summaries"
)

type transcriptSummary struct {
	Version int   `json:"version"`
	Size    int64 `json:"size"`
	ModTime int64 `json:"mod_time_ns"`
	Lines   int   `json:"lines"`
	// Unreadable is the cause when the transcript itself cannot be parsed;
	// every reader reports that cause as it did when it parsed the file.
	Unreadable string `json:"unreadable,omitempty"`

	// Facts are the conversation list's facts; FactsErr why there are none.
	Facts    *conversationFacts `json:"facts,omitempty"`
	FactsErr *summaryFactsError `json:"facts_error,omitempty"`
	// Root, Meta and Choice say the transcript states that fact (as ReadFact
	// would find and decode it); Head is its committed head. A rollover
	// successor stating all of them needs no setup step at start.
	Root   bool  `json:"root,omitempty"`
	Meta   bool  `json:"meta,omitempty"`
	Choice bool  `json:"choice,omitempty"`
	Head   *Head `json:"head,omitempty"`
	// Owner is the standing agent the root fact names, present when Root is.
	// It was added without a new summary version, which would have made every
	// boot rebuild every summary: a summary saved before it has no Owner, and
	// a reader that needs it parses the transcript instead and saves a
	// summary that has it (coordinate_read.go).
	Owner *string `json:"owner,omitempty"`

	// OpenAdmissions are operations admitted with no result line.
	OpenAdmissions []string `json:"open_admissions,omitempty"`
	// OpenHolds are policy holds opened and not settled; HoldsUnread is why
	// the hold facts do not fold.
	OpenHolds   []string `json:"open_holds,omitempty"`
	HoldsUnread string   `json:"holds_unread,omitempty"`
	// WaitingInbox are queued messages with no settlement; InboxUnread is why
	// the queue cannot be read.
	WaitingInbox []string `json:"waiting_inbox,omitempty"`
	InboxUnread  string   `json:"inbox_unread,omitempty"`
	// InboxQueueCounts lets restore stop after reaching each waiting item's
	// oldest queue line, where its first-arrival order and earlier evidence are known.
	InboxQueueCounts map[string]int `json:"inbox_queue_counts,omitempty"`
	// InboxQueuePositions and InboxReplayEpochPositions preserve the old
	// queue-order semantics when restore reads only still-waiting items.
	InboxQueuePositions       map[string]int `json:"inbox_queue_positions"`
	InboxReplayEpochPositions map[string]int `json:"inbox_replay_epoch_positions"`
	// Rollovers are the values of every rollover fact line, in order: the
	// links this transcript records as a successor.
	Rollovers []json.RawMessage `json:"rollovers,omitempty"`
	// DiscordFacts counts Discord fact lines; Wake is the last wake sequence
	// fact's value.
	DiscordFacts int             `json:"discord_facts,omitempty"`
	Wake         json.RawMessage `json:"wake,omitempty"`
}

// summaryFactsError is why a transcript states no conversation (Missing names
// the catalog reason) or why its facts could not be derived.
type summaryFactsError struct {
	Missing string `json:"missing,omitempty"`
	Message string `json:"message"`
}

func factsErrorOf(err error) *summaryFactsError {
	if err == nil {
		return nil
	}
	var typed seam.TypedError
	if errors.As(err, &typed) && typed.Code == seam.CodeConversationMissing {
		return &summaryFactsError{Missing: typed.UnderlyingCause.Type, Message: typed.Message}
	}
	return &summaryFactsError{Message: err.Error()}
}

func (e *summaryFactsError) err() error {
	switch {
	case e == nil:
		return nil
	case e.Missing != "":
		return catalogError(seam.CodeConversationMissing, e.Missing, e.Message)
	default:
		return errors.New(e.Message)
	}
}

// listFacts is the conversation's list facts or the reason it has none.
func (s *transcriptSummary) listFacts() (conversationFacts, error) {
	if s.Unreadable != "" {
		return conversationFacts{}, errors.New(s.Unreadable)
	}
	if s.Facts == nil {
		if err := s.FactsErr.err(); err != nil {
			return conversationFacts{}, err
		}
		return conversationFacts{}, errors.New("transcript summary holds no facts")
	}
	return copyConversationFacts(*s.Facts), s.FactsErr.err()
}

// describes reports whether the summary was made from the transcript as it is.
func (s *transcriptSummary) describes(info os.FileInfo) bool {
	return s != nil && info != nil && s.Version == transcriptSummaryVersion && s.Size == info.Size() &&
		s.ModTime == info.ModTime().UnixNano()
}
