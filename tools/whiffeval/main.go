// Command whiffeval replays labeled prompts through the automatic whiff path
// over a COPY of a Palace snapshot and reports, per case, what was injected and
// which expected memories it hit. It never opens the snapshot in place.
package main

import (
	"context"
	"encoding/json"
	"flag"
	"fmt"
	"io"
	"log/slog"
	"os"
	"path/filepath"
	"runtime/pprof"
	"slices"
	"strings"

	palacestore "github.com/jeffpierce/gormlin/internal/palace"
	"github.com/jeffpierce/gormlin/internal/palacecontext"
	"github.com/jeffpierce/gormlin/internal/seam"
)

func main() { os.Exit(run()) }

// run returns the exit code, so every deferred cleanup (the snapshot copy, a
// full copy of the operator's Palace, and the temp workspace) runs on every
// path; os.Exit inside it would skip them.
func run() int {
	snapshot := flag.String("snapshot", "", "read-only Palace snapshot directory (copied before use)")
	ollama := flag.String("ollama", "http://localhost:11434", "Ollama URL for query embeddings")
	model := flag.String("model", "qwen3-embedding:0.6b", "embedding model the snapshot's vectors use")
	casesPath := flag.String("cases", defaultCasesPath(), "labeled cases (local only, never in the repository)")
	logPath := flag.String("log", "", "write DEBUG JSON logs here")
	only := flag.String("only", "", "run only this case id")
	extra := flag.String("extra", "", "comma-separated databases appended to the prime profile's database list in the copy")
	link := flag.String("link", "", "write occurrence_of edges into the copy before the cases run: db:from>to,db:from>to")
	outPath := flag.String("out", "", "write per-case results as JSON here, to compare two builds hit by hit")
	cpuProfile := flag.String("cpuprofile", "", "write a CPU profile of the case runs here")
	flag.BoolVar(&bootstrapTurns, "bootstrap", false, "make every case a session's first turn (bootstrap read plus whiff)")
	handoffID := flag.Int64("handoff-id", 0, "with -bootstrap, replace the latest handoff by this id of the handoff database")
	recallOnly := flag.Bool("recall", false, "instead of whiffs, run explicit recall for every case prompt plus the anchor queries")
	recallDBs := flag.String("recall-dbs", "prime,prime_sessions,prime_handoff,jeff,gormlin,gormlin_bugs", "databases for -recall")
	flag.Parse()
	ctx := context.Background()
	if *snapshot == "" {
		fmt.Fprintln(os.Stderr, "whiffeval: -snapshot is required")
		return 2
	}
	// Cases first: a missing or bad cases file must not copy the snapshot.
	cases, err := loadCases(*casesPath)
	if err != nil {
		fmt.Fprintln(os.Stderr, "whiffeval: cases:", err)
		return 1
	}
	if *only != "" {
		cases = slices.DeleteFunc(cases, func(c evalCase) bool { return c.ID != *only })
	}
	dir, err := copySnapshot(*snapshot)
	if err != nil {
		fmt.Fprintln(os.Stderr, "whiffeval:", err)
		return 1
	}
	defer os.RemoveAll(dir)
	var logOut io.Writer = io.Discard
	if *logPath != "" {
		file, err := os.Create(*logPath)
		if err != nil {
			fmt.Fprintln(os.Stderr, "whiffeval:", err)
			return 1
		}
		defer file.Close()
		logOut = file
	}
	log := slog.New(slog.NewJSONHandler(logOut, &slog.HandlerOptions{Level: slog.LevelDebug}))
	store, err := palacestore.Open(ctx, dir, "prime", log)
	if err != nil {
		fmt.Fprintln(os.Stderr, "whiffeval: open copy:", err)
		return 1
	}
	store.ConfigureEmbedding(palacestore.EmbeddingConfig{OllamaURL: *ollama, Model: *model, KeepAlive: "5m", TimeoutSeconds: 120})
	if err := addProfileDatabases(ctx, store, "prime", *extra); err != nil {
		fmt.Fprintln(os.Stderr, "whiffeval: profile:", err)
		return 1
	}
	if err := applyLinks(ctx, store, *link, os.Stdout); err != nil {
		fmt.Fprintln(os.Stderr, "whiffeval:", err)
		return 1
	}
	workspace, err := os.MkdirTemp("", "whiffeval-ws-*")
	if err != nil {
		fmt.Fprintln(os.Stderr, "whiffeval:", err)
		return 1
	}
	defer os.RemoveAll(workspace)
	authority := palacestore.NewAuthorityProjection(store, log)
	recall := palacestore.NewRecallService(store, palacestore.NewStoreRecallEmbedder(store), authority, authority, log)
	bootstrapService := palacestore.NewBootstrapService(store, store, log)
	var bootstrap seam.PalaceBootstrapService = bootstrapService
	if *handoffID != 0 {
		bootstrap = handoffSwap{inner: bootstrapService, store: store, id: *handoffID}
	}
	service := palacecontext.New(bootstrap, palacecontext.NewStoreWhiff(store, recall, log), log)
	if *cpuProfile != "" {
		if file, err := os.Create(*cpuProfile); err == nil {
			defer file.Close()
			if pprof.StartCPUProfile(file) == nil {
				defer pprof.StopCPUProfile()
			}
		}
	}
	var results any
	if *recallOnly {
		queries := append([]string(nil), recallAnchorQueries...)
		for _, c := range cases {
			queries = append(queries, c.Prompt)
		}
		results = runRecall(ctx, os.Stdout, recall, queries, strings.Split(*recallDBs, ","))
	} else {
		results = runCases(ctx, os.Stdout, service, cases, workspace, memoryExists(ctx, store))
	}
	if *outPath != "" {
		data, _ := json.MarshalIndent(results, "", " ")
		if err := os.WriteFile(*outPath, data, 0o600); err != nil {
			fmt.Fprintln(os.Stderr, "whiffeval: out:", err)
			return 1
		}
	}
	return 0
}

// addProfileDatabases appends names to one profile's database list in the
// copy, which is how an operator configures extra whiff databases.
func addProfileDatabases(ctx context.Context, store *palacestore.Store, profile, names string) error {
	if strings.TrimSpace(names) == "" {
		return nil
	}
	profiles, _, _, err := store.ReadPalaceProfiles(ctx)
	if err != nil {
		return err
	}
	for i := range profiles {
		if profiles[i].Name == profile {
			for _, name := range strings.Split(names, ",") {
				if name = strings.TrimSpace(name); name != "" && !slices.Contains(profiles[i].Databases, name) {
					profiles[i].Databases = append(profiles[i].Databases, name)
				}
			}
		}
	}
	_, err = store.ReplacePalaceProfiles(ctx, profiles)
	return err
}

// copySnapshot copies every regular file of src into a fresh temp directory.
func copySnapshot(src string) (string, error) {
	dir, err := os.MkdirTemp("", "whiffeval-*")
	if err != nil {
		return "", err
	}
	if err := copyFiles(src, dir); err != nil {
		os.RemoveAll(dir) // never leave a partial copy of the Palace behind
		return "", err
	}
	return dir, nil
}

func copyFiles(src, dir string) error {
	entries, err := os.ReadDir(src)
	if err != nil {
		return err
	}
	for _, entry := range entries {
		if !entry.Type().IsRegular() {
			continue
		}
		data, err := os.ReadFile(filepath.Join(src, entry.Name()))
		if err != nil {
			return err
		}
		if err := os.WriteFile(filepath.Join(dir, entry.Name()), data, 0o600); err != nil {
			return err
		}
	}
	return nil
}
