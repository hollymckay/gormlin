package artifact

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"os"
	"path/filepath"
	"sort"
	"time"

	"github.com/jeffpierce/gormlin/internal/objects"
)

func (s *Store) Get(ctx context.Context, id string, version int) (Document, error) {
	row, err := s.load(id)
	if err != nil {
		return Document{}, err
	}
	meta, err := versionAt(row, version)
	if err != nil {
		return Document{}, err
	}
	meta = normalizeLegacy(meta)
	return Document{Version: meta}, nil
}
func (s *Store) LegacyKind(id string) string {
	row, err := s.load(id)
	if err != nil || len(row.Versions) == 0 {
		return ""
	}
	v := row.Versions[len(row.Versions)-1]
	if v.Family == "" && legacyTextKind(v.Kind) {
		return v.Kind
	}
	return ""
}
func (s *Store) ReadContent(ctx context.Context, doc Document) (string, error) {
	objectsStore := s.Objects
	objectsStore.Limit = MaxFile
	data, err := objectsStore.Read(ctx, objects.Ref{Digest: doc.Digest, MediaType: doc.MediaType, Size: doc.Size})
	return string(data), err
}
func (s *Store) Receipt(id string, version int, doc Document) Receipt {
	return receipt(id, version, doc.Version)
}
func (s *Store) List(conversation string, offset, limit int) ([]Receipt, int, error) {
	entries, err := os.ReadDir(s.Root)
	if errors.Is(err, os.ErrNotExist) {
		return nil, 0, nil
	}
	if err != nil {
		return nil, 0, err
	}
	all := make([]Receipt, 0, len(entries))
	skipped := 0
	var first string
	for _, entry := range entries {
		if entry.IsDir() || filepath.Ext(entry.Name()) != ".json" {
			continue
		}
		data, readErr := os.ReadFile(filepath.Join(s.Root, entry.Name()))
		var row manifest
		if readErr == nil {
			readErr = json.Unmarshal(data, &row)
		}
		if readErr != nil {
			skipped++
			if skipped == 1 {
				first = fmt.Sprintf("%s: %v", entry.Name(), readErr)
			}
			continue
		}
		if len(row.Versions) == 0 {
			continue
		}
		meta := normalizeLegacy(row.Versions[len(row.Versions)-1])
		if meta.Conversation != conversation {
			continue
		}
		all = append(all, receipt(row.ID, meta.Version, meta))
	}
	if skipped > 0 {
		slog.Warn("artifact manifest skipped", "module", "artifact", "skipped", skipped, "first", first)
	}
	sort.Slice(all, func(i, j int) bool {
		a, _ := time.Parse(time.RFC3339Nano, all[i].CreatedAt)
		b, _ := time.Parse(time.RFC3339Nano, all[j].CreatedAt)
		if a.Equal(b) {
			return all[i].ID > all[j].ID
		}
		return a.After(b)
	})
	total := len(all)
	if offset < 0 {
		offset = 0
	}
	if offset >= total {
		return []Receipt{}, total, nil
	}
	all = all[offset:]
	if limit > 0 && len(all) > limit {
		all = all[:limit]
	}
	page := make([]Receipt, 0, len(all))
	used := 2
	for _, item := range all {
		b, _ := json.Marshal(item)
		if len(page) > 0 && used+len(b)+1 > 14<<10 {
			break
		}
		page = append(page, item)
		used += len(b) + 1
	}
	return page, total, nil
}
