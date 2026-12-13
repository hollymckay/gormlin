// ported from the earlier implementation
// ported 2026-09-21
// seam adaptation: none; ports verbatim, header only. AuthorityIntent and
// DefaultAuthorityIntent are imported from the authority-maintenance owner
// (authority_intent.go) and not redeclared; walkMaxHops comes from
// graph_path_walk.go, which ports with this same crosslink owner. The registry
// read is LookupRelationType against the frozen relation table, so
// an unlisted or newly added relation still cannot become walkable by default.
// divergences: none.
package palace

import "fmt"

// xpolDirectionPolicy is the explicit traversal policy for one relation under
// one query intent. Direction is relative to the node being expanded.
type xpolDirectionPolicy struct {
	outgoing bool
	incoming bool
}

// xpolRelationPolicy is deliberately separate from the relation registry.
// The registry says what a relation means; this table says whether a graph
// walk may use that relation. The decision code still reads the registry for
// status and classification, so an unlisted or newly-added relation cannot
// become walkable by default.
type xpolRelationPolicy struct {
	relation   string
	current    xpolDirectionPolicy
	historical xpolDirectionPolicy
}

// The first active set is the only set this policy admits. relates_to reaches
// this table only after the typed walker has filtered out derived edge
// classes, leaving the authored/manual relation surface.
var xpolRelationPolicies = [...]xpolRelationPolicy{
	{
		relation:   RelationSupersedes,
		current:    xpolDirectionPolicy{outgoing: true, incoming: true},
		historical: xpolDirectionPolicy{outgoing: true, incoming: true},
	},
	{
		relation:   RelationAmends,
		current:    xpolDirectionPolicy{outgoing: true, incoming: true},
		historical: xpolDirectionPolicy{outgoing: true, incoming: true},
	},
	{
		relation:   RelationContradicts,
		current:    xpolDirectionPolicy{outgoing: true, incoming: true},
		historical: xpolDirectionPolicy{outgoing: true, incoming: true},
	},
	{
		relation:   RelationDuplicateOf,
		current:    xpolDirectionPolicy{outgoing: true, incoming: true},
		historical: xpolDirectionPolicy{outgoing: true, incoming: true},
	},
	{
		relation:   RelationOccurrenceOf,
		current:    xpolDirectionPolicy{outgoing: true, incoming: true},
		historical: xpolDirectionPolicy{outgoing: true, incoming: true},
	},
	{
		relation:   RelationRelatesTo,
		current:    xpolDirectionPolicy{outgoing: true, incoming: true},
		historical: xpolDirectionPolicy{outgoing: true, incoming: true},
	},
}

type xpolIntentPolicy struct {
	intent    AuthorityIntent
	hopBudget int
}

// Both supported query views use the walker's maximum. The intent changes
// which registry-classified relations are admitted, not the bounded depth.
var xpolIntentPolicies = [...]xpolIntentPolicy{
	{intent: AuthorityIntentCurrent, hopBudget: walkMaxHops},
	{intent: AuthorityIntentHistorical, hopBudget: walkMaxHops},
}

const (
	xpolReasonAllowed               = "allowed_first_set_relation"
	xpolReasonUnknownIntent         = "rejected_unknown_query_intent"
	xpolReasonInvalidDirection      = "rejected_invalid_direction"
	xpolReasonUnknownRelation       = "rejected_unknown_relation"
	xpolReasonGatedRelation         = "rejected_gated_relation"
	xpolReasonOutsideFirstSet       = "rejected_outside_first_set"
	xpolReasonInvalidClassification = "rejected_invalid_registry_classification"
	xpolReasonCurrentExclusionary   = "rejected_current_exclusionary_relation"
	xpolReasonDirection             = "rejected_direction"
)

// GraphExpansionPolicy is the single relation-admission policy used by a
// typed graph walk. It contains no query evidence or ordering state: it only
// answers whether a relation/direction is walkable and reports the hop budget.
type GraphExpansionPolicy struct {
	intent AuthorityIntent
}

// GraphExpansionDecision is the explainable result for one relation and
// traversal direction. The registry classification is copied into the result
// so callers can audit the decision against the source relation definition.
type GraphExpansionDecision struct {
	RelationType   string                 `json:"relation_type"`
	Direction      EdgeDirection          `json:"direction"`
	Intent         AuthorityIntent        `json:"intent"`
	Classification RelationClassification `json:"classification,omitempty"`
	Walkable       bool                   `json:"walkable"`
	HopBudget      int                    `json:"hop_budget"`
	ReasonCode     string                 `json:"reason_code"`
	Reason         string                 `json:"reason"`
}

// NewGraphExpansionPolicy constructs a policy for an explicit authority
// query intent. An empty intent uses the existing current-view default. An
// unrecognized non-empty intent is retained and fails closed on every query.
func NewGraphExpansionPolicy(intent AuthorityIntent) GraphExpansionPolicy {
	if intent == "" {
		intent = DefaultAuthorityIntent
	}
	return GraphExpansionPolicy{intent: intent}
}

// Intent returns the effective query intent used by the policy.
func (p GraphExpansionPolicy) Intent() AuthorityIntent {
	if p.intent == "" {
		return DefaultAuthorityIntent
	}
	return p.intent
}

// HopBudget returns the bounded hop budget for this policy. An unknown query
// intent returns zero because it cannot authorize expansion.
func (p GraphExpansionPolicy) HopBudget() int {
	for _, policy := range xpolIntentPolicies {
		if policy.intent == p.Intent() {
			return policy.hopBudget
		}
	}
	return 0
}

// Decide evaluates one relation and direction against the registry and the
// explicit first-set table. Every return path has a non-empty reason.
func (p GraphExpansionPolicy) Decide(relationType string, direction EdgeDirection) GraphExpansionDecision {
	decision := GraphExpansionDecision{
		RelationType: relationType,
		Direction:    direction,
		Intent:       p.Intent(),
		HopBudget:    p.HopBudget(),
	}

	if decision.HopBudget == 0 {
		decision.ReasonCode = xpolReasonUnknownIntent
		decision.Reason = fmt.Sprintf("query intent %q is not recognized; graph expansion fails closed", decision.Intent)
		return decision
	}
	if direction != EdgeDirectionOutgoing && direction != EdgeDirectionIncoming {
		decision.ReasonCode = xpolReasonInvalidDirection
		decision.Reason = fmt.Sprintf("direction %q is not outgoing or incoming; graph expansion fails closed", direction)
		return decision
	}

	definition, err := LookupRelationType(relationType)
	if err != nil {
		decision.ReasonCode = xpolReasonUnknownRelation
		decision.Reason = fmt.Sprintf("relation %q is not registered; graph expansion fails closed", relationType)
		return decision
	}
	decision.Classification = definition.Classification
	if definition.Status != RelationStatusActive {
		decision.ReasonCode = xpolReasonGatedRelation
		decision.Reason = fmt.Sprintf("relation %q is registered but %s; the gated second set is not walkable", relationType, definition.Status)
		return decision
	}
	if !xpolValidClassification(definition.Classification) {
		decision.ReasonCode = xpolReasonInvalidClassification
		decision.Reason = fmt.Sprintf("relation %q has unrecognized registry classification %q; graph expansion fails closed", relationType, definition.Classification)
		return decision
	}

	policy, ok := xpolRelationPolicyFor(relationType)
	if !ok {
		decision.ReasonCode = xpolReasonOutsideFirstSet
		decision.Reason = fmt.Sprintf("relation %q is active but outside the first expansion set; graph expansion fails closed", relationType)
		return decision
	}
	if decision.Intent == AuthorityIntentCurrent &&
		definition.Classification == RelationClassificationExclusionary {
		decision.ReasonCode = xpolReasonCurrentExclusionary
		decision.Reason = fmt.Sprintf("relation %q is registry-classified exclusionary; current intent does not reintroduce excluded nodes", relationType)
		return decision
	}

	directions := policy.historical
	if decision.Intent == AuthorityIntentCurrent {
		directions = policy.current
	}
	allowed := direction == EdgeDirectionOutgoing && directions.outgoing ||
		direction == EdgeDirectionIncoming && directions.incoming
	if !allowed {
		decision.ReasonCode = xpolReasonDirection
		decision.Reason = fmt.Sprintf("relation %q is not walkable %s under %s intent", relationType, direction, decision.Intent)
		return decision
	}

	decision.Walkable = true
	decision.ReasonCode = xpolReasonAllowed
	decision.Reason = fmt.Sprintf("relation %q is active and %s; %s traversal is allowed under %s intent with a %d-hop budget", relationType, definition.Classification, direction, decision.Intent, decision.HopBudget)
	return decision
}

// Explain returns the human-readable reason for one policy decision.
func (p GraphExpansionPolicy) Explain(relationType string, direction EdgeDirection) string {
	return p.Decide(relationType, direction).Reason
}

// Walkable is the public admission query for callers that need only the
// boolean result. Use Decide when the reason or registry classification is
// needed.
func (p GraphExpansionPolicy) Walkable(relationType string, direction EdgeDirection) bool {
	return p.Decide(relationType, direction).Walkable
}

// Decisions returns both direction decisions for every first-set relation in
// stable table order. It is useful for an audit surface that must show both
// admitted and rejected relations rather than only the ones traversed.
func (p GraphExpansionPolicy) Decisions() []GraphExpansionDecision {
	decisions := make([]GraphExpansionDecision, 0, len(xpolRelationPolicies)*2)
	for _, policy := range xpolRelationPolicies {
		decisions = append(decisions,
			p.Decide(policy.relation, EdgeDirectionOutgoing),
			p.Decide(policy.relation, EdgeDirectionIncoming),
		)
	}
	return decisions
}

func xpolRelationPolicyFor(relationType string) (xpolRelationPolicy, bool) {
	for _, policy := range xpolRelationPolicies {
		if policy.relation == relationType {
			return policy, true
		}
	}
	return xpolRelationPolicy{}, false
}

func xpolValidClassification(classification RelationClassification) bool {
	switch classification {
	case RelationClassificationExclusionary, RelationClassificationAnnotative, RelationClassificationNeutral:
		return true
	default:
		return false
	}
}
