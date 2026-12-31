package dag

import (
	"errors"
	"fmt"
	"os"
	"slices"

	"github.com/jeffpierce/gormlin/internal/filestore"
	"github.com/jeffpierce/gormlin/internal/gitworktree"
	"github.com/jeffpierce/gormlin/internal/jobfiles"
	"github.com/jeffpierce/gormlin/internal/seam"
)

// A nested run can be finished, even archived, yet still depend on this
// checkout. Persist that edge BEFORE publishing the nested run, under the
// existing checkout claim. An unconfirmed create can leave an extra ID;
// only the exact retained job can prove it is still a user of this checkout.
type checkoutUsers struct {
	Key    string          `json:"checkout"`
	Ready  bool            `json:"initialized"`
	Legacy bool            `json:"legacy,omitempty"`
	Runs   []seam.OpaqueID `json:"runs"`
}

func checkoutIndexPath(key string) string {
	return "dag-recovery/checkouts/" + rawDigest([]byte(key)) + ".json"
}

func readCheckoutUsers(files *filestore.Store, key string) (checkoutUsers, error) {
	var users checkoutUsers
	err := files.ReadJSON(checkoutIndexPath(key), &users)
	if err == nil && users.Key != key {
		err = fmt.Errorf("dag: checkout index identity mismatch for %q", key)
	}
	return users, err
}

// Only provisioning a fresh checkout or offline migration may initialize
// its index. A missing index during cleanup must never authorize a removal.
func indexCheckout(files *filestore.Store, root, path string, user seam.OpaqueID, legacy bool) error {
	key := checkoutKey(root, path)
	if key == "" {
		return nil
	}
	users, err := readCheckoutUsers(files, key)
	if errors.Is(err, os.ErrNotExist) {
		users = checkoutUsers{Key: key}
	} else if err != nil {
		return err
	}
	if user == "" {
		if users.Ready {
			return nil
		}
		users.Ready, users.Legacy = true, legacy
	} else {
		if slices.Contains(users.Runs, user) {
			return nil
		}
		users.Runs = append(users.Runs, user)
	}
	return files.WriteJSON(checkoutIndexPath(key), users)
}

func (s *Store) registerCheckoutUse(id seam.OpaqueID, paths ...string) error {
	root, err := gitworktree.RootFor(s.homes.Files.Root())
	if err != nil {
		return err
	}
	s.checkouts.mu.Lock()
	defer s.checkouts.mu.Unlock()
	for _, path := range paths {
		if s.checkouts.removing[checkoutKey(root, path)] {
			return errors.New("workspace_checkout_being_removed")
		}
		if err := indexCheckout(s.homes.Files, root, path, id, false); err != nil {
			return fmt.Errorf("dag: record checkout use by %s: %w", id, err)
		}
	}
	return nil
}

// PrepareLegacyCheckouts is called OFFLINE for each retained DAG document,
// including archived runs, before enabling cleanup. No run is rewritten.
func PrepareLegacyCheckouts(files *filestore.Store, job jobfiles.Job) error {
	r, err := decodeRun(job)
	if err != nil {
		return err
	}
	if err := linkGoalRun(files, r); err != nil {
		return err
	}
	if err := seedSequence(files, r); err != nil {
		return err
	}
	root, err := gitworktree.RootFor(files.Root())
	if err != nil {
		return err
	}
	if r.Workspace != nil {
		if err := indexCheckout(files, root, r.Workspace.Selection.Path, r.RunID, true); err != nil {
			return err
		}
	}
	if b := r.WorktreeBase; b != nil {
		for _, path := range []string{b.Repo, b.CommonDir} {
			if err := indexCheckout(files, root, path, r.RunID, true); err != nil {
				return err
			}
		}
	}
	for _, t := range r.Tasks {
		for _, a := range t.Attempts {
			if wt := a.Worktree; wt != nil && wt.State != "removed" && wt.State != "empty" {
				if err := indexCheckout(files, root, wt.Path, "", true); err != nil {
					return err
				}
			}
		}
	}
	return nil
}

const checkoutMigration = "dag-recovery/legacy-checkouts-complete.json"

// FinishLegacyCheckouts publishes the legacy edges only after a successful
// offline pass over ALL retained runs. A partial seed cannot authorize cleanup.
func FinishLegacyCheckouts(files *filestore.Store) error {
	return files.WriteJSON(checkoutMigration, true)
}

// Re-read under the removal fence: a run could have been created after
// candidate selection. An archived run, like an unreadable one, still keeps
// its checkout (the previous strict check could not open it for cleanup).
func (s *Store) nestedRunsIn(path string) ([]seam.OpaqueID, error) {
	root, err := gitworktree.RootFor(s.homes.Files.Root())
	if err != nil {
		return nil, err
	}
	key := checkoutKey(root, path)
	if key == "" {
		return nil, errors.New("path_not_a_worker_checkout")
	}
	s.checkouts.mu.Lock()
	users, err := readCheckoutUsers(s.homes.Files, key)
	s.checkouts.mu.Unlock()
	if err != nil {
		return nil, fmt.Errorf("dag: nested checkout index unavailable: %w", err)
	}
	if !users.Ready {
		return nil, errors.New("nested_checkout_index_not_initialized")
	}
	if users.Legacy {
		var complete bool
		if err := s.homes.Files.ReadJSON(checkoutMigration, &complete); err != nil {
			return nil, fmt.Errorf("dag: legacy checkout index not confirmed: %w", err)
		}
		if !complete {
			return nil, errors.New("legacy_checkout_index_incomplete")
		}
	}
	var ids []seam.OpaqueID
	for _, id := range users.Runs {
		_, archived, err := s.homes.Jobs.ReadRetainedKindExact(kindDAG, string(id))
		if errors.Is(err, jobfiles.ErrRetainedEnvelopeMissing) {
			continue
		}
		if err != nil {
			return nil, err
		}
		if archived {
			return nil, fmt.Errorf("dag: archived nested run %s keeps its checkout", id)
		}
		ids = append(ids, id)
	}
	return ids, nil
}
