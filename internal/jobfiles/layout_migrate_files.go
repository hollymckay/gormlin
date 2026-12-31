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

// legacyPerIDExts are the files besides the envelope that belong to one job id.
var legacyPerIDExts = append(append([]string(nil), Sidecars...), ArchiveStampExt, restoreStampExt)

// readWorkers reads envelope headers in parallel (reads do not contend the way renames in one folder do).
const readWorkers = 8

// flatFile is one file of one job id in a folder being migrated.
type flatFile struct {
	folder   string // data-root-relative folder it is in now
	name     string // file name
	id, ext  string // ext "" for the envelope
	archived bool   // whether it is on the archive side
	size     int64
}

func flatRel(f flatFile) string { return f.folder + "/" + f.name }

func errTargetExists(to string) error { return fmt.Errorf("%s already exists; both copies kept", to) }

// listFlat names every job file still directly in jobs/ or jobs/archive/ (not in a kind folder).
func listFlat(s *Store) ([]flatFile, error) {
	active, err := listFolderFiles(s, Folder, false)
	if err != nil {
		return nil, err
	}
	archived, err := listFolderFiles(s, ArchiveFolder, true)
	if err != nil {
		return nil, err
	}
	return append(active, archived...), nil
}

// Older versions could discard the plan despite a failed sort. A child left
// under jobs/command would be invisible to child history and its indexed
// recovery lookup. Include all possible bulk destinations, plan or not.
// Keep direct files first for the path update after a new bulk move.
func (s *Store) layoutFiles(flat []flatFile) ([]flatFile, error) {
	files := flat
	kinds, err := listKindFolders(s)
	if err != nil {
		return nil, err
	}
	for _, kind := range kinds {
		// Never overlook an archive stranded inside a previous bulk move.
		if err := s.requireAbsent(KindFolder(kind)+"/archive", KindFolder(kind)+"/.archive-bulk"); err != nil {
			return nil, err
		}
		for _, folder := range []string{KindFolder(kind), KindArchiveFolder(kind)} {
			more, err := listFolderFiles(s, folder, homeArchived(folder))
			if err != nil {
				return nil, err
			}
			files = append(files, more...)
		}
	}
	return files, nil
}

// Only needed for a sidecar whose envelope is no longer flat. The saved
// calendar is not trustworthy until after placement, so use names on disk.
func (s *Store) monthlyOwners() (map[string]string, error) {
	kinds, err := listKindFolders(s)
	if err != nil {
		return nil, err
	}
	owners := make(map[string]string)
	for _, kind := range kinds {
		homes, err := KindArchiveFolders(s.files.Root(), kind)
		if err != nil {
			return nil, err
		}
		for _, home := range homes[1:] {
			abs, err := s.files.Path(home)
			if err != nil {
				return nil, err
			}
			entries, err := os.ReadDir(abs)
			if err != nil {
				return nil, err
			}
			for _, entry := range entries {
				if id, ok := strings.CutSuffix(entry.Name(), ".json"); ok && !entry.IsDir() {
					if prior := owners[id]; prior != "" {
						return nil, fmt.Errorf("duplicate job %s in %s and %s", id, prior, home)
					}
					owners[id] = home
				}
			}
		}
	}
	return owners, nil
}

// listFolderFiles names the job files (envelopes, sidecars, stamps) directly in folder.
func listFolderFiles(s *Store, folder string, archived bool) ([]flatFile, error) {
	abs, err := s.files.Path(folder)
	if err != nil {
		return nil, err
	}
	entries, err := os.ReadDir(abs)
	if IsMissing(err) {
		return nil, s.requireAbsent(folder)
	}
	if err != nil {
		return nil, fmt.Errorf("list %s: %w", folder, err)
	}
	var out []flatFile
	for _, entry := range entries {
		if f, ok := flatEntry(folder, entry, archived); ok {
			info, err := entry.Info()
			if err != nil {
				return nil, fmt.Errorf("inspect %s: %w", flatRel(f), err)
			}
			if !entry.IsDir() {
				f.size = info.Size()
			}
			out = append(out, f)
		} else if strings.HasSuffix(strings.ToLower(entry.Name()), ".json") {
			return nil, fmt.Errorf("invalid job filename %s/%s", folder, entry.Name())
		}
	}
	return out, nil
}

func flatEntry(folder string, entry os.DirEntry, archived bool) (flatFile, bool) {
	name := entry.Name()
	f := flatFile{folder: folder, name: name, archived: archived}
	if id, ok := strings.CutSuffix(name, ".json"); ok && !entry.IsDir() {
		f.id = id
	} else {
		for _, ext := range legacyPerIDExts {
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

// readFlatKinds must account for every envelope before renaming any of its files.
func (s *Store) readFlatKinds(flat []flatFile) (map[string]string, error) {
	var envelopes []flatFile
	for _, f := range flat {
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
	kindOf := make(map[string]string, len(envelopes))
	for i, f := range envelopes {
		if causes[i] != nil {
			return nil, fmt.Errorf("read %s: %w", flatRel(f), causes[i])
		}
		if _, seen := kindOf[f.id]; seen {
			return nil, fmt.Errorf("duplicate job %s at %s; both copies kept", f.id, flatRel(f))
		}
		kindOf[f.id] = kinds[i]
	}
	return kindOf, nil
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
