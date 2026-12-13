package palace

import (
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"sort"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/jeffpierce/gormlin/internal/seam"
)

const (
	indexStateQueued          = "queued"
	indexStateRunning         = "running"
	indexStateStopping        = "stopping"
	indexStateStopped         = "stopped"
	indexStateInterrupted     = "interrupted"
	indexStateCompleted       = "completed"
	indexStateCompletedErrors = "completed_errors"
)

type indexTarget struct {
	MemoryID             int64
	UpdatedAt            string
	State, Code, Message string
}

type indexIssue struct {
	MemoryID             int64
	State, Code, Message string
}

type indexRun struct {
	RunID, CommandID, Database, Archive, Mode string
	// CommandKey is the starting caller's receipt key (receiptKeyFor): a start
	// replays only for the same principal and command_id. Runs saved before it
	// was recorded have none and never replay.
	CommandKey      string
	State           string
	PreparationOnly bool
	Revision        uint64
	// Sequence orders the database's runs (index_run_order.go); 0 marks a run
	// saved before it existed.
	Sequence                                          uint64
	Attempt                                           int
	Profile                                           seam.PalaceEmbeddingProfile
	Config                                            EmbeddingConfig
	CreatedAt, UpdatedAt                              string
	Total, Pending, Succeeded, Failed, Stale, Deleted int
	CurrentMemoryID                                   int64
	LastError                                         string
	Targets                                           map[int64]indexTarget
	Issues                                            map[int64]indexIssue
}

// cloneIndexRun is in with its own Targets and Issues (cloneRunMaps,
// engine_cow.go: a bulk map copy, about twice as fast as copying entry by entry).
func cloneIndexRun(in indexRun) indexRun { return cloneRunMaps(in) }

func indexError(code seam.Code, phase seam.Phase, retry seam.Retryability, message, cause string) error {
	return seam.TypedError{Code: code, Phase: phase, Retryability: retry, Fallback: seam.FallbackNever,
		Resumption: seam.ResumptionNone, Presentation: seam.PresentationUserAction, Message: message,
		UnderlyingCause: seam.UnderlyingCause{Source: "internal/palace", Type: cause, Message: cause}}
}

func validIndexStart(in seam.PalaceIndexStart) error {
	if strings.TrimSpace(in.CommandID) == "" || len([]byte(in.CommandID)) > maxMemoryCommandID || !utf8.ValidString(in.CommandID) ||
		in.Database == "" || !validName(in.Database) || len([]byte(in.Database)) > maxInstructionDatabase || !utf8.ValidString(in.Database) {
		return errors.New("command or database is invalid")
	}
	if in.Archive != "" && in.Archive != "active" && in.Archive != "archived" && in.Archive != "all" {
		return errors.New("archive filter is invalid")
	}
	if in.Mode != "" && in.Mode != "missing" && in.Mode != "repair" && in.Mode != "all" {
		return errors.New("index mode is invalid")
	}
	return nil
}

// validIndexControl: an empty RunID means the database's current run.
func validIndexControl(in seam.PalaceIndexControl) error {
	if strings.TrimSpace(in.CommandID) == "" || len([]byte(in.CommandID)) > maxMemoryCommandID || !utf8.ValidString(in.CommandID) ||
		in.Database == "" || !validName(in.Database) || (in.RunID != "" && strings.TrimSpace(in.RunID) == "") || len([]byte(in.RunID)) > maxMemoryCommandID ||
		!utf8.ValidString(in.RunID) || (in.Action != "stop" && in.Action != "resume") {
		return errors.New("index control fields are invalid")
	}
	return nil
}

func archiveIndexMatch(memory Memory, archive string) bool {
	return archive == "all" || (archive == "active" && !memory.IsArchived) || (archive == "archived" && memory.IsArchived)
}

func indexTargetEligible(memory Memory, mode string, profile seam.PalaceEmbeddingProfile) bool {
	switch mode {
	case "all":
		return true
	case "missing":
		return memoryVectorMissing(memory)
	default:
		// Repair re-embeds what no current vector records: a missing vector, one
		// no search can use (zero norm, NaN or infinite values, over-long), one
		// made by another model or input scheme, or, once the model's dimensions
		// are known, one of another size. At start they are not known (nothing is
		// asked of the embedder), so the run's first embedding learns them and
		// adds the wrong-size vectors then (index_repair_dims.go). A digest is
		// never part of the test (jeff 2026-11-27 14:58).
		return !memoryVectorsComplete(memory) ||
			!sameEmbeddingModel(memory.EmbedModel, profile.Model) ||
			memory.EmbedModelVersion != profile.InputScheme ||
			(profile.Dimensions > 0 && len(memory.Vector) != profile.Dimensions)
	}
}

func targetCommandID(runID string, memoryID int64, updated string) string {
	sum := sha256.Sum256([]byte(fmt.Sprintf("%s\x00%d\x00%s", runID, memoryID, updated)))
	return "palace-index-" + hex.EncodeToString(sum[:])
}

func indexNow() string { return time.Now().UTC().Format(time.RFC3339Nano) }

func indexIssueFromError(err error) (string, string) {
	if err == nil {
		return "", ""
	}
	var typed seam.TypedError
	if errors.As(err, &typed) {
		message := typed.Message
		if len(message) > 512 {
			message = message[:512]
		}
		return string(typed.Code), message
	}
	return "index_error", "The embedding operation failed; inspect the retained diagnostic receipt."
}

func indexStale(err error) bool {
	var typed seam.TypedError
	return errors.As(err, &typed) && typed.Code == seam.CodeGenerationStale
}

func indexMemoryMissing(err error) bool {
	var typed seam.TypedError
	return errors.As(err, &typed) && typed.Code == seam.CodeProtocolUnqualified && typed.UnderlyingCause.Type == "memory_missing"
}

func indexPersistenceFailure(err error) bool {
	var typed seam.TypedError
	if !errors.As(err, &typed) {
		return false
	}
	return typed.UnderlyingCause.Type == "snapshot_save_failed"
}

func indexIDs(run indexRun) []int64 {
	ids := make([]int64, 0, len(run.Targets))
	for id := range run.Targets {
		ids = append(ids, id)
	}
	sort.Slice(ids, func(i, j int) bool { return ids[i] < ids[j] })
	return ids
}

func normalizeIndexStart(in seam.PalaceIndexStart) (seam.PalaceIndexStart, error) {
	if err := validIndexStart(in); err != nil {
		return in, err
	}
	if in.Archive == "" {
		in.Archive = "active"
	}
	if in.Mode == "" {
		in.Mode = "missing"
	}
	return in, nil
}

func stateIsLive(state string) bool {
	return state == indexStateQueued || state == indexStateRunning || state == indexStateStopping
}

func issueFromTarget(target indexTarget) indexIssue {
	return indexIssue{MemoryID: target.MemoryID, State: target.State, Code: target.Code, Message: target.Message}
}

func sortIndexIssues(issues map[int64]indexIssue) []indexIssue {
	out := make([]indexIssue, 0, len(issues))
	for _, issue := range issues {
		out = append(out, issue)
	}
	sort.Slice(out, func(i, j int) bool { return out[i].MemoryID < out[j].MemoryID })
	return out
}

func cleanIndexMessage(message string) string { return strings.TrimSpace(message) }
