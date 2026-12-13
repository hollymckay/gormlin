package main

import (
	"context"
	"path/filepath"

	"github.com/jeffpierce/gormlin/internal/jobprocess"
	"github.com/jeffpierce/gormlin/internal/onboardinglocal"
)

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
