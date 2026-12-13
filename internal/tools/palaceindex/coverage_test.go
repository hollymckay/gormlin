package palaceindex

// coverage_test.go — Gormlin-native; nothing ported. The `coverage` read action
// the index-coverage wire shape gives this family.
// What is asserted here is the wire contract a caller depends on: the field
// partition between the four run actions and the read, the bound on sample_limit,
// the default this leaf does NOT restate, and that an unwired projection refuses
// the one action rather than the whole family.

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"testing"

	"github.com/jeffpierce/gormlin/internal/seam"
	"github.com/jeffpierce/gormlin/internal/tools"
)

type stubCoverage struct {
	seen  seam.PalaceIndexCoverageQuery
	calls int
}

func (s *stubCoverage) ReadIndexCoverage(_ context.Context,
	q seam.PalaceIndexCoverageQuery) (seam.PalaceIndexCoverageReply, error) {
	s.seen, s.calls = q, s.calls+1
	return seam.PalaceIndexCoverageReply{Database: q.Database, State: "ready", Memories: 41, Embedded: 29, Missing: 8}, nil
}

// stubIndex satisfies the run half so the family mounts; coverage never touches it.
type stubIndex struct{}

func (stubIndex) StartIndex(context.Context, seam.PalaceIndexStart) (seam.PalaceIndexRun, error) {
	return seam.PalaceIndexRun{}, nil
}
func (stubIndex) ReadIndex(context.Context, seam.PalaceIndexQuery) (seam.PalaceIndexStatus, error) {
	return seam.PalaceIndexStatus{}, nil
}
func (stubIndex) ControlIndex(context.Context, seam.PalaceIndexControl) (seam.PalaceIndexRun, error) {
	return seam.PalaceIndexRun{}, nil
}

func call(t *testing.T, coverage seam.PalaceIndexCoverageService, args string) (tools.ToolResult, error) {
	t.Helper()
	return Handler(stubIndex{}, coverage)(context.Background(),
		tools.ToolCall{Arguments: json.RawMessage(args)})
}

func TestCoverageCarriesTheQueryAndReturnsTheReplyVerbatim(t *testing.T) {
	stub := &stubCoverage{}
	result, err := call(t, stub, `{"action":"coverage","database":"fixture","freshness":"current","sample_limit":10}`)
	if err != nil {
		t.Fatalf("coverage refused: %v", err)
	}
	if stub.seen.Database != "fixture" || stub.seen.Freshness != "current" || stub.seen.SampleLimit != 10 {
		t.Fatalf("query not carried through: %+v", stub.seen)
	}
	body := result.Content
	// The counts travel verbatim.
	for _, want := range []string{`"memories":41`, `"embedded":29`, `"missing":8`} {
		if !strings.Contains(body, want) {
			t.Errorf("result is missing %s: %s", want, body)
		}
	}
}

// An absent freshness travels as the empty string so the projection applies its own
// documented default (stamped). This leaf must not invent the word here: two
// spellings of one default is how they drift apart.
func TestAbsentFreshnessIsNotFilledInByThisLeaf(t *testing.T) {
	stub := &stubCoverage{}
	if _, err := call(t, stub, `{"action":"coverage","database":"fixture"}`); err != nil {
		t.Fatalf("coverage refused: %v", err)
	}
	if stub.seen.Freshness != "" || stub.seen.SampleLimit != 0 {
		t.Fatalf("this leaf filled in a default: %+v", stub.seen)
	}
}

func TestCoverageRefusesRunFieldsAndRunActionsRefuseCoverageFields(t *testing.T) {
	cases := map[string]string{
		"coverage with command_id":     `{"action":"coverage","database":"d","command_id":"c1"}`,
		"coverage with run_id":         `{"action":"coverage","database":"d","run_id":"r1"}`,
		"coverage with mode":           `{"action":"coverage","database":"d","mode":"all"}`,
		"coverage with archive":        `{"action":"coverage","database":"d","archive":"all"}`,
		"coverage with issue_offset":   `{"action":"coverage","database":"d","issue_offset":0}`,
		"status with sample_limit":     `{"action":"status","database":"d","sample_limit":10}`,
		"status with freshness":        `{"action":"status","database":"d","freshness":"current"}`,
		"start with freshness":         `{"action":"start","database":"d","command_id":"c1","freshness":"stamped"}`,
		"sample_limit above the bound": `{"action":"coverage","database":"d","sample_limit":101}`,
		"sample_limit below zero":      `{"action":"coverage","database":"d","sample_limit":-1}`,
		"unknown freshness":            `{"action":"coverage","database":"d","freshness":"latest"}`,
		"blank database":               `{"action":"coverage","database":""}`,
	}
	for name, args := range cases {
		stub := &stubCoverage{}
		_, err := call(t, stub, args)
		if err == nil {
			t.Errorf("%s: accepted; want a refusal", name)
			continue
		}
		var typed *Error
		if !errors.As(err, &typed) || typed.Code != seam.CodeProtocolUnqualified {
			t.Errorf("%s: refused with %v; want ERR-PROTOCOL-UNQUALIFIED", name, err)
		}
		if stub.calls != 0 {
			t.Errorf("%s: reached the projection before being refused", name)
		}
	}
}

// A nil projection degrades the one action, with its own cause, and leaves the four
// run actions working: they are separate authorities.
func TestUnwiredCoverageRefusesOnlyTheCoverageAction(t *testing.T) {
	_, err := call(t, nil, `{"action":"coverage","database":"fixture"}`)
	if err == nil {
		t.Fatal("an unwired coverage projection accepted the call")
	}
	var typed *Error
	if !errors.As(err, &typed) || typed.Code != seam.CodeRouteUnavailable {
		t.Fatalf("refused with %v; want ERR-ROUTE-UNAVAILABLE", err)
	}
	if _, err := call(t, nil, `{"action":"status","database":"fixture"}`); err != nil {
		t.Fatalf("status broke when coverage was unwired: %v", err)
	}
}

func TestCoverageIsInTheAdvertisedSchemaAndDescription(t *testing.T) {
	def := Definition()
	var schema struct {
		Properties struct {
			Action struct {
				Enum []string `json:"enum"`
			} `json:"action"`
			SampleLimit struct {
				Minimum *int `json:"minimum"`
				Maximum *int `json:"maximum"`
			} `json:"sample_limit"`
		} `json:"properties"`
	}
	if err := json.Unmarshal(def.InputSchema, &schema); err != nil {
		t.Fatalf("the advertised schema is not valid JSON: %v", err)
	}
	found := false
	for _, action := range schema.Properties.Action.Enum {
		if action == "coverage" {
			found = true
		}
	}
	if !found {
		t.Errorf("coverage is callable but absent from the advertised action enum %v", schema.Properties.Action.Enum)
	}
	if schema.Properties.SampleLimit.Minimum == nil || *schema.Properties.SampleLimit.Minimum != 0 ||
		schema.Properties.SampleLimit.Maximum == nil || *schema.Properties.SampleLimit.Maximum != 100 {
		t.Errorf("the advertised sample_limit bound is not 0..100: %+v", schema.Properties.SampleLimit)
	}
	if !strings.Contains(def.Description, "coverage") {
		t.Error("the tool description does not mention the coverage action")
	}
}

func (stubIndex) EstimateIndex(context.Context, seam.PalaceIndexEstimateQuery) (seam.PalaceIndexEstimate, error) {
	return seam.PalaceIndexEstimate{}, nil
}
