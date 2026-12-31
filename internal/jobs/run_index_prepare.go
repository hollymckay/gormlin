package jobs

import (
	"context"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"os"
	"sync"
	"time"

	"github.com/jeffpierce/gormlin/internal/filestore"
	"github.com/jeffpierce/gormlin/internal/jobfiles"
	"github.com/jeffpierce/gormlin/internal/seam"
)

const runIndexBase = "jobs-index/command-runs/"
const runIndexHead = runIndexBase + "current.json"

type runIndexVersion struct {
	Version    int    `json:"version"`
	Generation string `json:"generation"`
}

var initializeRuns sync.Mutex

// Only prove emptiness at runtime. Never enumerate historical jobs to fill a
// cache, not even for the first request or after an interrupted preparation.
func runGeneration(files *filestore.Store) (string, error) {
	if files == nil {
		return "", errors.New("command run index storage unavailable")
	}
	var head runIndexVersion
	err := files.ReadJSON(runIndexHead, &head)
	if errors.Is(err, os.ErrNotExist) {
		initializeRuns.Lock()
		defer initializeRuns.Unlock()
		err = files.ReadJSON(runIndexHead, &head)
		if errors.Is(err, os.ErrNotExist) {
			for _, home := range []string{jobfiles.KindFolder(Kind), jobfiles.KindArchiveFolder(Kind)} {
				if err := requireEmptyHome(files, home); err != nil {
					return "", err
				}
			}
			return publishRunIndex(context.Background(), files, nil)
		}
	}
	if err != nil {
		return "", err
	}
	if _, err := hex.DecodeString(head.Generation); head.Version != 1 || head.Generation == "" || err != nil {
		return "", errors.New("invalid command run index generation")
	}
	dir := runIndexBase + head.Generation
	path, err := files.Path(dir)
	if err != nil {
		return "", err
	}
	info, err := os.Stat(path)
	if err != nil {
		return "", err
	}
	if !info.IsDir() {
		return "", errors.New("command run index generation is not a directory")
	}
	return dir, nil
}

func requireEmptyHome(files *filestore.Store, home string) error {
	path, err := files.Path(home)
	if err != nil {
		return err
	}
	dir, err := os.Open(path)
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	if err != nil {
		return err
	}
	_, err = dir.Readdirnames(1)
	if closeErr := dir.Close(); closeErr != nil {
		return closeErr
	}
	if errors.Is(err, io.EOF) {
		return nil
	}
	if err != nil {
		return err
	}
	return fmt.Errorf("command run index missing with existing %s; run --prepare-job-recovery offline", home)
}

// PrepareRunIndex is exclusively for --prepare-job-recovery, with no other
// writers. Publish a new generation only after every hot, flat archive and
// monthly archive envelope has been checked. Failed preparation never points
// the live reader at a partial generation.
func PrepareRunIndex(ctx context.Context, files *filestore.Store, store *jobfiles.Store) error {
	if files == nil || store == nil {
		return errors.New("command run index requires the jobs home")
	}
	began := time.Now()
	if err := ctx.Err(); err != nil {
		return err
	}
	// Unlike a cached archive listing this propagates failure to list months.
	if _, err := jobfiles.KindArchiveFolders(files.Root(), Kind); err != nil {
		return err
	}
	runs := make(map[seam.OpaqueID]runMembers)
	members, archived := 0, 0
	_, counts, err := store.ScanRetainedKind(ctx, Kind, func(e jobfiles.RetainedEntry) error {
		if e.Problem != "" {
			return jobfiles.RetainedProblemError(e)
		}
		b, err := decodeBody(e.Job, seam.JobTarget{})
		if err != nil {
			return fmt.Errorf("index command %s: %w", e.ID, err)
		}
		up := b.Record.Producer.Upstream
		if up == nil || up.RunID == "" {
			return nil
		}
		if !validTarget(b.Record.JobTarget) {
			return fmt.Errorf("index command %s: missing attempt", e.ID)
		}
		m := runs[up.RunID]
		m.Run = up.RunID
		m.Jobs = append(m.Jobs, b.Record.JobTarget)
		runs[up.RunID] = m
		members++
		if e.Archived {
			archived++
		}
		return nil
	})
	if err != nil {
		return err
	}
	if counts.Gone != 0 || counts.Moved != 0 || counts.StampMoved {
		return errors.New("jobs changed during offline command run indexing")
	}
	generation, err := publishRunIndex(ctx, files, runs)
	if err != nil {
		return err
	}
	slog.InfoContext(ctx, "command run index prepared", "module", "jobs", "receipt", true, "generation", generation, "commands", counts.Listed, "runs", len(runs), "members", members, "archived", archived, "elapsed_ms", time.Since(began).Milliseconds())
	return nil
}

func publishRunIndex(ctx context.Context, files *filestore.Store, runs map[seam.OpaqueID]runMembers) (string, error) {
	head := runIndexVersion{Version: 1, Generation: string(seam.NewOpaqueID())}
	dir := runIndexBase + head.Generation
	path, err := files.Path(dir)
	if err != nil {
		return "", err
	}
	if err := os.MkdirAll(path, 0o700); err != nil {
		return "", err
	}
	for _, m := range runs {
		if err := ctx.Err(); err != nil {
			return "", err
		}
		if err := m.save(files, dir); err != nil {
			return "", err
		}
	}
	if err := ctx.Err(); err != nil {
		return "", err
	}
	return dir, files.WriteJSON(runIndexHead, head)
}
