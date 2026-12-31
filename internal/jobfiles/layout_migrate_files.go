package jobfiles

import (
	"errors"
	"fmt"
	"io"
	"os"
	"strings"
	"sync"

	"github.com/jeffpierce/gormlin/internal/filestore"
)

// readWorkers reads envelope headers in parallel (reads do not contend the way renames in one folder do).
const readWorkers = 8

// flatFile is one file of one job id in a folder being migrated.
type flatFile struct {
	layoutDir
	name    string // file name
	id, ext string // ext "" for the envelope
	size    int64
}

func flatRel(f flatFile) string { return f.folder + "/" + f.name }

func errTargetExists(to string) error { return fmt.Errorf("%s already exists; both copies kept", to) }

// The offline inventory and the explicit leftover listing recognize the
// same per-ID files, including a command action journal as one directory.
func flatEntry(d layoutDir, entry os.DirEntry) (flatFile, bool) {
	name := entry.Name()
	f := flatFile{layoutDir: d, name: name}
	if id, ok := strings.CutSuffix(name, ".json"); ok && !entry.IsDir() {
		f.id = id
	} else {
		for _, ext := range leftoverExts {
			if id, ok := strings.CutSuffix(name, ext); ok && (ext == CommandActionsExt || !entry.IsDir()) {
				f.id, f.ext = id, ext
				break
			}
		}
	}
	if f.id == "" || !validID.MatchString(f.id) {
		return flatFile{}, false // a kind folder, archive/, or a file that is not a job's
	}
	return f, true
}

type layoutOwner struct {
	id, kind, month, source string
}

// The calendar and kind folders aren't trustworthy until after placement.
// Check every envelope first, including months carried inside an active move.
// Match the retained scan's case-folded conflict check across all homes.
func (s *Store) readLayoutOwners(files []flatFile) (map[string]layoutOwner, error) {
	var envelopes []flatFile
	for _, f := range files {
		if f.ext == "" {
			envelopes = append(envelopes, f)
		}
	}
	kinds := make([]string, len(envelopes))
	causes := make([]error, len(envelopes))
	next := make(chan int)
	var wg sync.WaitGroup
	for w := 0; w < readWorkers; w++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for i := range next {
				kinds[i], causes[i] = s.readFlatKind(envelopes[i])
			}
		}()
	}
	for i := range envelopes {
		next <- i
	}
	close(next)
	wg.Wait()
	owners := make(map[string]layoutOwner, len(envelopes))
	for i, f := range envelopes {
		if causes[i] != nil {
			return nil, fmt.Errorf("read %s: %w", flatRel(f), causes[i])
		}
		key := strings.ToLower(f.id)
		if prior, seen := owners[key]; seen {
			return nil, fmt.Errorf("duplicate job %s at %s and %s; both copies kept", f.id, prior.source, flatRel(f))
		}
		owners[key] = layoutOwner{id: f.id, kind: kinds[i], month: f.month, source: flatRel(f)}
	}
	// uniqueInKind cannot read two copies of a sidecar, even on opposite
	// sides of a move. Stamps describe placements and may outlive a move.
	sidecars := make(map[string]string)
	for _, f := range files {
		if f.ext == "" {
			continue
		}
		owner, known := owners[strings.ToLower(f.id)]
		if !known {
			continue
		}
		if f.leftovers {
			return nil, fmt.Errorf("job %s conflicts with a previously unowned file %s; both preserved", owner.source, flatRel(f))
		}
		if owner.id != f.id {
			return nil, fmt.Errorf("job identity differs in case between %s and %s; both preserved", owner.source, flatRel(f))
		}
		if f.ext == ArchiveStampExt || f.ext == restoreStampExt {
			continue
		}
		if prior := sidecars[f.name]; prior != "" {
			return nil, fmt.Errorf("conflicting sidecars at %s/%s and %s; both copies kept", prior, f.name, flatRel(f))
		}
		sidecars[f.name] = f.folder
	}
	return owners, nil
}

// readFlatKind reads only through the envelope header, even for large jobs.
func (s *Store) readFlatKind(f flatFile) (string, error) {
	abs, err := s.files.Path(flatRel(f))
	if err != nil {
		return "", err
	}
	file, err := openExactEnvelope(abs)
	if err != nil {
		return "", err
	}
	header, err := readEnvelopeHeader(io.LimitReader(file, filestore.ReadLimit()))
	if err = errors.Join(err, file.Close()); err != nil {
		return "", err
	}
	if header.ID != f.id || header.Kind == "" || header.State == "" {
		return "", fmt.Errorf("invalid job identity or state in %s", flatRel(f))
	}
	if err := checkKind(header.Kind); err != nil {
		return "", err
	}
	return header.Kind, nil
}
