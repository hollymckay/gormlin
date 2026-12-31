package main

import (
	"context"

	"github.com/jeffpierce/gormlin/internal/config"
	"github.com/jeffpierce/gormlin/internal/conversation"
	"github.com/jeffpierce/gormlin/internal/goalruntime"
	"github.com/jeffpierce/gormlin/internal/modeldiscovery"
	"github.com/jeffpierce/gormlin/internal/seam"
)

func goalTerminalObserver(lifetime context.Context, store *conversation.Store, runtime *goalruntime.Runtime,
	readConfig func(context.Context) (config.Snapshot, error)) func(context.Context, seam.GoalExecutionSnapshot, seam.SendCommand,
	seam.BindingCoordinate, seam.WorkBindingIntent, *seam.RouteModelCoordinate, seam.Outcome, *seam.TypedError, bool, seam.OpaqueID) error {
	return func(ctx context.Context, goal seam.GoalExecutionSnapshot, command seam.SendCommand, binding seam.BindingCoordinate,
		_ seam.WorkBindingIntent, route *seam.RouteModelCoordinate, outcome seam.Outcome, failure *seam.TypedError, paced bool, _ seam.OpaqueID) error {
		selected, err := readConfig(ctx)
		if err != nil {
			return err
		}
		intent := seam.WorkBindingIntent{}
		if route == nil {
			intent, err = config.WorkBindingIntentFor(selected.Config, binding.ModelBindingID)
			if err != nil {
				return err
			}
		}
		return runtime.ObserveTerminal(ctx, lifetime, store, goal, command, binding, intent, route, selected.Revision, outcome, failure, paced)
	}
}

func goalCommandKickoff(lifetime context.Context, store *conversation.Store, runtime *goalruntime.Runtime,
	authority *config.Authority, inventory *modeldiscovery.Authority, endpoint seam.SurfaceEndpoint) func(context.Context, seam.GoalReceipt, seam.GoalCommandContext) error {
	selectRoute := goalContinuationSelection(authority, inventory, store, endpoint)
	return func(ctx context.Context, receipt seam.GoalReceipt, caller seam.GoalCommandContext) error {
		if receipt.Action == seam.GoalResume {
			return runtime.ResumeKickoff(ctx, lifetime, store, receipt, caller, selectRoute)
		}
		page, err := runtime.ReadBoundaryGoal(ctx, seam.GoalReadQuery{GoalID: receipt.GoalID, Projection: seam.GoalReadCurrent, PrincipalID: caller.PrincipalID, Limit: 1})
		if err != nil {
			return err
		}
		if len(page.Goals) != 1 || page.Goals[0].State != seam.GoalActive {
			return nil
		}
		qualified, revision, err := selectRoute(ctx, page.Goals[0].Target)
		if err != nil {
			return err
		}
		return runtime.ObserveCommandBoundary(ctx, lifetime, store, receipt, caller, seam.WorkBindingIntent{}, &qualified, revision)
	}
}
