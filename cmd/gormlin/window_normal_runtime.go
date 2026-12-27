package main

import (
	"context"
	"time"

	"github.com/jeffpierce/gormlin/internal/config"
	"github.com/jeffpierce/gormlin/internal/imageimport"
	"github.com/jeffpierce/gormlin/internal/mcpresult"
	"github.com/jeffpierce/gormlin/internal/message"
	"github.com/jeffpierce/gormlin/internal/modeldiscovery"
	"github.com/jeffpierce/gormlin/internal/providerhost"
	"github.com/jeffpierce/gormlin/internal/seam"
	"github.com/jeffpierce/gormlin/internal/tools"
	toolsmcpgateway "github.com/jeffpierce/gormlin/internal/tools/mcpgateway"
	toolsworkercontrol "github.com/jeffpierce/gormlin/internal/tools/workercontrol"
)

func (c *normalComposition) runtime(ctx context.Context) error {
	w := c.w
	d := c.d
	sub := newSubstageTimer(w.log, "runtime")
	c.normal.palaceIndex, c.palaceSide = w.configureNormalPalace(d, c.normal, c.normal.palace)
	sub.mark("palace_index_and_surfaces")
	c.globalWork = newGlobalWorkReader(w.store, c.normal.palaceIndex, w.log)
	c.normal.localModels = w.composeNormalLocalModels(d)
	sub.mark("local_models")
	c.catalog = configuredMessageCatalog(d.cfg)
	if w.providers == nil {
		c.adapters, c.resolvers = buildProviderRegistries(d.cfg, w.registry, w.log)
	}
	sub.mark("catalog_and_adapters")
	var secretInput seam.SecretInputHandler
	c.questions, secretInput = composeAskUser(w.registry)
	c.planService, c.pools = composePlan(w.registry, d.configAuthority, w.log), composeRoutingPools(d, w)
	sub.mark("askuser_plan_pools")
	cfg := message.Config{
		PolicyParks:               true,
		SecretInput:               secretInput,
		ReadConversationWorkspace: w.store,
		WorkspaceRoot:             d.workspaceRoot,
		ReadProjectBoundary:       w.readNativeProjectBoundary,
		ForegroundJobs:            w.jobs, Jobs: w.jobs,
		ImageObjects: w.objects, MediaObjects: w.objects,
		StandingAgents: d.configAuthority, RoutePools: withRouteCosts(c.pools, c.d.usage, c.valuator),
		GoalExecutions: c.normal.goals, GoalContinuations: c.normal.goals, GoalUsage: c.normal.goals, Goals: c.normal.goals,
		OnGoalTerminal:       goalTerminalObserver(w.ctx, w.store, c.normal.goals, d.configAuthority.Read),
		ReadSkillCatalog:     skillCatalogReader(d.configAuthority),
		ReadConfigRevision:   messageConfigRevisionReader(d.configAuthority),
		CaptureOperatorGrant: captureOperatorGrantFor(w.registry),
		CheckOperatorGrant:   checkOperatorGrantFor(d.configAuthority, w.store, d.workspaceRoot),
		ReadAdmissionConfig: func(ctx context.Context) (seam.ConfigRevision, seam.GeneralSettings, error) {
			snapshot, err := d.configAuthority.Read(ctx)
			if err != nil {
				return seam.ConfigRevision{}, seam.GeneralSettings{}, err
			}
			return seam.ConfigRevisionInt(int64(snapshot.Revision)), config.GeneralSettingsForSnapshot(snapshot.Config), nil
		},
		ReadGeneralSettings: func(ctx context.Context) (seam.GeneralSettings, error) {
			snapshot, err := d.configAuthority.Read(ctx)
			if err != nil {
				return seam.GeneralSettings{}, err
			}
			return config.GeneralSettingsForSnapshot(snapshot.Config), nil
		},
		Adapters: c.adapters, Resolvers: c.resolvers, Catalog: c.catalog,
		UsageStore: c.d.usage, UsageMetadata: c.usageMetadata, Store: w.store, Journal: w.store, LiveControls: w.store,
		Classifier: hostClassifier{}, Tools: w.registry,
		ConfigRevision: seam.ConfigRevisionInt(int64(d.rev.Revision)), ReasoningEffort: d.cfg.ThinkingLevel, MaxTokens: d.cfg.MaxTokens, Temperature: d.cfg.Temperature, Logger: w.log,
	}
	if c.normal.palace != nil {
		cfg.PersonalDatabases = c.normal.palace
		cfg.PalaceTurnContext = composePalaceTurnContext(c.normal.palace, c.palaceSide.bootstrap, c.palaceSide.surfaces.recall, w.log)
	}
	if w.providers != nil {
		cfg.Runtime, cfg.ManagedRecovery, cfg.ReadContextWindow, cfg.RecordModelUnavailable, cfg.RecordModelAccepted = w.providers.Runtime, w.providers.ManagedRecovery, makeContextWindowReader(c.d.usage, w.providers.ModelDiscovery), modelUnavailableRecorder(w.providers.ModelDiscovery), modelAcceptedRecorder(w.providers.ModelDiscovery)
		cfg.ReadModelWindow = makeModelWindowReader(w.providers.ModelDiscovery)
		cfg.ReadRouteModelChoice, cfg.ExplainMissingBinding = routeModelChoiceReader(d.configAuthority, w.providers.ModelDiscovery), providerhost.MissingBindingExplainer(d.configAuthority, w.providers)
	} else {
		cfg.RecoveryInspectors = buildRecoveryInspectors(d.cfg, w.log)
	}
	sub.mark("message_config")
	contextHost := composeContextControl(&cfg, w.store, c.normal.palace, c.palaceSide.bootstrap, w.log)
	sub.mark("context_control")
	c.normal.authority = message.New(cfg)
	w.messageOwner.Store(c.normal.authority)
	sub.mark("message_authority")
	c.normal.goals.SetCanceler(c.normal.authority)
	c.normal.goals.SetChildStopper(goalChildStopper(w.ctx, w.store, c.normal.authority, c.normal.goals))
	var goalInventory *modeldiscovery.Authority
	if w.providers != nil {
		goalInventory = w.providers.ModelDiscovery
	}
	c.normal.goals.SetCommandKickoff(goalCommandKickoff(w.ctx, w.store, c.normal.goals, d.configAuthority, goalInventory, w.surface.Endpoint))
	registerGoalTools(w.registry, c.normal.goals, w.store, c.toastDelivery.store, w.surface.Endpoint, w.log)
	contextHost.register(w.registry, c.normal.authority)
	contextHost.recover(w.ctx, c.normal.authority, w.surface.Endpoint, w.log)
	sub.mark("goal_wiring_and_context_recover")
	configureUsageActivity(w.store, c.d.usage, c.normal.authority)
	attachTrayStatus(w.ctx, w.sh, c.globalWork, c.normal.stateHub)
	sub.mark("global_work_and_tray")
	workerControl := toolsworkercontrol.Handler(c.normal.authority)
	w.registry.MustMountFamily(tools.JobsFamily, tools.Member{Prefix: "worker_", Def: toolsworkercontrol.Definition(), Handler: workerControl})
	// worker_stop stops the whole worker, so it does not take job_id or waiter_id: one command is worker_detach or cancel.
	w.registry.MustMountFamily(tools.JobsFamily, tools.Member{Prefix: "worker_", Only: []string{"stop"}, Fields: []string{"operation_id", "usage_attempt_id", "text", "command_id", "limit"}, Def: toolsworkercontrol.Definition(), Handler: workerControl})
	c.normal.imports = imageimport.New(w.ctx, w.objects, w.log)
	c.normal.browser = newBrowserWiring(d.gate, w.sh, w.log)
	// Retain a desktop paint reported while provider composition was still running.
	c.normal.browser.startupState.paint = w.chatPaint
	sub.mark("worker_tools_imports_browser_object")
	var teamsInventory *modeldiscovery.Authority
	if w.providers != nil {
		teamsInventory = w.providers.ModelDiscovery
	}
	c.normal.teams = composeTeamsAuthority(d.configAuthority, w.store, d.homes, teamsInventory, &w.surface.Endpoint, w.log)
	sub.mark("teams_authority")
	c.normal.billing = newWindowBillingHost(w.ctx, d.homes, d.configAuthority, w.log)
	sub.mark("billing_host")
	selectGoalRoute := goalContinuationSelection(d.configAuthority, goalInventory, w.store, w.surface.Endpoint)
	c.normal.recoverGoals, c.normal.retryChildWakes, c.normal.childWakeRetry = composeGoalChildJobs(w.ctx, w.jobs, w.store, c.normal.goals, selectGoalRoute, w.surface.Endpoint.PrincipalID, d.standing.StandingAgentID, w.log)
	goalRuntime, lifetime, conversations := c.normal.goals, w.ctx, w.store
	c.normal.checkInGoals = func(ctx context.Context) error {
		_, err := goalRuntime.CheckInOnParkedGoals(ctx, lifetime, conversations, seam.GoalCheckInInterval, selectGoalRoute)
		return err
	}
	goalStore := c.goalAuthority
	c.normal.goalCheckInDue = func(ctx context.Context) (time.Time, bool, error) {
		return goalStore.NextCheckIn(ctx, seam.GoalCheckInInterval)
	}
	if c.normal.goalChanges == nil {
		c.normal.goalChanges = goalStore.Subscribe()
	}
	if w.jobs != nil {
		c.normal.goals.SetChildJobCanceller(goalChildJobCanceller(w.jobs, w.surface.Endpoint))
		w.jobs.SetInputWaiting(c.normal.authority.InputWaits)
	}
	sub.mark("teams_billing_goal_child_jobs")
	c.normal.mcpClients = newExternalMCPClients(w.ctx, d.configAuthority, w.log, d.cfg.DataRoot)
	c.normal.mcpClients.answerServerRequests(c.questions, d.workspaceRoot)
	w.store.SetConversationEndObserver(c.normal.mcpClients.manager.EndConversation)
	mapper := mcpresult.Mapper{Objects: *w.objects}
	toolsmcpgateway.Register(w.registry, toolsmcpgateway.Deps{Gateway: c.normal.mcpClients.manager, MapResult: mapper.Map, ReadResult: mapper.Read,
		Config: d.configAuthority, Log: w.log})
	sub.mark("mcp_clients_and_gateway")
	c.normal.palaceMaint = c.palaceSide.maintenance
	c.normal.toolFace = c.normal.startFace(d, c.normal.palace, c.normal.palaceIndex, c.palaceSide, w.log) // same startToolFace as headless.go
	sub.mark("tool_face")
	c.normal.workspaceChooser = w.composeWorkspaceChooser(d)
	sub.mark("workspace_chooser")
	c.normal.onboardingAPIKey = w.composeOnboardingAPIKey(d)
	sub.mark("onboarding_api_key")
	c.toastDelivery.watchSources(w.ctx, c.normal.stateHub, w.sh)
	// The native toast, taskbar badge and Discord deliveries start in startAfterPublish: their first
	// pass reads every Jobs run and goal (alerts.Store.PrimeChannelDelivery), which took 857 ms of this
	// step on the lead's data and is not needed to paint or send.
	sub.mark("workspace_chooser_toast")
	c.identity = w.configureNormalBrowser(d, c.normal.browser, c.normal.authority, c.normal.palace)
	sub.mark("browser_configure_sso")
	return nil
}

func (c *normalComposition) browser(ctx context.Context) error {
	w := c.w
	d := c.d
	if err := c.normal.browser.StartAttempt(ctx, w.ctx, w.registry, d.cfg.DataRoot, string(d.standing.ConversationID), d.cfg.BrowserHomepage); err != nil {
		return err
	}
	// Links opened while the browser is still waiting for the chat wait in the relay (activation_open_url.go);
	// the deferred browser startup binds the opener when its tabs are restored.
	bind := func() { d.activation.BindBrowser(c.normal.browser.openExternalURL) }
	if !c.normal.browser.bindWhenStartupCompletes(bind) {
		bind()
	}
	return nil
}

func (c *normalComposition) conversationTools(ctx context.Context) error {
	w := c.w
	d := c.d
	var teamsInventory *modeldiscovery.Authority
	if w.providers != nil {
		teamsInventory = w.providers.ModelDiscovery
	}
	c.agentLifecycle = w.registerConversationTools(d, c.normal.authority, c.normal.goals, teamsInventory, c.normal.palace, c.normal.teams, c.toastDelivery.store, c.questions)
	return nil
}
