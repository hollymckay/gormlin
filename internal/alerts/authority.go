package alerts

import (
	"context"
	"fmt"
	"log/slog"
	"time"

	"github.com/jeffpierce/gormlin/internal/seam"
)

type Authority struct {
	store   *Store
	config  seam.ConfigControl
	policy  seam.RequestPolicyReader
	money   seam.MoneyPolicyReader
	targets seam.RequestTargetsProjector
	toast   ToastSender
	discord DiscordNoticeSender
	badge   TaskbarBadgeSender
	inApp   bool
	log     *slog.Logger

	// focus is the shell's window-state path, supplied by composition.
	focus WindowFocus
	// activation retains the most recent resolved OS activation. It lives for
	// the host process, not on disk: an activation is a live operator
	// gesture, and a restart has nothing to replay.
	activation activationState
	// discordNote keeps the Discord channel state last logged (discord_channel.go).
	discordNote discordChannelNote
}

func (a *Authority) SetToastSender(sender ToastSender) {
	if a != nil {
		a.toast = sender
	}
}

func (a *Authority) SetDiscordSender(sender DiscordNoticeSender) {
	if a != nil {
		a.discord = sender
	}
}

// SetInAppConsumer is enabled by the normal shell composition that mounts
// the retained-event view and notification controller.
func (a *Authority) SetInAppConsumer(available bool) {
	if a != nil {
		a.inApp = available
	}
}
func (a *Authority) SetTaskbarBadgeSender(sender TaskbarBadgeSender) {
	if a != nil {
		a.badge = sender
	}
}

// SetRequestTargets shares Admin's retained route/model/payer projection.
// Alerts never starts a provider inventory refresh on its polling read.
func (a *Authority) SetRequestTargets(targets seam.RequestTargetsProjector) {
	if a != nil {
		a.targets = targets
	}
}

// SetMoneyPolicyReader shares the usage-owned estimate meter. Alerts never
// performs its own attempt or price aggregation.
func (a *Authority) SetMoneyPolicyReader(reader seam.MoneyPolicyReader) {
	if a != nil {
		a.money = reader
	}
}

func NewAuthority(store *Store, config seam.ConfigControl, policy seam.RequestPolicyReader, log *slog.Logger) *Authority {
	if log == nil {
		log = slog.Default()
	}
	return &Authority{store: store, config: config, policy: policy, log: log}
}

func (a *Authority) Read(ctx context.Context) (seam.AlertsView, error) { return a.read(ctx, false) }

// ReadLive is the workspace subscription. Opening Alerts requests Read instead.
func (a *Authority) ReadLive(ctx context.Context) (seam.AlertsView, error) { return a.read(ctx, true) }

func (a *Authority) read(ctx context.Context, live bool) (seam.AlertsView, error) {
	if a == nil || a.store == nil || a.config == nil {
		return seam.AlertsView{}, fmt.Errorf("alerts: host authority unavailable")
	}
	view, err := a.config.ReadConfig(ctx)
	if err != nil {
		return seam.AlertsView{}, err
	}
	activation := a.activation.read()
	runs := a.store.historyRuns
	if live {
		var event string
		if activation != nil && activation.Target == seam.AlertActivationAvailable {
			event = activation.EventID
		}
		runs = a.store.liveRuns(event)
	}
	projection, err := a.store.readProjection(ctx, runs)
	if err != nil {
		return seam.AlertsView{}, err
	}
	badge := a.currentCeilingBadge(ctx, view, projection.Preferences, projection.Badge)
	toastAvailable := a.toast != nil && a.toast.Available()
	toastReason := sinkReason(a.toast)
	if toastReason == "" {
		toastReason = "Desktop notifications are not available on this computer."
		if toastAvailable {
			toastReason = "New events you switch on here are sent as Windows notifications."
		}
	}
	asOf := time.Now().UTC()
	out := seam.AlertsView{Revision: projection.Revision, Preferences: projection.Preferences, Events: projection.Events, Badge: badge, Activation: activation, AsOf: asOf.Format(time.RFC3339Nano), Completeness: "complete", Ceilings: []seam.AlertCeiling{}, Channels: []seam.AlertChannelCapability{
		{Channel: seam.AlertInApp, Supported: a.inApp, Reason: inAppReason(a.inApp)},
		{Channel: seam.AlertBadge, Supported: a.badge != nil && a.badge.Available(), Reason: taskbarReason(a.badge)},
		{Channel: seam.AlertOSToast, Supported: toastAvailable, Reason: toastReason, Degraded: toastAvailable && sinkDegraded(a.toast)},
		a.discordCapability(ctx),
	}}
	if !badge.Observed {
		out.Completeness = "partial"
		out.Reason = badge.Reason
	}
	targetView := seam.RequestTargetsView{ConfigRevision: view.Revision, Completeness: "partial", Reason: "Current route/model targets are unavailable."}
	if a.targets != nil {
		targetView = a.targets.ResolveRequestTargets(ctx, view)
	} else {
		vendors := make(map[string]string, len(view.Accounts))
		for _, account := range view.Accounts {
			vendors[account.AccountID] = account.VendorID
		}
		for _, rule := range view.Rules {
			if rule.Scope.ModelBindingID == "" {
				targetView.Targets = append(targetView.Targets, seam.RequestTarget{Scope: rule.Scope, Label: rule.Scope.VendorModelID,
					AccountLabel: rule.Scope.AccountID, Model: rule.Scope.VendorModelID, ExecutionMode: rule.Scope.ExecutionMode,
					PricedPerToken: seam.PricedPerToken(vendors[rule.Scope.AccountID], rule.Scope.IntendedClass)})
			}
		}
	}
	if targetView.Completeness != "complete" {
		out.Completeness = "partial"
		if out.Reason != "" {
			out.Reason += " "
		}
		out.Reason += targetView.Reason
	}
	for _, target := range targetView.Targets {
		policyScope := target.Scope
		ceiling := seam.AlertCeiling{Target: target}
		for i := range view.Rules {
			rule := &view.Rules[i]
			if sameScope(rule.Scope, policyScope) && rule.InactiveReason == "" && (ceiling.Rule == nil || rule.RequestLimit < ceiling.Rule.RequestLimit) {
				ceiling.Rule = rule
			}
		}
		ceiling.TimeRule, ceiling.TimeSummary, ceiling.TimeReason = projectTimeCeiling(ctx, a.policy, view.TimeRules, policyScope, asOf)
		ceiling.MoneyCeilings, ceiling.MoneyReason = projectMoneyCeiling(ctx, a.money, view.MoneyRules, policyScope, asOf)
		if len(ceiling.MoneyCeilings) == 1 {
			entry := ceiling.MoneyCeilings[0]
			ceiling.MoneyRule = &entry.Rule
			ceiling.MoneySummary = entry.Summary
			ceiling.MoneyReason = entry.Reason
		} else {
			for _, entry := range ceiling.MoneyCeilings {
				if entry.Reason != "" {
					ceiling.MoneyReason = entry.Reason
					break
				}
			}
		}
		if ceiling.MoneyReason != "" {
			out.Completeness = "partial"
		}
		if ceiling.Rule == nil && ceiling.TimeRule == nil && ceiling.MoneyRule == nil && len(ceiling.MoneyCeilings) == 0 {
			if ceiling.TimeReason == "" && ceiling.MoneyReason == "" {
				ceiling.Reason = "No request ceiling is configured for this exact account, route, model, and billing lane."
			}
			out.Ceilings = append(out.Ceilings, ceiling)
			continue
		}
		if ceiling.Rule != nil {
			if a.policy == nil {
				ceiling.Reason = "Usage policy authority is unavailable."
				out.Completeness = "partial"
			} else {
				// The row counts the rule's current period (seam.CeilingPeriodAt).
				summary, summaryErr := a.policy.PolicySummary(ctx, ceiling.Rule.PeriodQuery(asOf))
				if summaryErr != nil {
					ceiling.Reason = "Usage for this ceiling is unavailable: " + summaryErr.Error()
					out.Completeness = "partial"
				} else {
					ceiling.Summary = &summary
				}
			}
		}
		out.Ceilings = append(out.Ceilings, ceiling)
	}
	if len(out.Ceilings) == 0 && out.Reason == "" {
		out.Reason = emptyCeilingsReason(view.Accounts)
		a.log.Debug("alerts ceilings empty", "module", "alerts", "config_revision", view.Revision, "accounts", len(view.Accounts), "reason", out.Reason)
	}
	return out, nil
}
func (a *Authority) Apply(ctx context.Context, cmd seam.AlertPreferenceCommand) (seam.AlertApplyReceipt, error) {
	if a == nil || a.store == nil {
		return seam.AlertApplyReceipt{}, fmt.Errorf("alerts: host authority unavailable")
	}
	if cmd.Channel == seam.AlertOSToast && (a.toast == nil || !a.toast.Available()) {
		if reason := sinkReason(a.toast); reason != "" {
			return seam.AlertApplyReceipt{}, fmt.Errorf("alerts: os_toast delivery is unavailable: %s", reason)
		}
		return seam.AlertApplyReceipt{}, fmt.Errorf("alerts: os_toast delivery is unavailable: no host sink is registered")
	}
	if cmd.Channel == seam.AlertDiscord {
		if capability := a.discordCapability(ctx); !capability.Supported {
			return seam.AlertApplyReceipt{}, fmt.Errorf("alerts: discord delivery is unavailable: %s", capability.Reason)
		}
	}
	if cmd.Channel == seam.AlertInApp && !a.inApp {
		return seam.AlertApplyReceipt{}, fmt.Errorf("alerts: in_app delivery is unavailable: no retained-event consumer is registered")
	}
	if cmd.Channel == seam.AlertBadge && (a.badge == nil || !a.badge.Available()) {
		if reason := sinkReason(a.badge); reason != "" {
			return seam.AlertApplyReceipt{}, fmt.Errorf("alerts: badge delivery is unavailable: %s", reason)
		}
		return seam.AlertApplyReceipt{}, fmt.Errorf("alerts: badge delivery is unavailable: no native taskbar or application sink is registered")
	}
	return a.store.Apply(ctx, cmd)
}
func sameScope(a, b seam.RequestLimitScope) bool {
	return a == b
}

var _ seam.AlertsAuthority = (*Authority)(nil)

// emptyCeilingsReason says why the ceilings table has no row when every target
// was read: no provider is set up, or none has reported a model yet.
func emptyCeilingsReason(accounts []seam.ConfigAccount) string {
	for _, account := range accounts {
		if account.Enabled {
			return "No connected provider has reported a model yet."
		}
	}
	return "No provider is connected yet."
}

func inAppReason(available bool) string {
	if available {
		return "The application reads retained events and announces new enabled notifications."
	}
	return "No in-app notification consumer is registered."
}
func taskbarReason(sender TaskbarBadgeSender) string {
	if reason := sinkReason(sender); reason != "" {
		return reason
	}
	if sender != nil && sender.Available() {
		return "Current waiting state is sent to this window's native taskbar badge."
	}
	return "The badge is not available on this computer yet."
}
