package conversation

import (
	"github.com/jeffpierce/gormlin/internal/config"
	"github.com/jeffpierce/gormlin/internal/seam"
)

// The producer, not the tool arguments, supplies the accepted parent facts.
// Other producer owners (e.g. a retained DAG) supply their own frozen grant.
func childAdmissionGrant(producer *WorkProducer, cmd seam.ChildCreateCommand) (*seam.OperatorGrantSnapshot, error) {
	grant := cmd.OperatorGrant
	if producer.identity.Kind == MessageWorkProducerKind {
		grant = producer.operatorGrant
		if cmd.OperatorGrant != nil {
			return nil, admissionProtocol("child_operator_grant_override", "A helper must use its parent's saved permissions.")
		}
	}
	if grant != nil && producer.identity.Kind != MessageWorkProducerKind && producer.identity.Kind != seam.DAGRunWorkProducerKind {
		return nil, admissionProtocol("child_operator_grant_owner", "This owner cannot pass operator permissions to a helper.")
	}
	if grant == nil {
		return nil, nil // A legacy owner does not acquire a new grant from live configuration.
	}
	if !grant.Valid() || grant.PrincipalID != producer.identity.PrincipalID {
		return nil, admissionProtocol("child_operator_grant_invalid", "The helper's saved permissions do not match its owner.")
	}
	return grant.Clone(), nil
}

// Honor the new child's own narrower configured tier from the first admission.
// The retained ceiling cannot rise if that agent is promoted before a retry.
func (s *Store) freezeChildOperatorCeiling(grant *seam.OperatorGrantSnapshot, standingAgent seam.OpaqueID) error {
	if grant == nil || s.standingAuthority == nil {
		return nil
	}
	snapshot := s.standingAuthority.Current()
	revision := seam.ConfigRevisionInt(int64(snapshot.Revision))
	tier, err := seam.ResolveConfiguredPermissionTier(config.GeneralSettingsForSnapshot(snapshot.Config), "", standingAgent, revision)
	if err != nil {
		return admissionProtocol("child_operator_tier_unavailable", "The helper's configured permission tier could not be read.")
	}
	grant.PermissionCeiling, err = seam.NarrowPermissionTier(grant.PermissionCeiling, tier.Tier)
	return err
}
