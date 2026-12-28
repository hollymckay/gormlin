package onboardinglocal

import (
	"errors"
	"fmt"

	"github.com/jeffpierce/gormlin/internal/seam"
)

const maxSetupResources = 128

// setupResource is host-only evidence, never an authority to reopen an OS
// handle or delete a path after restart.
type setupResource struct {
	ID              string                `json:"resource_id"`
	Kind            string                `json:"kind"`
	Root            string                `json:"root,omitempty"`
	Path            string                `json:"path,omitempty"`
	Related         string                `json:"related_resource_id,omitempty"`
	State           string                `json:"state"`
	Identity        setupResourceIdentity `json:"identity,omitempty"`
	RecoveryCommand string                `json:"recovery_command,omitempty"`
	RecoveryVersion string                `json:"recovery_version,omitempty"`
	RecoveryState   string                `json:"recovery_state,omitempty"`
}

type setupResourceIdentity struct {
	Filesystem string                    `json:"filesystem,omitempty"`
	Mount      string                    `json:"mount,omitempty"`
	Process    *seam.HostProcessIdentity `json:"process,omitempty"`
	Provenance string                    `json:"provenance,omitempty"`
}

func (m *Manager) reserveSetupResource(op *operation, kind, root, path, related string) (string, error) {
	if op == nil || op.kind != "embedding_setup" {
		return "", nil
	}
	if kind == "" || len(kind) > 64 || len(root) > 4096 || len(path) > 4096 || len(related) > 64 {
		return "", errors.New("setup resource identity exceeds its bounds")
	}
	// setupPersistError is also set while a write is still under way. Saving once
	// more waits for that write, and fails only when a write really failed.
	m.mu.Lock()
	unsaved := op.setupPersistError
	m.mu.Unlock()
	if unsaved {
		if err := m.persistSetup(op); err != nil {
			return "", err
		}
	}
	m.mu.Lock()
	if op.setupPersistError || op.setupAggregateFence != nil || len(op.setupResources) >= maxSetupResources {
		m.mu.Unlock()
		return "", &Error{Cause: "setup_resource_unavailable", Message: "Setup resource evidence cannot be retained."}
	}
	id := fmt.Sprintf("resource-%d", len(op.setupResources)+1)
	op.setupResources = append(op.setupResources, setupResource{ID: id, Kind: kind, Root: root, Path: path, Related: related, State: "reserved"})
	op.setupResourceRevision++
	m.bumpSetupProjection()
	m.mu.Unlock()
	if err := m.persistSetup(op); err != nil {
		return "", err
	}
	return id, nil
}

func (m *Manager) observeSetupResource(op *operation, id string, identity setupResourceIdentity) error {
	if op == nil || op.kind != "embedding_setup" {
		return nil
	}
	if len(identity.Filesystem) > 512 || len(identity.Mount) > 512 {
		return errors.New("setup resource identity exceeds its bounds")
	}
	return m.updateSetupResource(op, id, "observed", &identity)
}

func (m *Manager) settleSetupResource(op *operation, id, state string) error {
	if op == nil || op.kind != "embedding_setup" {
		return nil
	}
	if state != "released" && state != "not_created" && state != "unconfirmed" {
		return errors.New("invalid setup resource outcome")
	}
	return m.updateSetupResource(op, id, state, nil)
}

func (m *Manager) settleSetupResourcePath(op *operation, path, state string) error {
	if op == nil || op.kind != "embedding_setup" {
		return nil
	}
	m.mu.Lock()
	id := ""
	for _, resource := range op.setupResources {
		if resource.Path != path || resource.Kind == "macos_mount" || resource.State == "released" || resource.State == "not_created" {
			continue
		}
		if id != "" {
			m.mu.Unlock()
			return errors.New("setup resource path is ambiguous")
		}
		id = resource.ID
	}
	m.mu.Unlock()
	if id == "" {
		return errors.New("setup resource path is unavailable")
	}
	return m.settleSetupResource(op, id, state)
}

// setupResourcePathIdentity only qualifies a live owner's persisted evidence;
// the caller must independently compare the current filesystem incarnation.
func (m *Manager) setupResourcePathIdentity(op *operation, path string) (string, string, error) {
	if op == nil || op.kind != "embedding_setup" {
		return "", "", nil
	}
	m.setupMu.Lock()
	defer m.setupMu.Unlock()
	m.mu.Lock()
	defer m.mu.Unlock()
	if op.setupPersistError || op.setupResourcePersisted != op.setupResourceRevision {
		return "", "", errors.New("setup resource persistence is unconfirmed")
	}
	var found *setupResource
	for i := range op.setupResources {
		resource := &op.setupResources[i]
		if resource.Path != path || resource.Kind == "macos_mount" || resource.State == "released" || resource.State == "not_created" {
			continue
		}
		if found != nil {
			return "", "", errors.New("setup resource path is ambiguous")
		}
		found = resource
	}
	if found == nil || found.State != "observed" || found.Identity.Filesystem == "" {
		return "", "", errors.New("setup resource identity is unconfirmed")
	}
	return found.ID, found.Identity.Filesystem, nil
}

func (m *Manager) updateSetupResource(op *operation, id, state string, identity *setupResourceIdentity) error {
	if op == nil {
		return errors.New("setup resource owner unavailable")
	}
	m.mu.Lock()
	if op.setupAggregateFence != nil {
		m.mu.Unlock()
		return errors.New("setup cleanup is being confirmed")
	}
	found := false
	for i := range op.setupResources {
		if op.setupResources[i].ID == id {
			resource := &op.setupResources[i]
			if resource.State == "released" || resource.State == "not_created" {
				break
			}
			resource.State = state
			if identity != nil {
				resource.Identity = *identity
			}
			op.setupResourceRevision++
			m.bumpSetupProjection()
			found = true
			break
		}
	}
	m.mu.Unlock()
	if !found {
		return errors.New("setup resource is unavailable or settled")
	}
	return m.persistSetup(op)
}
