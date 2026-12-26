package joboutput

import (
	"context"

	"testing"

	"github.com/jeffpierce/gormlin/internal/homes"
	"github.com/jeffpierce/gormlin/internal/jobs"
	"github.com/jeffpierce/gormlin/internal/objects"
	"github.com/jeffpierce/gormlin/internal/seam"
)

func outputFaultFixture(t *testing.T) (*homes.Homes, *Store, seam.JobRecord, seam.HostProcessIdentity) {
	t.Helper()
	h, err := homes.Open(t.TempDir(), nil)
	if err != nil {
		t.Fatal(err)
	}
	repo := jobs.NewStore(h, nil)
	owner := seam.HostProcessIdentity{MachineID: "m", PID: 1, CreationToken: "t"}
	admission, err := repo.Admit(context.Background(), seam.JobStartIntent{Owner: owner, Producer: seam.JobProducer{Kind: "agent", OperationID: "operation", ToolCallID: "tool"}})
	if err != nil {
		t.Fatal(err)
	}
	return h, NewStore(h, objects.Store{Root: t.TempDir()}, repo, nil), admission.Job, owner
}
