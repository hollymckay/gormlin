package bridge

import (
	"context"
	"math/big"
	"time"

	"github.com/jeffpierce/gormlin/internal/seam"
)

func projectedPlanCredit(ctx context.Context, reader seam.UsageReader, valuator seam.UsageValuator,
	account seam.ProviderTopologyAccount, now time.Time) *seam.PlanCreditProjection {
	credit := planCreditAmount(account)
	if account.PlanCreditPlan == "" || account.PlanCreditPlan == seam.PlanCreditFree || credit == "" {
		return nil
	}
	out := &seam.PlanCreditProjection{Plan: account.PlanCreditPlan, CreditAmount: credit, Currency: "USD",
		EstimatedSpend: "", Coverage: seam.UsageValuationUnavailable, Reason: "period_estimate_unavailable"}
	if account.PlanCreditBillingDay == nil || *account.PlanCreditBillingDay < 1 || *account.PlanCreditBillingDay > 31 {
		out.Reason = "billing_day_not_set"
		return out
	}
	day := *account.PlanCreditBillingDay
	out.BillingDay = &day
	periodStart, resetAt := billingPeriod(now, day)
	out.PeriodStart, out.ResetAt, out.PeriodEnd = &periodStart, &resetAt, &now
	if reader == nil || valuator == nil {
		return out
	}
	filter := seam.UsageFilter{AccountID: seam.OpaqueID(account.ID)}
	q := seam.UsageSummaryRequest{WindowStart: out.PeriodStart, WindowEnd: &now, Filter: filter, Limit: 1}
	missing := 0
	var window *seam.UsageWindowValuation
	var reason string
	if prices, ok := reader.(seam.UsagePlanCreditCapturer); ok {
		window = &seam.UsageWindowValuation{}
		window.Models, out.AttemptCount, missing, reason = prices.CapturePlanCredit(ctx, q, valuator, buildUsageWindowValuation)
		finishUsageTotal(window, seam.PricingEstimatedAPI)
	} else {
		captured, coherent, readErr := captureUsageSummary(ctx, reader, q)
		if readErr == nil && !coherent {
			out.Reason = "coherent_usage_capture_unavailable"
			return out
		}
		if readErr != nil {
			out.Reason = "period_usage_unavailable"
			return out
		}
		out.AttemptCount = captured.Summary.Totals.Attempts
		window, reason = buildUsageWindowValuation(ctx, valuator, captured.Attempts)
	}
	if reason != "" {
		out.Reason = reason
		return out
	}
	if out.AttemptCount == 0 {
		out.EstimatedSpend, out.Coverage, out.Reason = "0", "complete", ""
		out.State = planCreditState(out.EstimatedSpend, out.CreditAmount)
		return out
	}
	if missing > 0 {
		out.UnpricedAttempts = missing
		out.Reason = "period_usage_unavailable"
	}
	if window == nil || window.EstimatedAPICost == nil {
		return out
	}
	total := window.EstimatedAPICost
	out.UnpricedAttempts = total.UnpricedAttempts + missing
	out.Coverage = seam.PlanCreditCoverage(total.Coverage)
	if total.ValuedAttempts > 0 {
		out.EstimatedSpend = total.ValuedSubtotal
	}
	if missing > 0 {
		out.Reason = "period_usage_unavailable"
		out.Coverage = "partial"
	} else if total.Coverage == "complete" {
		out.Reason = ""
	} else if total.AttemptCount == 0 {
		out.Reason = "no_priced_attempts"
	}
	if out.EstimatedSpend != "" {
		out.State = planCreditState(out.EstimatedSpend, out.CreditAmount)
	}
	return out
}

func planCreditAmount(account seam.ProviderTopologyAccount) string {
	switch account.PlanCreditPlan {
	case seam.PlanCreditPro:
		return "60"
	case seam.PlanCreditMax:
		return "300"
	case seam.PlanCreditTeam:
		return "1000"
	case seam.PlanCreditCustom:
		return account.PlanCreditCustomAmount
	default:
		return ""
	}
}

func projectPlanCredits(ctx context.Context, reader seam.UsageReader, valuator seam.UsageValuator,
	accounts []seam.ProviderTopologyAccount, now time.Time) []seam.UsagePlanCredit {
	credits := make([]seam.UsagePlanCredit, 0)
	for _, account := range accounts {
		projection := projectedPlanCredit(ctx, reader, valuator, account, now)
		if projection != nil {
			credits = append(credits, seam.UsagePlanCredit{AccountID: account.ID, PlanCredit: *projection})
		}
	}
	return credits
}

func enrichTopologyPlanCredits(ctx context.Context, reader seam.UsageReader, valuator seam.UsageValuator,
	accounts []seam.ProviderTopologyAccount, now time.Time) {
	for i := range accounts {
		accounts[i].PlanCredit = projectedPlanCredit(ctx, reader, valuator, accounts[i], now)
	}
}

func billingPeriod(now time.Time, day int) (time.Time, time.Time) {
	local := now.In(time.Local)
	year, month, date := local.Date()
	startYear, startMonth := year, month
	if date < clampBillingDay(year, month, day) {
		startMonth--
		if startMonth < time.January {
			startMonth, startYear = time.December, startYear-1
		}
	}
	startDay := clampBillingDay(startYear, startMonth, day)
	start := time.Date(startYear, startMonth, startDay, 0, 0, 0, 0, time.Local)
	resetYear, resetMonth := startYear, startMonth+1
	if resetMonth > time.December {
		resetMonth, resetYear = time.January, resetYear+1
	}
	reset := time.Date(resetYear, resetMonth, clampBillingDay(resetYear, resetMonth, day), 0, 0, 0, 0, time.Local)
	return start, reset
}

func clampBillingDay(year int, month time.Month, day int) int {
	last := time.Date(year, month+1, 0, 0, 0, 0, 0, time.Local).Day()
	if day > last {
		return last
	}
	return day
}

func planCreditState(spend, credit string) seam.PlanCreditState {
	spendValue, okSpend := new(big.Rat).SetString(spend)
	creditValue, okCredit := new(big.Rat).SetString(credit)
	if !okSpend || !okCredit {
		return "normal"
	}
	if spendValue.Cmp(creditValue) >= 0 {
		return "over_credit"
	}
	if new(big.Rat).Mul(spendValue, big.NewRat(10, 1)).Cmp(new(big.Rat).Mul(creditValue, big.NewRat(9, 1))) >= 0 {
		return "warning"
	}
	return "normal"
}
