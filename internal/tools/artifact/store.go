package artifact

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"runtime"
	"sync"
	"syscall"
	"time"

	"github.com/jeffpierce/gormlin/internal/objects"
)

const (
	MaxContent = 1 << 20
	MaxFile    = 128 << 20
)

type Version struct {
	Version      int    `json:"version"`
	Title        string `json:"title"`
	Kind         string `json:"kind,omitempty"`
	Family       string `json:"family,omitempty"`
	MediaType    string `json:"media_type,omitempty"`
	Filename     string `json:"filename,omitempty"`
	Language     string `json:"language,omitempty"`
	Digest       string `json:"digest"`
	Size         int64  `json:"size"`
	URI          string `json:"uri,omitempty"`
	Conversation string `json:"conversation"`
	Author       string `json:"author_agent"`
	Operation    string `json:"operation_id"`
	CreatedAt    string `json:"created_at,omitempty"`
}

type manifest struct {
	ID       string    `json:"id"`
	Versions []Version `json:"versions"`
}
type Document struct {
	Version
	Content string `json:"content,omitempty"`
}
type Receipt struct {
	Schema       string `json:"schema"`
	ID           string `json:"id"`
	Version      int    `json:"version"`
	Title        string `json:"title"`
	Family       string `json:"family"`
	MediaType    string `json:"media_type"`
	Filename     string `json:"filename"`
	Language     string `json:"language,omitempty"`
	Digest       string `json:"digest"`
	Size         int64  `json:"size"`
	URI          string `json:"uri"`
	Conversation string `json:"conversation"`
	Author       string `json:"author_agent"`
	Operation    string `json:"operation_id"`
	CreatedAt    string `json:"created_at"`
}
type Store struct {
	Root    string
	Objects objects.Store
	mu      sync.Mutex
}

func (s *Store) Create(ctx context.Context, id, title, kind, content, conversation, author, operation string) (Document, error) {
	family, media, filename, language := legacyKind(kind)
	return s.CreateBytes(ctx, id, title, family, media, filename, language, []byte(content), conversation, author, operation)
}
func (s *Store) CreateBytes(ctx context.Context, id, title, family, media, filename, language string, data []byte, conversation, author, operation string) (Document, error) {
	if !validID(id) {
		return Document{}, fmt.Errorf("invalid artifact id")
	}
	if err := validate(title, family, int64(len(data))); err != nil {
		return Document{}, err
	}
	if err := os.MkdirAll(s.Root, 0700); err != nil {
		return Document{}, err
	}
	return s.write(ctx, manifest{ID: id}, title, family, media, filename, language, data, conversation, author, operation)
}
func (s *Store) CreateFile(ctx context.Context, id, title, family, media, filename, language string, f *os.File, conversation, author, operation string) (Document, error) {
	if !validID(id) {
		return Document{}, fmt.Errorf("invalid artifact id")
	}
	info, err := f.Stat()
	if err != nil {
		return Document{}, err
	}
	if !info.Mode().IsRegular() || info.Size() > MaxFile {
		return Document{}, fmt.Errorf("ERR-ARTIFACT-OVERSIZE: source file exceeds 128 MiB or is not regular")
	}
	if err := validate(title, family, info.Size()); err != nil {
		return Document{}, err
	}
	if err := os.MkdirAll(s.Root, 0700); err != nil {
		return Document{}, err
	}
	return s.writeReader(ctx, manifest{ID: id}, title, family, media, filename, language, f, info.Size(), "", conversation, author, operation)
}
func (s *Store) Update(ctx context.Context, id, title, kind, content, conversation, author, operation string) (Document, error) {
	var family, media, filename, language string
	if kind != "" {
		family, media, filename, language = legacyKind(kind)
	}
	return s.UpdateBytes(ctx, id, title, family, media, filename, language, []byte(content), conversation, author, operation)
}
func (s *Store) UpdateBytes(ctx context.Context, id, title, family, media, filename, language string, data []byte, conversation, author, operation string) (Document, error) {
	s.mu.Lock()
	row, err := s.load(id)
	s.mu.Unlock()
	if err != nil {
		return Document{}, err
	}
	if len(row.Versions) == 0 {
		return Document{}, fmt.Errorf("artifact has no stored versions")
	}
	previous := row.Versions[len(row.Versions)-1]
	previous = normalizeLegacy(previous)
	familyGiven := family != ""
	if title == "" {
		title = previous.Title
	}
	if family == "" {
		family = familyFor(previous)
	}
	if media == "" {
		media = mediaFor(previous)
	}
	if filename == "" {
		filename = compatibleFilename(previous.Filename, family, media)
	}
	language = updateLanguage(language, familyGiven, previous.Language)
	if err := validate(title, family, int64(len(data))); err != nil {
		return Document{}, err
	}
	return s.write(ctx, row, title, family, media, filename, language, data, conversation, author, operation)
}
func (s *Store) UpdateFile(ctx context.Context, id, title, family, media, filename, language string, f *os.File, conversation, author, operation string) (Document, error) {
	info, err := f.Stat()
	if err != nil {
		return Document{}, err
	}
	if !info.Mode().IsRegular() || info.Size() > MaxFile {
		return Document{}, fmt.Errorf("ERR-ARTIFACT-OVERSIZE: source file exceeds 128 MiB or is not regular")
	}
	if !validID(id) {
		return Document{}, fmt.Errorf("invalid artifact id")
	}
	s.mu.Lock()
	row, err := s.load(id)
	s.mu.Unlock()
	if err != nil {
		return Document{}, err
	}
	if len(row.Versions) == 0 {
		return Document{}, fmt.Errorf("artifact has no stored versions")
	}
	previous := normalizeLegacy(row.Versions[len(row.Versions)-1])
	familyGiven := family != ""
	if title == "" {
		title = previous.Title
	}
	if family == "" {
		family = familyFor(previous)
	}
	if media == "" {
		media = mediaFor(previous)
	}
	if filename == "" {
		filename = compatibleFilename(previous.Filename, family, media)
	}
	language = updateLanguage(language, familyGiven, previous.Language)
	if err := validate(title, family, info.Size()); err != nil {
		return Document{}, err
	}
	return s.writeReader(ctx, row, title, family, media, filename, language, f, info.Size(), "", conversation, author, operation)
}
func (s *Store) write(ctx context.Context, row manifest, title, family, media, filename, language string, data []byte, conversation, author, operation string) (Document, error) {
	return s.writeReader(ctx, row, title, family, media, filename, language, bytes.NewReader(data), int64(len(data)), "", conversation, author, operation)
}
func (s *Store) writeReader(ctx context.Context, row manifest, title, family, media, filename, language string, input io.Reader, size int64, content, conversation, author, operation string) (Document, error) {
	if seeker, ok := input.(io.Seeker); ok {
		if _, err := seeker.Seek(0, io.SeekStart); err != nil {
			return Document{}, err
		}
	}
	objectsStore := s.Objects
	objectsStore.Limit = MaxFile
	release := objects.HoldPublication()
	defer release()
	ref, err := objectsStore.PutReader(ctx, input, media)
	if err != nil {
		return Document{}, err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if len(row.Versions) == 0 {
		if _, statErr := os.Stat(s.path(row.ID)); statErr == nil {
			return Document{}, fmt.Errorf("artifact id already exists")
		} else if !errors.Is(statErr, os.ErrNotExist) {
			return Document{}, statErr
		}
	} else {
		current, loadErr := s.load(row.ID)
		if loadErr != nil {
			return Document{}, loadErr
		}
		row = current
	}
	meta := Version{Version: len(row.Versions) + 1, Title: title, Family: family, MediaType: media, Filename: filename, Language: language, Digest: ref.Digest, Size: ref.Size, URI: objectsStore.URI(ref), Conversation: conversation, Author: author, Operation: operation, CreatedAt: time.Now().UTC().Format(time.RFC3339Nano)}
	switch family {
	case "html", "svg", "markdown", "mermaid":
		meta.Kind = family
	}
	row.Versions = append(row.Versions, meta)
	encoded, err := json.Marshal(row)
	if err != nil {
		return Document{}, err
	}
	if err = atomicWrite(s.path(row.ID), encoded); err != nil {
		return Document{}, err
	}
	doc := Document{Version: meta}
	if textFamily(family) && content != "" {
		doc.Content = content
	}
	return doc, nil
}
func (s *Store) load(id string) (manifest, error) {
	if !validID(id) {
		return manifest{}, fmt.Errorf("invalid artifact id")
	}
	data, err := os.ReadFile(s.path(id))
	if err != nil {
		return manifest{}, err
	}
	var row manifest
	err = json.Unmarshal(data, &row)
	return row, err
}
func (s *Store) path(id string) string { return filepath.Join(s.Root, id+".json") }
func atomicWrite(path string, data []byte) error {
	f, err := os.CreateTemp(filepath.Dir(path), ".artifact-*.tmp")
	if err != nil {
		return err
	}
	name := f.Name()
	defer os.Remove(name)
	if _, err = f.Write(data); err == nil {
		err = f.Sync()
	}
	if closeErr := f.Close(); err == nil {
		err = closeErr
	}
	if err != nil {
		return err
	}
	if err := os.Rename(name, path); err != nil {
		return err
	}
	// The rename publishes the manifest, but MkdirAll may also have published its root.
	root := filepath.Dir(path)
	if err := manifestDirSync(root); err != nil {
		return err
	}
	return manifestDirSync(filepath.Dir(root))
}

var manifestDirSync = func(path string) error {
	if runtime.GOOS == "windows" {
		return nil
	}
	dir, err := os.Open(path)
	if err == nil {
		err = dir.Sync()
		if closeErr := dir.Close(); err == nil {
			err = closeErr
		}
	}
	if errors.Is(err, syscall.EINVAL) || errors.Is(err, syscall.ENOTSUP) {
		return nil
	}
	return err
}
