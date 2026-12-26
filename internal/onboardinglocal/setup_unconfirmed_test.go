package onboardinglocal

import (
	"context"
	"encoding/json"

	"testing"

	"github.com/jeffpierce/gormlin/internal/jobfiles"
	"github.com/jeffpierce/gormlin/internal/seam"
)

// A setup whose outcome or cleanup is unconfirmed used to refuse every new
// start ("setup_recovery_required"). It is only local work: a new one starts.
func TestSetupStartsWhileAnEarlierSetupIsUnconfirmed(t *testing.T) {
	manager, _, _, consent := setupSyntheticManager(t)
	earlier := consent
	earlier.Action = "install"
	body, err := json.Marshal(setupJobBody{Version: 1, PrincipalID: setupTestPrincipal, CommandID: "earlier", Consent: setupConsentFrom(earlier),
		Operation:   seam.LocalModelOperation{OperationID: "earlier", Kind: seam.LocalModelEmbeddingSetup, Stage: "install_launch", Model: consent.Model, Status: seam.LocalModelInterrupted, Endpoint: consent.Endpoint, ConfigRevision: consent.ConfigRevision},
		EffectPhase: "install", EffectState: "unconfirmed", CleanupUnconfirmed: true, CleanupAtRisk: true})
	if err != nil {
		t.Fatal(err)
	}
	if err := manager.setupJobs.Write(jobfiles.Job{ID: setupJobID(setupTestPrincipal, "earlier"), Kind: SetupJobKind, State: jobfiles.StateInterrupted, Body: body}); err != nil {
		t.Fatal(err)
	}
	if page, err := manager.ListSetupJobsForPrincipal(context.Background(), setupTestPrincipal, "", 0); err != nil || len(page.Jobs) != 1 {
		t.Fatalf("the unconfirmed setup is listed: err=%v page=%+v", err, page)
	}
	if _, err := startSetup(manager, "second", consent); err != nil {
		t.Fatalf("a new setup was refused because an earlier one is unconfirmed: %v", err)
	}
	if result := setupSyntheticWait(t, manager, "second"); result.Status != "succeeded" {
		t.Fatalf("result=%+v", result)
	}
}
