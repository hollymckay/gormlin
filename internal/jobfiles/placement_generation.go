package jobfiles

import (
	"errors"
	"fmt"
	"os"
	"sync/atomic"
)

// A placement move (archive, restore, delete, or offline preparation filing a flat archived job into its month folder)
// renames a job's files between jobs/<kind>/ and jobs/archive/<kind>/[, <YYYY-MM>/]. It holds the jobs-home mutex,
// so a write cannot race it, but reads no longer take that mutex (read_offlock.go): a lookup that stats the old
// home before the rename and the new home after it sees the job in neither, and a lookup whose stats straddle two
// moves can see it in both. Neither is an answer.
//
// So every mover marks its job's placement moving while it renames and still when it is done, and a read that comes
// back "nowhere" or "two copies" looks again unless the generation was still and unchanged across its look. Reads
// still take no mutex: one atomic load before the look and one after. Only a still generation may answer "no
// envelope" or "conflicting copies"; a read that runs out of looks says a move kept changing under it
// (ErrPlacementKeptMoving), never that the job is missing.
//
// The table is a fixed array of striped counters keyed by the job id rather than a map: a read costs one hash and
// one atomic load, with no allocation and nothing to grow or clean up, and two ids that share a stripe only cost
// each other a retried look, never a wrong answer, because a stripe with a move in flight (or a move just started)
// makes every look on it unstable. A map would need a mutex on the read path and on every move, which is the thing
// this removes.
const (
	// placementStripeCount bounds the table at 1024 stripes (8 KiB). With a handful of moves in flight the chance
	// two ids share a stripe is small, and a share only costs a retried look.
	placementStripeCount = 1024
	// placementSeqStep is one started move in the word's high half; the low half counts moves in flight, so a move
	// that starts while another job's move shares the stripe cannot make the stripe look still.
	placementSeqStep      = uint64(1) << 32
	placementInflightMask = placementSeqStep - 1
)

// placementGens is one striped counter per hash of the job id. A word holds the started-move sequence in its high
// bits and the number of moves in flight in its low bits.
type placementGens [placementStripeCount]atomic.Uint64

// placementStripe hashes a job id onto its stripe (FNV-1a, 64-bit; ids are short, and this allocates nothing).
func placementStripe(id string) int {
	var h uint64 = 14695981039346656037
	for i := 0; i < len(id); i++ {
		h ^= uint64(id[i])
		h *= 1099511628211
	}
	return int(h % placementStripeCount)
}

// placementWord is id's stripe word, read without any mutex.
func (s *Store) placementWord(id string) uint64 {
	return s.rootAuthority.placement[placementStripe(id)].Load()
}

// placementStill reports whether a look that saw this word before it started can be trusted: no move was in flight
// when the look started.
func placementStill(word uint64) bool { return word&placementInflightMask == 0 }

// placementUnsettled reports whether err is an answer one straddled move can make wrong: the job was found nowhere,
// or in two homes. Every other failure (an unreadable folder, a bad envelope) is no second look's business.
func placementUnsettled(err error) bool {
	return err != nil && (errors.Is(err, os.ErrNotExist) || errors.Is(err, ErrRetainedEnvelopeMissing) || errors.Is(err, errConflictingCopies))
}

// beginPlacementMove marks id's placement moving. The caller holds the jobs-home mutex, which is what keeps it to
// one move per job at a time, and must call endPlacementMove before it releases that mutex.
func (s *Store) beginPlacementMove(id string) {
	s.rootAuthority.placement[placementStripe(id)].Add(placementSeqStep + 1)
}

// endPlacementMove marks id's placement still again. It must run while the jobs-home mutex is still held: a "still"
// published after the release would let the next move of the same id start between the two and go unseen.
func (s *Store) endPlacementMove(id string) {
	// One fewer move in flight. The subtraction cannot borrow into the sequence: beginPlacementMove counted it.
	s.rootAuthority.placement[placementStripe(id)].Add(^uint64(0))
}

// placementLookHook is nil in production. A test sets it to start a real move in the one window a certificate taken
// too early cannot see: after a look's placement found the envelope and before its open reads it. Without it that
// interleaving needs preemption inside the read and no test can produce it (read_offlock.go).
var placementLookHook func()

// sidecarPlacementLookHook is nil in production. Tests use it to move a job after
// its sidecar path is placed and before that path is opened.
var sidecarPlacementLookHook func()

// placementKind names the kind in a read's "kept moving" log: the kind of the home its last look placed the job in,
// else the lock-free hint, else "unknown" (a read that never placed the job has no folder to take the kind from).
func (s *Store) placementKind(id, home string) string {
	if home != "" {
		if kind := homeKind(home); kind != "" {
			return kind
		}
	}
	if kind := s.kindHint(id); kind != "" {
		return kind
	}
	return "unknown"
}

// ErrPlacementKeptMoving is the typed cause a read returns when a move of the same job was in flight, or completed,
// on every one of its looks: the read cannot tell whether the job is missing, so it does not say so.
var ErrPlacementKeptMoving = errors.New("job placement kept changing under the read")

// placementKeptMoving is the decision point for a read that ran out of looks: it logs the cause once, with the job,
// the kind it was looked for under and how many looks a move spoiled, and returns a cause that is not "no envelope".
func (s *Store) placementKeptMoving(id, kind string, last error) error {
	if last == nil {
		last = os.ErrNotExist
	}
	s.log.Warn("job read found the placement moving on every look", "module", "jobs", "job_id", id, "kind", kind,
		"looks", readLooks, "last_cause", last.Error(),
		"effect", "the read reports a move that kept changing it, not a missing job")
	return fmt.Errorf("%w: job %s, %d looks (last look: %v)", ErrPlacementKeptMoving, id, readLooks, last)
}
