package palace

// whiff_gate_margin_test.go — Gormlin-native; nothing ported. The earlier
// margin gate had one score scale and therefore no per-arm case to test; its
// cross-arm behavior is the behavior that was replaced. Reference only: the
// earlier margin fixtures live in its
// whiff_anchor_margin_contract_test.go, whose two-candidate ambiguity case
// now tests exact ties under the project lead's approved rule.
//
// This file is the targeted regression support for the rule that the
// margin comparison in whiff_gate_margin.go compares candidates within the same
// arm only; no cross-arm margin exists in v1.

import (
	"errors"

	"net/http"
	"testing"
)

type whiffDenyNetwork struct{}

func (whiffDenyNetwork) RoundTrip(*http.Request) (*http.Response, error) {
	return nil, errors.New("network forbidden in whiff fixture")
}

func denyWhiffFixtureNetwork(t *testing.T) {
	t.Helper()
	prior := http.DefaultTransport
	http.DefaultTransport = whiffDenyNetwork{}
	t.Cleanup(func() { http.DefaultTransport = prior })
}
