package conversation

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"

	"github.com/jeffpierce/gormlin/internal/seam"
)

// errChildRunNotKept says a child's transcript (live or archived) does not hold
// the operation a result points at. It is not a "conversation missing" error:
// the transcript is there, the run is not.
var errChildRunNotKept = errors.New("the child's transcript does not hold this run")

// childOperationMessages reads the committed user and assistant messages of one
// operation from a child's transcript through the normal transcript read path:
// the live transcript first, then the archived one. view is the live transcript
// files to read (the Store's, or a throwaway view of the same folder for a
// background pass that must not leave parsed transcripts in the Store's cache).
// user is the zero Message when the transcript holds the answer but not the
// input.
func childOperationMessages(ctx context.Context, view *TranscriptFiles, conversation, operation seam.OpaqueID) (user, assistant Message, err error) {
	if view == nil {
		return Message{}, Message{}, errors.New("conversation transcript files are not open")
	}
	read := func(f *TranscriptFiles) ([2]Message, error) {
		pair, err := f.operationMessages(ctx, string(conversation), string(operation))
		if err == nil && pair[1].MessageID == "" {
			err = fmt.Errorf("%w: no answer for operation %s in conversation %s", errChildRunNotKept, operation, conversation)
		}
		return pair, err
	}
	pair, err := read(view)
	pair, err = fromArchive(pair, err, func() (*TranscriptFiles, error) { return view, nil }, read)
	return pair[0], pair[1], err
}

// messageHoldsContent reports whether a transcript message holds exactly this
// content: the same canonical encoding, so what a reader gets from the
// transcript is what the job file used to carry.
func messageHoldsContent(m Message, content *seam.Content) bool {
	if content == nil {
		return false
	}
	held, err := decodeContent(m)
	if err != nil {
		return false
	}
	a, errA := json.Marshal(held)
	b, errB := json.Marshal(*content)
	return errA == nil && errB == nil && string(a) == string(b)
}

// detachedView is a read-only view of the same transcripts folder with its own
// parsed-transcript cache, for a pass that reads many conversations once: the
// Store's cache keeps every transcript it parses, so a pass over hundreds of
// finished children must not feed it. It registers no Discord routes.
func (f *TranscriptFiles) detachedView() *TranscriptFiles {
	return &TranscriptFiles{root: f.root, placementRoot: f.placementRoot, open: map[string]*transcriptFileState{}, quiet: true}
}
