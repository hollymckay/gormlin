package dag

import (
	"context"
	"time"

	"github.com/jeffpierce/gormlin/internal/jobfiles"
	"github.com/jeffpierce/gormlin/internal/jobs"
	"github.com/jeffpierce/gormlin/internal/seam"
)

// ownCommandWaitBound is how long after its turn ended a worker waits for a command it started. A worker that
// ended its turn to wait for a background command is woken by that command's result (delivered into its
// conversation, which starts the next turn). Without a bound, a command that never ends (a dev server, a
// watch) would leave the task open forever and no turn would ever run; after the bound the next turn starts
// anyway so the worker can look at the command and decide.
const ownCommandWaitBound = 10 * time.Minute

const waitOwnCommandRunning = "own_command_running"

// ownCommandWait answers wait=own_command_running while a background command started in the worker's own
// conversation is still running, no input already waits there, and the turn ended less than the bound ago.
// Without it the host started a new turn about a second after each turn that ended to wait (gormlin_bugs:785),
// each one re-reading the whole conversation. Failing to read either source is not a wait: the turn goes on.
func (s *Store) ownCommandWait(ctx context.Context, origin seam.OpaqueID, turnEndedAt time.Time, conversation seam.OpaqueID) string {
	if s.homes == nil || s.homes.Jobs == nil || conversation == "" || turnEndedAt.IsZero() {
		return ""
	}
	remaining := ownCommandWaitBound - time.Since(turnEndedAt)
	if remaining <= 0 {
		return ""
	}
	envelopes, err := s.homes.Jobs.ListActiveEnvelopes(jobs.Kind)
	if err != nil {
		return ""
	}
	running := false
	for _, e := range envelopes {
		running = running || e.State == jobfiles.StateRunning && e.Owner.ConversationID == string(conversation)
	}
	if !running {
		return ""
	}
	if pending, err := s.conversations.ListPendingInboxForConversation(ctx, conversation, ""); err != nil || len(pending) > 0 {
		return ""
	}
	// Nothing else wakes the executor when the bound passes, so ask it again then.
	if _, armed := s.ownWake.LoadOrStore(origin, struct{}{}); !armed {
		time.AfterFunc(remaining, func() {
			s.ownWake.Delete(origin)
			s.conversations.SignalTaskTurn()
		})
	}
	return waitOwnCommandRunning
}
