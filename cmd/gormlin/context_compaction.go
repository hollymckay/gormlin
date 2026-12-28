package main

import (
	"context"
	"github.com/jeffpierce/gormlin/internal/contextcontrol"
	"github.com/jeffpierce/gormlin/internal/conversation"
	"github.com/jeffpierce/gormlin/internal/message"
	palacestore "github.com/jeffpierce/gormlin/internal/palace"
	"github.com/jeffpierce/gormlin/internal/seam"
	"github.com/jeffpierce/gormlin/internal/statewatch"
	"github.com/jeffpierce/gormlin/internal/tools"
	toolscontext "github.com/jeffpierce/gormlin/internal/tools/contextcompact"
	"log/slog"
	"time"
)

type contextControlHost struct {
	service   *contextcontrol.Authority
	store     *conversation.Store
	bootstrap seam.PalaceBootstrapService
	// unfinished is raised when an operation's own closeout did not finish,
	// so recovery retries it.
	unfinished *statewatch.Signal
}

func composeContextControl(cfg *message.Config, store *conversation.Store, palace *palacestore.Store, bootstrap palaceBootstrapWiring, log *slog.Logger) contextControlHost {
	service := &contextcontrol.Authority{Store: store, Palace: palace, Logger: log}
	if resolver, ok := bootstrap.bootstrapService().(contextcontrol.Bootstrap); ok {
		service.Bootstrap = resolver
	}
	unfinished := statewatch.NewSignal()
	cfg.RequestContextRollover = service.Request
	cfg.FinishContextRollover = func(ctx context.Context, operation seam.OpaqueID) ([]seam.ContextRollover, error) {
		results, err := service.FinishPending(ctx, operation)
		if err != nil {
			unfinished.Raise()
		}
		return results, err
	}
	cfg.NativeContextCheckpoints = store
	return contextControlHost{service: service, store: store, bootstrap: bootstrap.bootstrapService(), unfinished: unfinished}
}

func (h contextControlHost) register(registry *tools.Registry, authority *message.Authority) {
	registry.MustMountFamily(tools.IntrospectFamily, tools.Member{Rename: map[string]string{"controlled": "compact_controlled", "summarize": "compact_summarize"}, Def: toolscontext.Definition(),
		Handler: toolscontext.Handler(toolscontext.Config{Store: h.store, Bootstrap: h.bootstrap,
			RequestControlled: authority.RequestControlledCompaction, RequestSummarize: authority.RequestSummarizeCompaction, HostRequested: authority.HostRequestedHandoff})})
}

// recover finishes the closeouts a previous process left pending, once at
// start. Each operation's own end finishes its closeout (FinishContextRollover
// runs after terminal retention), so nothing runs here again unless a
// closeout was left unfinished: then it is retried on a backoff.
func (h contextControlHost) recover(ctx context.Context, authority *message.Authority, endpoint seam.SurfaceEndpoint, log *slog.Logger) {
	go func() {
		log.Info("context: closeout recovery started", "module", "message", "receipt", true,
			"wakes_on", "startup; an operation's closeout left unfinished; its retry")
		retry := statewatch.Backoff{First: 10 * time.Second, Max: 5 * time.Minute}
		statewatch.Loop{Wake: h.unfinished.C(), Pass: func(now time.Time) time.Time {
			attempt, cancel := context.WithTimeout(ctx, 30*time.Second)
			defer cancel()
			// FinishPending logs its own failures. ResumePendingInbox also runs
			// on every work executor pass, which logs its failures.
			finished, err := h.service.FinishPending(attempt, "")
			if len(finished) > 0 {
				// A compaction a recovery pass committed gets the same
				// continuation decision the operation's own closeout makes:
				// the chat must not sit idle with no turn and no receipt
				// (gormlin_bugs:427).
				authority.ContinueRecoveredCompactions(attempt, finished)
				_ = authority.ResumePendingInbox(attempt, endpoint)
			}
			if err == nil || ctx.Err() != nil {
				retry.Reset()
				return time.Time{}
			}
			return now.Add(retry.Next())
		}}.Run(ctx)
	}()
}
