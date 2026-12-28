package main

import (
	"context"
	"path/filepath"

	"github.com/jeffpierce/gormlin/internal/jobprocess"
	"github.com/jeffpierce/gormlin/internal/onboardinglocal"
	"github.com/jeffpierce/gormlin/internal/providerconfig"
)

// startNeededOllama starts this computer's Ollama when memory search or an Ollama account uses it and nothing answers
// there. A server Gormlin started ends with Gormlin, so without this it was gone after the first restart. While first-run
// setup is still to be answered it starts nothing: setup asks.
func (w *windowStartup) startNeededOllama(d windowDeps, manager *onboardinglocal.Manager) {
	snapshot, err := d.configAuthority.Read(w.ctx)
	if err != nil {
		w.log.Warn("Ollama is not started: the settings could not be read", "module", "onboarding.local", "error", err)
		return
	}
	cfg := snapshot.Config
	var desired providerconfig.Desired
	if cfg.Providers != nil {
		desired = cfg.Providers.Desired
	}
	if cfg.Onboarding == "in_progress" || (cfg.Onboarding == "" && len(desired.Accounts) == 0) {
		return
	}
	var endpoints []string
	if cfg.MemoryEmbeddingAccountID == "" {
		endpoints = append(endpoints, cfg.MemoryEmbeddingOllamaURL)
	}
	enabled := make(map[string]bool, len(desired.Accounts))
	for _, account := range desired.Accounts {
		enabled[account.ID] = account.Enabled
	}
	for _, route := range desired.Routes {
		local := route.TypeID == providerconfig.RouteTypeOllamaLocalProxy || route.TypeID == providerconfig.RouteTypeOllamaSubscriptionLocalRelay
		if !local || !route.Enabled || !enabled[route.AccountID] {
			continue
		}
		if endpoint, err := localRouteBaseURL(route); err == nil {
			endpoints = append(endpoints, endpoint)
		}
	}
	manager.StartNeeded(snapshot.Revision, endpoints)
}

func (w *windowStartup) configureEmbeddingSetup(d windowDeps, manager *onboardinglocal.Manager) {
	manager.SetEmbeddingSetupConfig(func(ctx context.Context) (uint64, string, string, error) {
		snapshot, err := d.configAuthority.Read(ctx)
		if err == nil && snapshot.Config.MemoryEmbeddingAccountID != "" {
			return 0, "", "", onboardinglocal.ErrEmbeddingAccountSelected
		}
		return snapshot.Revision, snapshot.Config.MemoryEmbeddingOllamaURL, snapshot.Config.MemoryEmbeddingModel, err
	})
	manager.SetProcessLauncher(jobprocess.NewWithOptions(w.log, jobprocess.Options{
		GuardLogPath: filepath.Join(d.cfg.DataRoot, "logs", "jobguard.log.jsonl"),
	}))
}
