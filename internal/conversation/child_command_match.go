package conversation

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"reflect"
	"strconv"

	"github.com/jeffpierce/gormlin/internal/seam"
)

// childInputKept marks a child assignment whose brief (the command's input)
// was replaced by a short stub once the child had run: the brief is the input
// of Operation (the child's first executed operation) in the child's own transcript, and the job keeps its
// size and digest. Nothing needs the brief after that: the first dispatch of
// an origin is the only one that sends it, and a finished child is never
// dispatched again.
type childInputKept struct {
	ConversationID seam.OpaqueID `json:"conversation_id"`
	OperationID    seam.OpaqueID `json:"operation_id"`
	Bytes          int           `json:"bytes"`
	SHA256         string        `json:"sha256"`
}

// childInputDigest is the digest a slimmed assignment keeps of its brief: the
// canonical encoding of the command's input.
func childInputDigest(input seam.Content) (digest string, size int) {
	raw, err := json.Marshal(input)
	if err != nil {
		return "", 0
	}
	sum := sha256.Sum256(raw)
	return hex.EncodeToString(sum[:]), len(raw)
}

// childCommandsMatch compares two forms of one child command. When neither is
// slimmed it is the exact comparison. When one is, the briefs are compared by
// digest (the stub carries it) and everything else exactly, so an owner that
// still holds the whole command recognises the slimmed assignment it created.
func childCommandsMatch(a canonicalChildCommand, aKept *childInputKept, b canonicalChildCommand, bKept *childInputKept) bool {
	if aKept == nil && bKept == nil {
		return reflect.DeepEqual(a, b)
	}
	digest := func(c canonicalChildCommand, kept *childInputKept) string {
		if kept != nil {
			return kept.SHA256
		}
		d, _ := childInputDigest(c.Input)
		return d
	}
	if digest(a, aKept) != digest(b, bKept) {
		return false
	}
	a.Input, b.Input = seam.Content{}, seam.Content{}
	return reflect.DeepEqual(a, b)
}

// childInputStub is what a slimmed assignment holds in place of its brief.
func childInputStub(k childInputKept) seam.Content {
	return seam.TextContent("[The brief of this child (" + strconv.Itoa(k.Bytes) + " bytes, sha256 " + k.SHA256 + ") is kept in its transcript: conversation " +
		string(k.ConversationID) + ", input of operation " + string(k.OperationID) + ". It is no longer stored with this job.]")
}
