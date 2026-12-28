package usage

import (
	"bytes"
	"encoding/json"
	"errors"
	"math"

	"github.com/jeffpierce/gormlin/internal/seam"
)

func fields(c *seam.UsageCounters) []**int64 {
	return []**int64{&c.InputTokens, &c.OutputTokens, &c.CacheReadTokens, &c.CacheWriteTokens, &c.CacheWrite5mTokens, &c.CacheWrite1hTokens, &c.ReasoningTokens, &c.TotalTokens}
}
func zeroCounters() *seam.UsageCounters {
	c := new(seam.UsageCounters)
	for _, p := range fields(c) {
		n := int64(0)
		*p = &n
	}
	return c
}
func validateCounters(c seam.UsageCounters) error {
	for _, p := range fields(&c) {
		if *p != nil && **p < 0 {
			return errors.New("negative usage counter")
		}
	}
	return nil
}
func hasCounters(c seam.UsageCounters) bool {
	for _, p := range fields(&c) {
		if *p != nil {
			return true
		}
	}
	return false
}
func mergeCounters(old, next seam.UsageCounters) seam.UsageCounters {
	a, b := fields(&old), fields(&next)
	for i, p := range b {
		if *p != nil {
			*a[i] = *p
		}
	}
	return old
}
func subtract(total, base seam.UsageCounters) (seam.UsageCounters, bool) {
	var out seam.UsageCounters
	a, b, c := fields(&total), fields(&base), fields(&out)
	for i, p := range a {
		if *p != nil && *b[i] != nil {
			n := **p - **b[i]
			if n < 0 {
				return seam.UsageCounters{}, false
			}
			*c[i] = &n
		}
	}
	return out, true
}
func monotonic(old, next seam.UsageCounters) bool {
	a, b := fields(&old), fields(&next)
	for i, p := range a {
		if *p != nil && *b[i] != nil && **b[i] < **p {
			return false
		}
	}
	return true
}

// addCounters adds src into dst one field at a time. dst is a total owned by
// one summary, group or bucket: the first non-nil src field allocates dst's own
// int64 (never an alias of src), and each later add updates that total in place
// after the same overflow check, so a warm group costs no allocation per
// attempt. Nil stays nil for a field src never set, and an overflow returns
// before that field is written.
func addCounters(dst *seam.UsageCounters, src seam.UsageCounters) error {
	a, b := fields(dst), fields(&src)
	for i, p := range b {
		if *p == nil {
			continue
		}
		if *a[i] == nil {
			n := **p
			*a[i] = &n
			continue
		}
		if **p > math.MaxInt64-**a[i] {
			return errors.New("usage total overflow")
		}
		**a[i] += **p
	}
	return nil
}
func numericFacts(raw json.RawMessage) (json.RawMessage, error) {
	if len(raw) == 0 {
		return json.RawMessage("null"), nil
	}
	if len(raw) > 8192 {
		return nil, errors.New("usage facts exceed bound")
	}
	if !json.Valid(raw) {
		return nil, errors.New("usage facts invalid JSON")
	}
	var v any
	decoder := json.NewDecoder(bytes.NewReader(raw))
	decoder.UseNumber()
	if err := decoder.Decode(&v); err != nil {
		return nil, err
	}
	var valid func(any) bool
	valid = func(x any) bool {
		switch y := x.(type) {
		case nil, json.Number:
			return true
		case map[string]any:
			for _, z := range y {
				if !valid(z) {
					return false
				}
			}
			return true
		default:
			return false
		}
	}
	if !valid(v) {
		return nil, errors.New("usage facts must contain only numeric fields")
	}
	return json.Marshal(v)
}
