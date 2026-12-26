package goalruntime

import (
	"fmt"
	"math/big"
	"sort"

	"github.com/jeffpierce/gormlin/internal/providerconfig"
	"github.com/jeffpierce/gormlin/internal/seam"
)

func spendSummaries(attempts []seam.GoalAttemptAccounting, hasUnallocated bool) []seam.GoalSpendAccounting {
	return []seam.GoalSpendAccounting{
		sumEstimateKind("api_equivalent", attempts, hasUnallocated),
		sumEstimateKind("estimated_api_cost", attempts, hasUnallocated),
		{Kind: "actual_billed_cost", Coverage: "unavailable", Reason: "matching provider billing evidence is not composed", EstimateIDs: []seam.OpaqueID{}},
	}
}

func sumEstimateKind(kind string, attempts []seam.GoalAttemptAccounting, hasUnallocated bool) seam.GoalSpendAccounting {
	out := seam.GoalSpendAccounting{Kind: kind, Coverage: "unavailable", EstimateIDs: []seam.OpaqueID{}}
	var total big.Rat
	hasAmount, complete, relevant := false, !hasUnallocated, false
	allNoEffect := true
	currencyConflict := false
	unpriced := 0
	currency := ""
	vendors := make(map[string]bool)
	for _, attempt := range attempts {
		applicable, uncertain := estimateApplicability(kind, attempt)
		if !applicable && !uncertain {
			continue
		}
		relevant = true
		if attempt.NoEffectQualified {
			continue
		}
		if uncertain || attempt.Coverage != "complete" {
			complete = false
		}
		allNoEffect = false
		priced := false
		for _, valuation := range attempt.Valuations {
			if valuation.Kind != kind || valuation.Estimate == nil {
				continue
			}
			estimate := valuation.Estimate
			out.EstimateIDs = append(out.EstimateIDs, estimate.EstimateID)
			// An estimate has no currency when nothing in it could be priced:
			// it adds nothing to the sum and conflicts with no other currency.
			if estimate.Currency == nil || *estimate.Currency == "" {
				continue
			}
			priced = true
			if currency == "" {
				currency = *estimate.Currency
			} else if currency != *estimate.Currency {
				complete = false
				currencyConflict = true
			}
			amount := estimate.ValuedSubtotal
			if amount == nil {
				amount = estimate.Amount
			}
			if amount != nil {
				value, ok := new(big.Rat).SetString(*amount)
				if ok && value.Sign() >= 0 {
					total.Add(&total, value)
					hasAmount = true
				} else {
					complete = false
				}
			}
			if estimate.Coverage != "complete" || estimate.Amount == nil {
				complete = false
			}
		}
		if !priced {
			complete = false
			unpriced++
		} else if attempt.VendorID != "" {
			vendors[attempt.VendorID] = true
		}
	}
	for vendor := range vendors {
		out.VendorIDs = append(out.VendorIDs, vendor)
	}
	sort.Strings(out.VendorIDs)
	if !relevant {
		if hasUnallocated {
			out.Coverage, out.Reason = "partial", "unallocated usage could include attempts relevant to this estimate"
		} else {
			out.Coverage, out.Reason = "not_applicable", "no attributed attempts use this billing class"
		}
		return out
	}
	if currencyConflict {
		out.Coverage = "unavailable"
		out.Reason = "estimate amounts cannot be combined without one exact currency"
		return out
	}
	if complete && allNoEffect {
		zero := "0"
		out.Amount, out.ValuedSubtotal, out.Coverage = &zero, &zero, "complete"
		return out
	}
	if hasAmount {
		subtotal := exactDecimal(&total)
		out.ValuedSubtotal = &subtotal
	}
	out.Currency = currency
	if complete && hasAmount {
		amount := exactDecimal(&total)
		out.Amount = &amount
		out.Coverage = "complete"
		out.Reason = ""
	} else {
		out.Coverage = "partial"
		out.Reason = "one or more attributed attempts lack a complete immutable estimate"
		if unpriced > 0 {
			out.Reason = fmt.Sprintf("requests without a price, not in this amount: %d", unpriced)
		}
	}
	return out
}

func estimateApplicability(kind string, attempt seam.GoalAttemptAccounting) (applicable, uncertain bool) {
	switch attempt.IntendedClass {
	case providerconfig.BillingSubscription:
		switch kind {
		case "api_equivalent":
			return true, false
		case "estimated_api_cost":
			if ollamaPricingVendor(attempt.VendorID) {
				return true, false
			}
			if attempt.VendorID == "" {
				return false, true
			}
		}
	case providerconfig.BillingMeteredAPI:
		return kind == "estimated_api_cost", false
	case providerconfig.BillingLocal:
		if kind != "estimated_api_cost" {
			return false, false
		}
		if attempt.VendorID == "" {
			return false, true
		}
		return ollamaPricingVendor(attempt.VendorID), false
	default:
		// Missing or unrecognized billing identity cannot prove that a
		// potentially chargeable attempt is irrelevant to this estimate.
		return true, true
	}
	return false, false
}

func ollamaPricingVendor(vendor string) bool {
	source, ok := seam.PricingSourceVendorID(vendor)
	return ok && source == seam.PricingSourceOllama
}

func exactDecimal(value *big.Rat) string {
	den := new(big.Int).Set(value.Denom())
	two, five := big.NewInt(2), big.NewInt(5)
	countTwo, countFive := 0, 0
	rem := new(big.Int)
	for {
		q := new(big.Int)
		q.QuoRem(den, two, rem)
		if rem.Sign() != 0 {
			break
		}
		den = q
		countTwo++
	}
	for {
		q := new(big.Int)
		q.QuoRem(den, five, rem)
		if rem.Sign() != 0 {
			break
		}
		den = q
		countFive++
	}
	if den.Cmp(big.NewInt(1)) != 0 {
		return value.RatString()
	}
	scale := countTwo
	if countFive > scale {
		scale = countFive
	}
	scaled := new(big.Int).Set(value.Num())
	if scale > countTwo {
		scaled.Mul(scaled, new(big.Int).Exp(two, big.NewInt(int64(scale-countTwo)), nil))
	}
	if scale > countFive {
		scaled.Mul(scaled, new(big.Int).Exp(five, big.NewInt(int64(scale-countFive)), nil))
	}
	negative := scaled.Sign() < 0
	digits := new(big.Int).Abs(scaled).String()
	for len(digits) <= scale {
		digits = "0" + digits
	}
	if scale > 0 {
		digits = digits[:len(digits)-scale] + "." + digits[len(digits)-scale:]
	}
	if scale > 0 {
		for len(digits) > 0 && digits[len(digits)-1] == '0' {
			digits = digits[:len(digits)-1]
		}
		if len(digits) > 0 && digits[len(digits)-1] == '.' {
			digits = digits[:len(digits)-1]
		}
	}
	if negative {
		return "-" + digits
	}
	return digits
}
