package review

import (
	"encoding/json"

	"testing"

	"github.com/jeffpierce/gormlin/internal/filestore"
	"github.com/jeffpierce/gormlin/internal/jobfiles"
)

// validSnapshot is a snapshot that passes the integrity check a load makes.
func validSnapshot() Snapshot {
	s := Snapshot{Repository: "/repo", Files: []FileChange{{Path: "a.go"}}}
	raw, _ := json.Marshal(s)
	s.Digest = digest(raw)
	return s
}

// lazyFixture is a jobs home holding one run's review sidecar, written by a
// first book, the way a previous process left it.
func lazyFixture(t *testing.T, actionState, proposalState string) *jobfiles.Store {
	t.Helper()
	files, err := filestore.New(t.TempDir(), nil)
	if err != nil {
		t.Fatal(err)
	}
	jobs := jobfiles.New(files, nil)
	for _, run := range []string{"run1", "run2"} {
		if err := jobs.Write(jobfiles.Job{ID: run, Kind: "dag", State: jobfiles.StateDone}); err != nil {
			t.Fatal(err)
		}
	}
	first := newBook(jobs, quiet())
	err = first.with(func() error {
		first.addProposal(&proposalRow{Principal: "p", OriginKind: "worker_proposal", Proposal: Proposal{ID: "prop1", RunID: "run1", State: proposalState, Revision: 1,
			Snapshot: validSnapshot()}})
		if actionState != "" {
			_, e := first.addAction(actionRow{Task: "task1", Command: "c1", Principal: "p", ProposalID: "prop1", Action: "approve", State: actionState})
			return e
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	return jobs
}
