package introspect

import (
	"bufio"
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/jeffpierce/gormlin/internal/diag"
)

// LogSource resolves the applied log path and retention on every tool call.
// The caller cannot supply or override either path.
type LogSource func(context.Context) (diag.RetentionInfo, error)

type logFile struct {
	path       string
	compressed bool
	closed     bool
	start      int64
	end        int64
	legacy     int
	bytes      int64
}

func logFiles(info diag.RetentionInfo) ([]logFile, error) {
	if strings.TrimSpace(info.Directory) == "" || strings.TrimSpace(info.ActivePath) == "" {
		return nil, fmt.Errorf("log path is unavailable")
	}
	if !directChild(info.Directory, info.ActivePath) {
		return nil, fmt.Errorf("configured log file is not directly inside its log directory")
	}
	active := filepath.Base(info.ActivePath)
	segments := make([]logFile, 0, len(info.Segments)+1)
	for _, segment := range info.Segments {
		if !directChild(info.Directory, segment.Path) {
			return nil, fmt.Errorf("retention source returned a log segment outside its log directory")
		}
		name := filepath.Base(segment.Path)
		item := logFile{path: segment.Path, compressed: segment.Compressed, closed: true}
		if !segment.Start.IsZero() {
			item.start = segment.Start.UnixNano()
		}
		if !segment.End.IsZero() {
			item.end = segment.End.UnixNano()
		}
		if segment.Compressed {
			start, end, ok := compressedRange(active, name)
			if !ok {
				return nil, fmt.Errorf("retention source returned a non-sibling compressed log segment")
			}
			if item.start == 0 {
				item.start = start
			}
			if item.end == 0 {
				item.end = end
			}
			item.bytes = segment.CompressedBytes
			segments = append(segments, item)
			continue
		}
		index, ok := legacyIndex(active, name)
		if !ok {
			return nil, fmt.Errorf("retention source returned a non-sibling legacy log segment")
		}
		item.legacy = index
		item.bytes = segment.UncompressedBytes
		segments = append(segments, item)
	}
	// New segments are ordered by their time range; path.1 is the newest
	// legacy segment, with the number increasing into the past.
	sortLogFiles(segments)
	return append([]logFile{{path: info.ActivePath}}, segments...), nil
}

func directChild(directory, path string) bool {
	relative, err := filepath.Rel(filepath.Clean(directory), filepath.Clean(path))
	return err == nil && relative != "." && filepath.Dir(relative) == "." && !strings.HasPrefix(relative, ".."+string(filepath.Separator))
}

func legacyIndex(active, name string) (int, bool) {
	if !strings.HasPrefix(name, active+".") {
		return 0, false
	}
	value := strings.TrimPrefix(name, active+".")
	if value == "" || strings.TrimLeft(value, "0123456789") != "" {
		return 0, false
	}
	index, err := strconv.Atoi(value)
	return index, err == nil && index > 0
}

func compressedRange(active, name string) (int64, int64, bool) {
	pattern := regexp.MustCompile(`^` + regexp.QuoteMeta(active) + `\.segment-([0-9]+)-([0-9]+)\.gz$`)
	match := pattern.FindStringSubmatch(name)
	if len(match) != 3 {
		return 0, 0, false
	}
	start, errStart := strconv.ParseInt(match[1], 10, 64)
	end, errEnd := strconv.ParseInt(match[2], 10, 64)
	return start, end, errStart == nil && errEnd == nil && start <= end
}

func sortLogFiles(files []logFile) {
	sort.SliceStable(files, func(i, j int) bool {
		a, b := files[i], files[j]
		if a.end != 0 || b.end != 0 {
			return a.end > b.end
		}
		if a.legacy != 0 && b.legacy != 0 {
			return a.legacy < b.legacy
		}
		return a.path > b.path
	})
}

func legacyTimeRange(ctx context.Context, item logFile) (_ time.Time, _ time.Time, _ bool, scanErr error) {
	if err := ctx.Err(); err != nil {
		return time.Time{}, time.Time{}, false, err
	}
	file, _, err := openRegular(item.path)
	if errors.Is(err, os.ErrNotExist) {
		return time.Time{}, time.Time{}, false, fmt.Errorf("legacy segment rotated or was pruned during range inspection")
	}
	if err != nil {
		return time.Time{}, time.Time{}, false, err
	}
	reader, err := openLogReader(ctx, file, item.compressed, nil)
	if err != nil {
		return time.Time{}, time.Time{}, false, err
	}
	defer func() {
		if err := reader.Close(); err != nil {
			scanErr = errors.Join(scanErr, fmt.Errorf("close legacy Gormlin log: %w", err))
		}
	}()
	buffered := bufio.NewReaderSize(reader, 64*1024)
	var first, last time.Time
	var scratch []byte
	for {
		line, tooLong, err := readLogLine(buffered, scratch)
		if errors.Is(err, io.EOF) {
			break
		}
		if err != nil {
			return time.Time{}, time.Time{}, false, fmt.Errorf("scan legacy log time range: %w", err)
		}
		scratch = line[:0]
		if err := ctx.Err(); err != nil {
			return time.Time{}, time.Time{}, false, err
		}
		if tooLong {
			continue
		}
		stamp, ok := logTimestamp(string(line))
		if !ok {
			continue
		}
		if first.IsZero() {
			first = stamp
		}
		last = stamp
	}
	return first, last, !first.IsZero(), nil
}
