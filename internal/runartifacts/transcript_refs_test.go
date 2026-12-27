package runartifacts

import (
	"context"
	"fmt"
	"io"
	"log/slog"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/jeffpierce/gormlin/internal/objects"
	"github.com/jeffpierce/gormlin/internal/seam"
	"github.com/jeffpierce/gormlin/internal/tools/artifact"
)

type stateSources struct {
	truthSources
	state    string
	revision int64 // 0 reads as 1
	onRead   func()
}

func (s *stateSources) ReadRun(context.Context, seam.OpaqueID) (RunInfo, error) {
	if s.onRead != nil {
		s.onRead()
	}
	return RunInfo{Principal: "p", Revision: max(s.revision, 1), State: s.state}, nil
}

func writeCopy(t *testing.T, s *Store, run, conv, head string, gen int, age time.Duration, extra string) string {
	t.Helper()
	body := []byte(`{"schema":"gormlin.run_artifacts.transcript.v1","target":{"run_id":"` + run + `","conversation_id":"` + conv + `","standing_agent_id":"a"},"head_id":"` + head + `","generation":` + itoaTest(gen) + `,"transcript":{"x":"` + extra + `"}}`)
	ref, err := s.objects.Put(context.Background(), body, "application/json")
	if err != nil {
		t.Fatal(err)
	}
	_, path, _ := retainedViewPath(filepath.Dir(s.objects.Root), ref.Digest, transcriptName(seam.OpaqueID(conv), gen, seam.OpaqueID(head)))
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, body, 0o444); err != nil {
		t.Fatal(err)
	}
	when := time.Now().Add(-age)
	if err := os.Chtimes(path, when, when); err != nil {
		t.Fatal(err)
	}
	return ref.Digest
}

func itoaTest(n int) string { return string(rune('0' + n)) }

// Class 3: pruning must preserve both pending and committed manifest references.
func TestReplayGuardPruneDuringArtifactPublication(t *testing.T) {
	for _, order := range []string{"committed during run read", "pending manifest rename"} {
		t.Run(order, func(t *testing.T) {
			ctx := t.Context()
			src := &stateSources{state: "completed"}
			s := &Store{mem: newMemory(), sources: src, jobs: truthJobs{}, objects: objects.Store{Root: filepath.Join(t.TempDir(), "objects")}, log: slog.New(slog.NewTextHandler(io.Discard, nil))}
			digest := writeCopy(t, s, "done", "conv0001", "h1", 1, 5*time.Hour, "shared")
			writeCopy(t, s, "done", "conv0001", "h2", 2, 3*time.Hour, "newer")
			f, err := os.Open(mustPath(t, s, digest))
			if err != nil {
				t.Fatal(err)
			}
			data, err := io.ReadAll(io.LimitReader(f, 4096))
			f.Close()
			if err != nil {
				t.Fatal(err)
			}
			ref := objects.Ref{Digest: digest, Size: int64(len(data)), MediaType: "application/json"}
			store := &artifact.Store{Root: t.TempDir(), Objects: s.objects}
			s.SetArtifactManifestRoot(store.Root)
			id := strings.Repeat("b", 32)
			var finish func()
			if order == "committed during run read" {
				src.onRead = func() {
					doc, err := store.CreateBytes(ctx, id, "Copy", "file", ref.MediaType, "copy.json", "", data, "conv0001", "a", "op")
					if err != nil || doc.Digest != digest {
						t.Fatalf("create shared version: %v, digest %s", err, doc.Digest)
					}
				}
			} else {
				finish = parkArtifactUpdate(t, store, id, data)
			}
			report, pruneErr := s.PruneTranscriptSnapshots(ctx, time.Hour, 0)
			_, readErr := s.objects.Read(ctx, ref)
			if finish != nil {
				finish()
			}
			if pruneErr != nil || readErr != nil || report.ObjectsRemoved != 0 {
				t.Fatalf("shared object lost: removed=%d prune=%v read=%v", report.ObjectsRemoved, pruneErr, readErr)
			}
			if finish != nil {
				if report.KeptBusy != 1 {
					t.Fatalf("want one deferred object: %+v", report)
				}
				retry, err := s.PruneTranscriptSnapshots(ctx, time.Hour, 0)
				if err != nil || retry.FilesRemoved != 1 || retry.ObjectsRemoved != 0 {
					t.Fatalf("deferred copy not safely retried: %+v %v", retry, err)
				}
			} else if report.KeptBusy != 0 || report.FilesRemoved != 1 {
				t.Fatalf("committed copy deferred: %+v", report)
			}
		})
	}
}

// Separate FIFOs make the second open prove PutReader finished before prune starts.
func parkArtifactUpdate(t *testing.T, store *artifact.Store, id string, data []byte) func() {
	t.Helper()
	path := filepath.Join(store.Root, id+".json")
	makeFIFO := func() {
		if err := syscall.Mkfifo(path, 0o600); err != nil {
			t.Fatal(err)
		}
	}
	makeFIFO()
	done := make(chan error, 1)
	go func() {
		_, err := store.UpdateBytes(t.Context(), id, "Copy", "file", "application/json", "copy.json", "", data, "conv0001", "a", "op")
		done <- err
	}()
	deadline := time.After(5 * time.Second)
	connect := func() *os.File {
		for {
			fd, err := syscall.Open(path, syscall.O_WRONLY|syscall.O_NONBLOCK|syscall.O_CLOEXEC, 0)
			if err == nil {
				return os.NewFile(uintptr(fd), path)
			}
			if err != syscall.ENXIO {
				t.Fatal(err)
			}
			select {
			case err := <-done:
				t.Fatalf("update ended before manifest read: %v", err)
			case <-deadline:
				t.Fatal("manifest reader did not arrive")
			default:
				runtime.Gosched()
			}
		}
	}
	send := func(f *os.File) {
		_, err := fmt.Fprintf(f, `{"id":"%s","versions":[{"version":1}]}`, id)
		f.Close()
		if err != nil {
			t.Fatal(err)
		}
	}
	first := connect()
	if err := os.Remove(path); err != nil {
		t.Fatal(err)
	}
	makeFIFO()
	send(first)
	second := connect()
	return func() {
		send(second)
		select {
		case err := <-done:
			if err != nil {
				t.Fatal(err)
			}
		case <-deadline:
			t.Fatal("manifest update did not finish")
		}
	}
}

func mustPath(t *testing.T, s *Store, digest string) string {
	p, err := s.objects.PathForDigest(digest)
	if err != nil {
		t.Fatal(err)
	}
	return p
}
