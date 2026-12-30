package main

import (
	"context"

	"github.com/jeffpierce/gormlin/internal/contextbudget"
	"github.com/jeffpierce/gormlin/internal/goalruntime"
	"github.com/jeffpierce/gormlin/internal/providerhost"
	"github.com/jeffpierce/gormlin/internal/requesttargets"
	"github.com/jeffpierce/gormlin/internal/seam"
	"github.com/jeffpierce/gormlin/internal/statewatch"
	"github.com/jeffpierce/gormlin/internal/usagevaluation"
)

func (c *normalComposition) metadata(ctx context.Context) error {
	d := c.d
	var err error
	c.usageMetadata, err = buildUsageMetadata(d.cfg)
	if err != nil {
		return err
	}
	return nil
}

func (c *normalComposition) foundation(ctx context.Context) error {
	w := c.w
	d := c.d
	if c.normal.stateHub == nil {
		c.normal.stateHub = statewatch.NewHub()
	}
	w.store.SetUsageAttemptSource(c.d.usage)
	var topology seam.ProviderAdminReader
	var inventory requesttargets.InventoryReader
	if w.providers != nil {
		topology = providerhost.NewAdminReader(d.configAuthority, w.providers, w.log)
		inventory = w.providers.ModelDiscovery
	}
	c.preferences = conversationModelPreferences{config: d.configAuthority, store: w.store, pools: composeRoutePools(d, w.log)}
	if w.providers != nil {
		c.preferences.inventory = w.providers.ModelDiscovery
	}
	w.store.SetConversationAgentPreferenceReader(c.preferences)
	c.targets = requesttargets.New(d.configAuthority, topology, inventory)
	c.alertsAuthority, c.toastDelivery = composeAlerts(d.homes, d.configAuthority, c.d.usage, c.targets, w.sh.HWND(), w.sh.TaskbarReady(), w.sh.TaskbarReadyError, w.log)
	c.normal.alerts = c.toastDelivery
	// Bind the queued activations to their now-composed authority and window.
	d.activation.Bind(c.alertsAuthority, shellActivationFocus(w.sh))
	return nil
}

func (c *normalComposition) palace(ctx context.Context) error {
	w := c.w
	d := c.d
	var err error
	c.normal.palace, err = w.openNormalPalace(ctx, d, c.normal)
	if err != nil {
		return err
	}
	return nil
}

func (c *normalComposition) goals(ctx context.Context) error {
	w := c.w
	d := c.d
	sub := newSubstageTimer(w.log, "goals")
	c.goalAuthority = w.goalStore
	// Chat can already change a retained goal. The sweep rereads each file
	// under that goal's writer lock before normal recovery can run.
	if d.instance.Primary() {
		count, err := c.goalAuthority.MarkInterruptedAtBoot(d.previousExit)
		if err != nil {
			return err
		}
		w.log.Info("boot receipt", "module", "cli", "receipt", true, "stage", "goals-interrupted", "count", count)
	}
	sub.mark("goal_store")
	c.normal.goals = goalruntime.New(c.goalAuthority, nil)
	c.normal.goals.SetUsageReader(c.d.usage)
	c.normal.goals.SetGoalChildAttributionSourceReader(w.store)
	c.normal.goals.SetGoalOperationStateReader(w.store)
	sub.mark("goal_runtime")
	var pricingInventory seam.PricingModelInventory
	if w.providers != nil {
		pricingInventory = w.providers.ModelDiscovery
	}
	c.normal.pricing = newPricingHost(w.ctx, pricingInventory, w.log)
	attachCompatRates(w.providers, c.normal.pricing)
	// UI meters, compaction and estimates use the same published prices.
	sub.mark("pricing_host")
	contextbudget.SetPriceLineSource(c.normal.pricing, w.log)
	c.valuator = usagevaluation.New(c.d.usage, c.normal.pricing, usagevaluation.DefaultComparisonTier)
	c.d.usage.SetMoneyPolicyValuator(c.valuator)
	// Admission asks whether a request's model has a price, under a money
	// ceiling only and outside the usage lock; a quote keeps no estimate, and
	// the prices are brought up to date before one is reported missing.
	c.d.usage.SetMoneyPriceQuoter(c.normal.pricing.settledQuote(c.valuator.Quote))
	c.normal.goals.SetValuator(c.valuator)
	sub.mark("usage_valuator")
	c.economics = composeGoalEconomics(d.homes, c.d.usage, c.normal.pricing, c.normal.goals, c.goalAuthority)
	sub.mark("goal_economics")
	c.normal.goalUsage = newGoalUsageObserver(w.ctx, c.normal.goals, w.surface.Endpoint.PrincipalID, w.log)
	c.d.usage.SetAttemptChangeObserver(c.normal.goalUsage.Notify)
	c.normal.goals.SetAccountingChangeObserver(c.normal.goalUsage.NotifyGoal)
	// Palace owns agent_def bytes; config retains the elected immutable reference.
	d.configAuthority.SetStandingAgentEntries(c.normal.palace)
	sub.mark("goal_usage_and_standing_entries")
	return nil
}

func (c *normalComposition) routes(ctx context.Context) error {
	w := c.w
	if err := w.initializeAgentRoutes(ctx); err != nil {
		return err
	}
	return nil
}
