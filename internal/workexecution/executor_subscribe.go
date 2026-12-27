package workexecution

import (
	"github.com/jeffpierce/gormlin/internal/config"
	"github.com/jeffpierce/gormlin/internal/conversation"
)

// subscribe connects the executor to the producers of the changes it acts on and returns their names for the
// start receipt. Every callback only records what is owed; the pass runs on the executor's own goroutine.
func (e *Executor) subscribe(cfg Config) []string {
	sources := []string{"child enrolled", "admission decision", "invocation", "operator or child stop", "turn lifecycle frame", "context rollover settled", "inbox changed", "conversation unarchived"}
	e.unsubscribe = append(e.unsubscribe, cfg.Store.ObserveWorkChanges(func(change conversation.WorkChange) {
		switch change {
		case conversation.WorkChangeCapture:
			// This executor is the capturer: a capture it did not make (a child settled at start) owes it nothing.
		case conversation.WorkChangeMain:
			// A run notice for that agent is the DAG executor's to send.
		case conversation.WorkChangeInbox:
			e.owe(owed{inbox: true}, string(change), false)
		case conversation.WorkChangeTurn, conversation.WorkChangeStop:
			e.owe(owed{work: true, settle: true}, string(change), true)
		case conversation.WorkChangeUnarchive:
			// Work parked on the conversation, and job results held for it, can be delivered again.
			e.owe(owed{work: true, release: true, recovery: true}, string(change), true)
		case conversation.WorkChangeRollover:
			// Work and queued items continue in the successor conversation.
			e.owe(owed{work: true, inbox: true}, string(change), true)
		default: // conversation.WorkChangeTaskTurn among them: an open Jobs task may go on
			e.owe(owed{work: true}, string(change), true)
		}
	}))
	if queued, ok := cfg.JobResults.(interface{ ObserveQueuedResults(func()) func() }); ok {
		sources = append(sources, "job result queued")
		e.unsubscribe = append(e.unsubscribe, queued.ObserveQueuedResults(func() {
			e.owe(owed{jobs: true}, "job_result_queued", false)
		}))
	}
	if cfg.SubscribeConfig != nil {
		sources = append(sources, "configuration changed")
		e.unsubscribe = append(e.unsubscribe, cfg.SubscribeConfig(func(config.Snapshot) {
			e.owe(owed{work: true, release: true}, "configuration", true)
		}))
	}
	return append(sources, "armed retry due")
}

// releaseHolds lets every held enrolled origin be tried on this pass instead of at its backoff time: the
// configuration it was refused under changed, or a conversation it was parked on came back.
func (e *Executor) releaseHolds() {
	e.mu.Lock()
	n := len(e.backoff)
	clear(e.backoff)
	e.mu.Unlock()
	if n > 0 {
		e.log.Debug("held enrolled work released for this pass", "held", n)
	}
}
