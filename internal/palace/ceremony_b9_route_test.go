package palace

import (
	"context"
	"encoding/json"
	"log/slog"
	"strings"
	"sync"
	"testing"

	"github.com/jeffpierce/gormlin/internal/seam"
	"github.com/jeffpierce/gormlin/internal/tools"
	"github.com/jeffpierce/gormlin/internal/tools/palaceindex"
	"github.com/jeffpierce/gormlin/internal/tools/palacemaintenance"
)

type discardAuthorityOnFirstRead struct {
	ProjectionSource
	projection *AuthorityProjection
	reads      int
	every      bool
}

func (s *discardAuthorityOnFirstRead) AcquireView(ctx context.Context, database string) (View, error) {
	s.reads++
	view, err := s.ProjectionSource.AcquireView(ctx, database)
	if err != nil || (!s.every && s.reads != 1) {
		return view, err
	}
	return &discardAuthorityView{View: view, projection: s.projection}, nil
}

type discardAuthorityView struct {
	View
	projection *AuthorityProjection
}

func (v *discardAuthorityView) EachEdge(ctx context.Context, fn func(Edge) bool) error {
	err := v.View.EachEdge(ctx, fn)
	v.projection.Discard(v.Database())
	return err
}

func TestMaintenanceAuditRouteRereadsAfterAuthorityProjectionMoves(t *testing.T) {
	ctx := context.Background()
	var logs strings.Builder
	log := slog.New(slog.NewTextHandler(&logs, nil))
	store, err := Open(ctx, t.TempDir(), "main", log)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := store.MutateMemory(ctx, seam.PalaceMemoryMutation{CommandID: "b9-authority-memory", Database: "main", Action: "save",
		Memory: seam.PalaceMemory{MemoryType: "note", Subject: "audited", Content: "content"}}); err != nil {
		t.Fatal(err)
	}
	authority := NewAuthorityProjection(store, log)
	service := NewMaintenanceService(store, authority, nil, log)
	source := &discardAuthorityOnFirstRead{ProjectionSource: store, projection: authority}
	service.source = source
	result, err := palacemaintenance.Handler(service)(ctx, tools.ToolCall{Name: palacemaintenance.FamilyName,
		Arguments: json.RawMessage(`{"action":"audit","database":"main"}`)})
	if err != nil {
		t.Fatalf("maintenance audit route refused a projection race: %v", err)
	}
	var rendered struct {
		Audit seam.PalaceMaintenanceAudit `json:"audit"`
	}
	if err := json.Unmarshal([]byte(result.Content), &rendered); err != nil {
		t.Fatalf("decode rendered audit: %v; result=%s", err, result.Content)
	}
	if source.reads != 2 || rendered.Audit.Database != "main" || rendered.Audit.Memories != 1 ||
		rendered.Audit.Generation.Sequence == 0 {
		t.Fatalf("audit route did not render the re-read snapshot: reads=%d audit=%+v", source.reads, rendered.Audit)
	}
	if !strings.Contains(logs.String(), "cause=projection_stale") ||
		!strings.Contains(logs.String(), "effect=read_again_with_current_view") ||
		!strings.Contains(logs.String(), "receipt=true") {
		t.Fatalf("authority re-read receipt missing: %s", logs.String())
	}
}

func TestMaintenanceAuditRouteRefusesAfterRepeatedAuthorityInvalidation(t *testing.T) {
	ctx := context.Background()
	var logs strings.Builder
	log := slog.New(slog.NewTextHandler(&logs, nil))
	store, err := Open(ctx, t.TempDir(), "main", log)
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	if _, err := store.MutateMemory(ctx, seam.PalaceMemoryMutation{CommandID: "b9-authority-target",
		Database: "main", Action: "save", Memory: seam.PalaceMemory{MemoryType: "note", Subject: "target", Content: "target"}}); err != nil {
		t.Fatal(err)
	}
	authority := NewAuthorityProjection(store, log)
	service := NewMaintenanceService(store, authority, nil, log)
	source := &discardAuthorityOnFirstRead{ProjectionSource: store, projection: authority, every: true}
	service.source = source
	result, err := palacemaintenance.Handler(service)(ctx, tools.ToolCall{Name: palacemaintenance.FamilyName,
		Arguments: json.RawMessage(`{"action":"audit","database":"main"}`)})
	if err == nil || !strings.Contains(err.Error(), "ERR-GENERATION-STALE") {
		t.Fatalf("audit route returned success for repeatedly moving authority inputs: result=%+v err=%v", result, err)
	}
	if source.reads != maintenanceAuditReadAttempts {
		t.Fatalf("audit route acquired %d views, want its bounded %d attempts", source.reads, maintenanceAuditReadAttempts)
	}
	if !strings.Contains(logs.String(), "cause=projection_stale") || !strings.Contains(logs.String(), "receipt=true") {
		t.Fatalf("authority stale-read receipts missing: %s", logs.String())
	}
}

type pinMoveCoverageSource struct {
	*fakeIndexCoverageSource
	coverage *IndexCoverage
	next     VectorCohort
	once     sync.Once
	reads    int
}

func (s *pinMoveCoverageSource) AcquireView(ctx context.Context, database string) (View, error) {
	s.reads++
	view, err := s.fakeIndexCoverageSource.AcquireView(ctx, database)
	if err != nil {
		return nil, err
	}
	return &pinMoveCoverageView{View: view, source: s}, nil
}

type pinMoveCoverageView struct {
	View
	source *pinMoveCoverageSource
}

func (v *pinMoveCoverageView) EachVector(ctx context.Context, cohort VectorCohort, fn func(int64, []float32, bool) bool) error {
	err := v.View.EachVector(ctx, cohort, fn)
	v.source.once.Do(func() { v.source.coverage.SetPinnedCohort(v.source.next, 4) })
	return err
}

type coverageToolService struct {
	projection *IndexCoverage
	source     ProjectionSource
	cohort     VectorCohort
	revision   uint64
}

func (s coverageToolService) ReadIndexCoverage(ctx context.Context, query seam.PalaceIndexCoverageQuery) (seam.PalaceIndexCoverageReply, error) {
	return s.projection.ReadPinned(ctx, s.source, query, s.cohort, s.revision)
}

type movingCoverageGenerationSource struct {
	*fakeIndexCoverageSource
	reads int
}

func (s *movingCoverageGenerationSource) CurrentGeneration(ctx context.Context, database string) (Generation, error) {
	gen, err := s.fakeIndexCoverageSource.CurrentGeneration(ctx, database)
	if err == nil {
		s.reads++
		gen.Sequence += uint64(s.reads)
	}
	return gen, err
}

type indexRunNoop struct{}

func (indexRunNoop) StartIndex(context.Context, seam.PalaceIndexStart) (seam.PalaceIndexRun, error) {
	return seam.PalaceIndexRun{}, nil
}
func (indexRunNoop) ReadIndex(context.Context, seam.PalaceIndexQuery) (seam.PalaceIndexStatus, error) {
	return seam.PalaceIndexStatus{}, nil
}
func (indexRunNoop) ControlIndex(context.Context, seam.PalaceIndexControl) (seam.PalaceIndexRun, error) {
	return seam.PalaceIndexRun{}, nil
}

func TestIndexCoverageRouteRereadsAfterCoveragePinMoves(t *testing.T) {
	var logs strings.Builder
	projection := NewIndexCoverage(slog.New(slog.NewTextHandler(&logs, nil)))
	old := pinnedFixtureCohort
	next := VectorCohort{Model: "next-model", InputScheme: "subject+content-v2", Dimensions: 4}
	projection.SetPinnedCohort(old, 3)
	base := &fakeIndexCoverageSource{names: []string{"fixture"}, snap: indexCoverageFixture(),
		gen: Generation{Database: "fixture", Sequence: 4, Digest: "d4"}}
	source := &pinMoveCoverageSource{fakeIndexCoverageSource: base, coverage: projection, next: next}
	service := coverageToolService{projection: projection, source: source, cohort: old, revision: 3}
	result, err := palaceindex.Handler(indexRunNoop{}, service)(context.Background(), tools.ToolCall{Name: palaceindex.FamilyName,
		Arguments: json.RawMessage(`{"action":"coverage","database":"fixture","freshness":"current"}`)})
	if err != nil {
		t.Fatalf("coverage route refused a pin change during its read: %v", err)
	}
	var rendered struct {
		Coverage seam.PalaceIndexCoverageReply `json:"coverage"`
	}
	if err := json.Unmarshal([]byte(result.Content), &rendered); err != nil {
		t.Fatalf("decode rendered coverage: %v; result=%s", err, result.Content)
	}
	if source.reads != 2 || rendered.Coverage.Database != "fixture" || rendered.Coverage.State != string(ProjectionReady) ||
		rendered.Coverage.Cohort.Model != old.Model || rendered.Coverage.ConfigRevision != 3 {
		t.Fatalf("coverage route did not return its coherent re-read: reads=%d reply=%+v", source.reads, rendered.Coverage)
	}
	if !strings.Contains(logs.String(), "cause=coverage_pin_changed") ||
		!strings.Contains(logs.String(), "effect=read_again_with_current_view") ||
		!strings.Contains(logs.String(), "receipt=true") {
		t.Fatalf("coverage re-read receipt missing: %s", logs.String())
	}
}

func TestIndexCoverageRouteReturnsLastStampedViewAfterRepeatedGenerationMoves(t *testing.T) {
	var logs strings.Builder
	log := slog.New(slog.NewTextHandler(&logs, nil))
	projection := NewIndexCoverage(log)
	projection.SetPinnedCohort(pinnedFixtureCohort, 3)
	base := &fakeIndexCoverageSource{names: []string{"fixture"}, snap: indexCoverageFixture(),
		gen: Generation{Database: "fixture", Sequence: 4, Digest: "d4"}}
	source := &movingCoverageGenerationSource{fakeIndexCoverageSource: base}
	service := coverageToolService{projection: projection, source: source, cohort: pinnedFixtureCohort, revision: 3}
	result, err := palaceindex.Handler(indexRunNoop{}, service)(context.Background(), tools.ToolCall{Name: palaceindex.FamilyName,
		Arguments: json.RawMessage(`{"action":"coverage","database":"fixture","freshness":"current"}`)})
	if err != nil {
		t.Fatalf("coverage route refused repeated generation changes: %v", err)
	}
	var rendered struct {
		Coverage seam.PalaceIndexCoverageReply `json:"coverage"`
	}
	if err := json.Unmarshal([]byte(result.Content), &rendered); err != nil {
		t.Fatalf("decode rendered coverage: %v; result=%s", err, result.Content)
	}
	if source.reads != 2 || rendered.Coverage.Generation.Sequence != 4 || rendered.Coverage.State != string(ProjectionStale) {
		t.Fatalf("coverage route did not return its last stamped view after one reread: reads=%d reply=%+v", source.reads, rendered.Coverage)
	}
	if !strings.Contains(logs.String(), "cause=projection_stale") ||
		!strings.Contains(logs.String(), "returned stamped coverage after one reread") ||
		!strings.Contains(logs.String(), "receipt=true") {
		t.Fatalf("last-view receipt missing: %s", logs.String())
	}
}

func (indexRunNoop) EstimateIndex(context.Context, seam.PalaceIndexEstimateQuery) (seam.PalaceIndexEstimate, error) {
	return seam.PalaceIndexEstimate{}, nil
}
