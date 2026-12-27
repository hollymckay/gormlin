//go:build unix

package main

// browser_mcp_image_store.go -- publication of generated images into the
// artifact store as share rows. Every
// step runs under the root's lock: the file is installed and synced before its
// row, the row is appended whole and synced, and nothing here replaces,
// truncates or removes a file or a row another writer made.

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"regexp"
	"syscall"
	"time"
)

const (
	browserMCPArtifactIndex = "index.jsonl"
	// browserMCPArtifactIndexMax, browserMCPArtifactLineMax and browserMCPArtifactScanMax bound writes, individual rows and reads.
	browserMCPArtifactIndexMax = 16 << 20
	browserMCPArtifactLineMax  = 64 << 10
	browserMCPArtifactScanMax  = 2 * browserMCPArtifactIndexMax
	// browserMCPArtifactShareMax limits the bytes in one shared file.
	browserMCPArtifactShareMax = 25 << 20
	browserMCPArtifactShare    = "share"
	browserMCPArtifactStamp    = "2006-01-02T15:04:05Z"
)

var (
	browserMCPArtifactFile   = regexp.MustCompile(`^([0-9a-f]{16})\.[a-z0-9]{1,8}$`)
	browserMCPArtifactID     = regexp.MustCompile(`^[0-9a-f]{16}$`)
	browserMCPArtifactSHA256 = regexp.MustCompile(`^[0-9a-f]{64}$`)
)

// browserMCPShareRow fixes the key order for a published image.
type browserMCPShareRow struct {
	ID      string `json:"id"`
	Time    string `json:"time"`
	Source  string `json:"source"`
	Session string `json:"session"`
	Name    string `json:"name"`
	Size    int64  `json:"size"`
	SHA256  string `json:"sha256"`
	MIME    string `json:"mime"`
}

// browserMCPShareRef is the latest share row of one (id, session): the size, digest and type it describes.
type browserMCPShareRef struct {
	size   int64
	sha256 string
	mime   string
}

// browserMCPImagePublish keeps each image as one <id>.<ext> file and one share
// row of (id, session), in order, under one lock hold. Every image is checked
// before any is installed: a file already kept is reused only when it is the
// id's one regular 0600 file of the same size and full SHA-256, and a
// reference of (id, session) is reused only when its row
// names the same size, SHA-256 and MIME type; any other is a refusal, never a
// replacement. So the same bytes shared twice by one session index once and by two sessions twice.
func browserMCPImagePublish(dir, session string, images []browserMCPImageStaged, now time.Time) ([]browserMCPImageResult, error) {
	type step struct {
		image          browserMCPImageStaged
		id, digest     string
		install, index bool
	}
	var results []browserMCPImageResult
	err := browserMCPArtifactLocked(dir, func() error {
		refs, err := browserMCPShareRefs(dir, session)
		if err != nil {
			return err
		}
		steps := make([]step, 0, len(images))
		planned := map[string]bool{}
		for _, image := range images {
			if len(image.data) == 0 || len(image.data) > browserMCPArtifactShareMax {
				return errors.New("generate_image: an image is outside the size the artifact store shares.")
			}
			sum := sha256.Sum256(image.data)
			digest := hex.EncodeToString(sum[:])
			s := step{image: image, id: digest[:16], digest: digest}
			want := browserMCPShareRef{size: int64(len(image.data)), sha256: digest, mime: image.mime}
			if ref, ok := refs[s.id]; ok {
				if ref.size != want.size || ref.sha256 != want.sha256 || ref.mime != want.mime {
					return fmt.Errorf("generate_image: this session already shares id %s as another size, digest or type; nothing was published.", s.id)
				}
			} else {
				s.index, refs[s.id] = true, want
			}
			if !planned[s.id] {
				missing, err := browserMCPShareFileMissing(dir, s.id, image.data, digest)
				if err != nil {
					return err
				}
				s.install, planned[s.id] = missing, true
			}
			steps = append(steps, s)
		}
		for _, s := range steps {
			if s.install {
				if err := browserMCPInstallFile(dir, s.id+"."+s.image.ext, s.image.data); err != nil {
					return err
				}
			}
			if s.index {
				row := browserMCPShareRow{ID: s.id, Time: now.UTC().Format(browserMCPArtifactStamp), Source: browserMCPArtifactShare,
					Session: session, Name: "generated-" + s.id + "." + s.image.ext, Size: int64(len(s.image.data)), SHA256: s.digest, MIME: s.image.mime}
				if err := browserMCPAppendRow(dir, row); err != nil {
					return err
				}
			}
			results = append(results, browserMCPImageResult{ID: s.id, Size: int64(len(s.image.data)), MIME: s.image.mime})
		}
		return nil
	})
	if err != nil {
		return nil, err
	}
	return results, nil
}

// browserMCPShareFileMissing reports whether the id has no file, so data is
// to be installed; otherwise it accepts only one regular 0600 file, read
// without following a link, whose bytes hash to digest, and refuses any other.
func browserMCPShareFileMissing(dir, id string, data []byte, digest string) (bool, error) {
	conflict := fmt.Errorf("generate_image: the artifact store already holds a different file under id %s (other bytes, or not mode 0600); nothing was replaced.", id)
	entries, err := os.ReadDir(dir)
	if err != nil {
		return false, errors.New("generate_image: the artifact directory could not be listed.")
	}
	var present []string
	for _, entry := range entries {
		if match := browserMCPArtifactFile.FindStringSubmatch(entry.Name()); match != nil && match[1] == id {
			present = append(present, filepath.Join(dir, entry.Name()))
		}
	}
	switch len(present) {
	case 0:
		return true, nil
	case 1:
		file, err := os.OpenFile(present[0], os.O_RDONLY|syscall.O_NOFOLLOW|syscall.O_NONBLOCK, 0)
		if err != nil {
			return false, conflict
		}
		defer file.Close()
		info, err := file.Stat()
		// The whole mode must be 0600: a non-regular type or a setuid, setgid or sticky bit refuses, which Perm() alone would drop.
		if err != nil || info.Mode() != 0o600 || info.Size() != int64(len(data)) {
			return false, conflict
		}
		kept, err := io.ReadAll(io.LimitReader(file, int64(len(data))+1)) // bound: the image's size plus one byte
		if err != nil || len(kept) != len(data) {
			return false, conflict
		}
		if sum := sha256.Sum256(kept); hex.EncodeToString(sum[:]) != digest {
			return false, conflict
		}
		return false, nil
	}
	return false, conflict
}

// browserMCPInstallFile writes a synced 0600 temporary file and links it to
// name, which fails rather than replace a file of that name; the temporary
// name is removed on every return and the directory is synced.
func browserMCPInstallFile(dir, name string, data []byte) error {
	failed := errors.New("generate_image: the image could not be saved to the artifact store.")
	temp := filepath.Join(dir, fmt.Sprintf("%s%s-%d", browserMCPArtifactTemp, name, os.Getpid()))
	if err := browserMCPWriteSynced(temp, data); err != nil {
		return failed
	}
	linkErr := os.Link(temp, filepath.Join(dir, name))
	removeErr := os.Remove(temp)
	if linkErr != nil || removeErr != nil || browserMCPSyncDir(dir) != nil {
		return failed
	}
	return nil
}

// browserMCPShareRefs reads index.jsonl, within
// browserMCPArtifactScanMax bytes, and returns the latest row of each share
// reference of session by id; a malformed or over-long line counts for nothing.
func browserMCPShareRefs(dir, session string) (map[string]browserMCPShareRef, error) {
	refs := map[string]browserMCPShareRef{}
	file, err := os.OpenFile(filepath.Join(dir, browserMCPArtifactIndex), os.O_RDONLY|syscall.O_NOFOLLOW|syscall.O_NONBLOCK, 0)
	if errors.Is(err, os.ErrNotExist) {
		return refs, nil
	}
	unreadable := errors.New("generate_image: the artifact index could not be read; nothing was published.")
	if err != nil {
		return nil, unreadable
	}
	defer file.Close()
	info, err := file.Stat()
	if err != nil || !info.Mode().IsRegular() {
		return nil, unreadable
	}
	if info.Size() > browserMCPArtifactScanMax {
		return nil, errors.New("generate_image: the artifact index is over the size one command reads; nothing was published.")
	}
	data, err := io.ReadAll(io.LimitReader(file, browserMCPArtifactScanMax+1)) // bound: browserMCPArtifactScanMax
	if err != nil || len(data) > browserMCPArtifactScanMax {
		return nil, unreadable
	}
	for _, line := range bytes.Split(data, []byte("\n")) {
		if len(line) == 0 || len(line) > browserMCPArtifactLineMax {
			continue
		}
		if id, ref, ok := browserMCPShareRowOf(line, session); ok {
			refs[id] = ref
		}
	}
	return refs, nil
}

// browserMCPShareRowOf reads a session share row: its id, size, digest and type, or false for any other or malformed line.
func browserMCPShareRowOf(line []byte, session string) (string, browserMCPShareRef, bool) {
	var row map[string]json.RawMessage
	if json.Unmarshal(line, &row) != nil {
		return "", browserMCPShareRef{}, false
	}
	text := func(key string) (string, bool) {
		var value string
		raw, ok := row[key]
		ok = ok && len(raw) > 0 && raw[0] == '"' && json.Unmarshal(raw, &value) == nil
		return value, ok
	}
	id, okID := text("id")
	source, okSource := text("source")
	rowSession, okSession := text("session")
	_, okName := text("name")
	mime, okMIME := text("mime")
	digest, okDigest := text("sha256")
	_, okTime := text("time")
	size, okSize := browserMCPJSONInt(row["size"])
	if !okID || !browserMCPArtifactID.MatchString(id) || !okSource || source != browserMCPArtifactShare || !okSession ||
		rowSession != session || !okName || !okMIME || !okDigest || !browserMCPArtifactSHA256.MatchString(digest) ||
		digest[:16] != id || !okTime || !okSize {
		return "", browserMCPShareRef{}, false
	}
	return id, browserMCPShareRef{size: size, sha256: digest, mime: mime}, true
}

// browserMCPAppendRow bounds the index before appending:
// a row over browserMCPArtifactLineMax, or one that would take the index past
// browserMCPArtifactIndexMax, is refused with nothing written, because this
// writer never rewrites the index; a tail a crash left without its newline is
// closed first so it stays its own malformed line.
func browserMCPAppendRow(dir string, row browserMCPShareRow) error {
	encoded, err := json.Marshal(row)
	if err != nil || len(encoded) > browserMCPArtifactLineMax {
		return errors.New("generate_image: the artifact row is over the line a reader parses; nothing was published.")
	}
	encoded = append(encoded, '\n')
	path := filepath.Join(dir, browserMCPArtifactIndex)
	_, statErr := os.Lstat(path)
	created := errors.Is(statErr, os.ErrNotExist)
	file, err := os.OpenFile(path, os.O_RDWR|os.O_APPEND|os.O_CREATE|syscall.O_NOFOLLOW, 0o600)
	failed := errors.New("generate_image: the artifact index could not be appended; the file remains. Inspect the artifact directory.")
	if err != nil {
		return failed
	}
	defer file.Close()
	info, err := file.Stat()
	if err != nil || !info.Mode().IsRegular() {
		return failed
	}
	if info.Size()+1+int64(len(encoded)) > browserMCPArtifactIndexMax {
		return errors.New("generate_image: the artifact index is full; clear space in the artifact directory, then retry.")
	}
	if info.Size() > 0 {
		last := make([]byte, 1)
		if _, err := file.ReadAt(last, info.Size()-1); err != nil {
			return failed
		}
		if last[0] != '\n' {
			encoded = append([]byte("\n"), encoded...)
		}
	}
	written, err := file.Write(encoded)
	if err != nil && written == 0 {
		return failed
	}
	if err != nil || file.Sync() != nil || (created && browserMCPSyncDir(dir) != nil) {
		return errors.New("generate_image: the artifact row was written but not confirmed on disk, so it may stand; inspect the artifact directory to confirm.")
	}
	return nil
}
