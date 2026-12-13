// ported from the earlier implementation
// ported 2026-09-21
// seam adaptation: the eight non-core relation name constants (Amends,
// Contradicts, DuplicateOf, Implements, DependsOn, Resolves, CausedBy,
// PartOf) are not redeclared here — they already exist as typed
// RelationType constants in types.go, declared once by the Store owner
// — so this file imports them rather than restating the
// literals. Everything else ports unchanged.
// divergences: this table is the single frozen, read-only definition of
// relation policy; it owns no durable bytes, has no mutation command and
// carries no receipt. The authority-maintenance owner's
// exclusion stage imports this table rather than keeping a second copy.
package palace

import "fmt"

// RelationDirection describes how a relation is presented from its two
// endpoints. Directed relations have an inverse presentation name; symmetric
// relations use the same name from either endpoint.
type RelationDirection string

const (
	RelationDirectionDirected  RelationDirection = "directed"
	RelationDirectionSymmetric RelationDirection = "symmetric"
)

// RelationStatus controls whether a relation type is available to callers
// that write graph edges. Inactive types remain registered so callers can
// recognize them and report a gated relation rather than an unknown one.
type RelationStatus string

const (
	RelationStatusActive   RelationStatus = "active"
	RelationStatusInactive RelationStatus = "inactive"
)

// RelationClassification describes how an active relation affects
// authority-aware retrieval.
type RelationClassification string

const (
	RelationClassificationExclusionary RelationClassification = "exclusionary"
	RelationClassificationAnnotative   RelationClassification = "annotative"
	RelationClassificationNeutral      RelationClassification = "neutral"
)

// RelationTypeDefinition is the complete policy row for one relation type.
// The registry below is the single source of truth for these properties.
type RelationTypeDefinition struct {
	Type           string
	Direction      RelationDirection
	Inverse        string
	Symmetric      bool
	Classification RelationClassification
	Status         RelationStatus
	QueryBehavior  string
}

// relationTypeRegistry is ordered deliberately. The order is the stable
// presentation order for enumeration; lookup is derived from this table so
// relation policy is not duplicated in switch statements or separate sets.
// The type names come from types.go's RelationType constants.
var relationTypeRegistry = [...]RelationTypeDefinition{
	{
		Type:           RelationSupersedes,
		Direction:      RelationDirectionDirected,
		Inverse:        "superseded_by",
		Classification: RelationClassificationExclusionary,
		Status:         RelationStatusActive,
		QueryBehavior:  "Exclusionary replacement; the target leaves the search candidate pool. Query both source and target sides.",
	},
	{
		Type:           RelationAmends,
		Direction:      RelationDirectionDirected,
		Inverse:        "amended_by",
		Classification: RelationClassificationAnnotative,
		Status:         RelationStatusActive,
		QueryBehavior:  "Annotative revision; the base stays live and the amendment is bundled. Query both source and target sides.",
	},
	{
		Type:           RelationContradicts,
		Direction:      RelationDirectionSymmetric,
		Symmetric:      true,
		Classification: RelationClassificationAnnotative,
		Status:         RelationStatusActive,
		QueryBehavior:  "Annotative conflict; both sides stay live in a conflict bundle; never pick a winner.",
	},
	{
		Type:           RelationDuplicateOf,
		Direction:      RelationDirectionDirected,
		Inverse:        "has_duplicate",
		Classification: RelationClassificationExclusionary,
		Status:         RelationStatusActive,
		QueryBehavior:  "Exclusionary deduplication; the target leaves the search candidate pool. Query canonical and duplicate sides.",
	},
	{
		Type:           RelationOccurrenceOf,
		Direction:      RelationDirectionDirected,
		Inverse:        "has_occurrence",
		Classification: RelationClassificationNeutral,
		Status:         RelationStatusActive,
		QueryBehavior:  "Promotive: the source is one occurrence of the target ur-memory. Both stay searchable; a matching occurrence is shown as its ur-memory, which ranks higher the more recent occurrences point at it.",
	},
	{
		Type:           RelationRelatesTo,
		Direction:      RelationDirectionSymmetric,
		Symmetric:      true,
		Classification: RelationClassificationNeutral,
		Status:         RelationStatusActive,
		QueryBehavior:  "Neutral contextual link; both sides stay live and it does not participate in authority resolution.",
	},
	{
		Type:           RelationDerivedFrom,
		Direction:      RelationDirectionDirected,
		Inverse:        "derives",
		Classification: RelationClassificationNeutral,
		Status:         RelationStatusInactive,
		QueryBehavior:  "Inactive until the relation write/query gate is enabled.",
	},
	{
		Type:           RelationImplements,
		Direction:      RelationDirectionDirected,
		Inverse:        "implemented_by",
		Classification: RelationClassificationNeutral,
		Status:         RelationStatusInactive,
		QueryBehavior:  "Inactive until the relation write/query gate is enabled.",
	},
	{
		Type:           RelationDependsOn,
		Direction:      RelationDirectionDirected,
		Inverse:        "dependency_of",
		Classification: RelationClassificationNeutral,
		Status:         RelationStatusInactive,
		QueryBehavior:  "Inactive until the relation write/query gate is enabled.",
	},
	{
		Type:           RelationResolves,
		Direction:      RelationDirectionDirected,
		Inverse:        "resolved_by",
		Classification: RelationClassificationNeutral,
		Status:         RelationStatusInactive,
		QueryBehavior:  "Inactive until the relation write/query gate is enabled.",
	},
	{
		Type:           RelationCausedBy,
		Direction:      RelationDirectionDirected,
		Inverse:        "causes",
		Classification: RelationClassificationNeutral,
		Status:         RelationStatusInactive,
		QueryBehavior:  "Inactive until the relation write/query gate is enabled.",
	},
	{
		Type:           RelationPartOf,
		Direction:      RelationDirectionDirected,
		Inverse:        "contains",
		Classification: RelationClassificationNeutral,
		Status:         RelationStatusInactive,
		QueryBehavior:  "Inactive until the relation write/query gate is enabled.",
	},
}

// LookupRelationType returns the complete registry row for relationType.
// The zero value is returned with an error when the name is not registered.
func LookupRelationType(relationType string) (RelationTypeDefinition, error) {
	for _, definition := range relationTypeRegistry {
		if definition.Type == relationType {
			return definition, nil
		}
	}
	return RelationTypeDefinition{}, fmt.Errorf("unknown relation type %q", relationType)
}
