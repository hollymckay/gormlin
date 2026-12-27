package main

import (
	"github.com/jeffpierce/gormlin/internal/dag"
	"github.com/jeffpierce/gormlin/internal/goalruntime"
	goalstore "github.com/jeffpierce/gormlin/internal/goals"
	"github.com/jeffpierce/gormlin/internal/message"
	"github.com/jeffpierce/gormlin/internal/tools"
	toolsdag "github.com/jeffpierce/gormlin/internal/tools/dag"
	toolsdaghold "github.com/jeffpierce/gormlin/internal/tools/daghold"
	toolstaskcomplete "github.com/jeffpierce/gormlin/internal/tools/taskcomplete"
	toolsworkerrecovery "github.com/jeffpierce/gormlin/internal/tools/workerrecovery"
)

// registerJobsSystemTools registers the Jobs-system tools; reports is the DAG
// store, where a worker's task_complete report and log_suggested notes land.
func (w *windowStartup) registerJobsSystemTools(d windowDeps, normal *windowNormal, reports *dag.Store, goals *goalstore.Store) {
	w.registry.MustMountFamily(tools.DAGFamily, tools.Member{Prefix: "worker_", Def: toolsworkerrecovery.Definition(),
		Handler: toolsworkerrecovery.Handler(message.NewWorkerRecovery(w.store, normal.dag))})
	w.registry.MustMountFamily(tools.DAGFamily, tools.Member{Implicit: "task_hold", Wait: []string{"task_hold"}, Def: toolsdaghold.Definition(),
		Handler: toolsdaghold.Handler(normal.dag)})
	w.registry.RegisterJobsWorkerTool(toolstaskcomplete.Definition(), toolstaskcomplete.Handler(reports))
	dagHandler := toolsdag.Handler(toolsdag.Config{Lifetime: w.ctx, Store: w.store, Control: normal.dag, Reports: reports,
		MergeConflicts: reports, MergeOwnerTargets: goalruntime.NewTargetResolver(w.store), MergeOwnerGoals: goals,
		Endpoint: w.surface.Endpoint, ReadConfig: d.configAuthority.Read, QualifyRouteModel: routeModelChoiceReader(d.configAuthority, w.providers.ModelDiscovery)})
	w.registry.MustMountFamily(tools.DAGFamily, tools.Member{Def: toolsdag.Definition(), Handler: dagHandler})
	// stop_run stops a whole run, so it does not take task_id: a caller naming one task must use cancel.
	w.registry.MustMountFamily(tools.DAGFamily, tools.Member{Only: []string{"stop_run"}, Def: toolsdag.Definition(), Handler: dagHandler, Fields: []string{"run_id", "text", "title", "route_model", "tasks", "decision", "retry_choice", "hold_id", "into_commit", "predecessor_tip", "resolution_commit", "before_sequence", "limit", "detail"}})
}
