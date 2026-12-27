package review

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"strconv"
	"strings"
)

// A change of several hundred files is read with a few git commands for all of
// them, not several per file: starting git is what takes the time.

// gitBatchBytes is how much file content one git command is given or asked for.
const gitBatchBytes = 32 << 20

// gitEntry is one file as a commit or the index records it.
type gitEntry struct{ mode, kind, oid string }

// treeEntries is every file of a commit by path.
func treeEntries(ctx context.Context, root, commit string) (map[string]gitEntry, error) {
	data, err := gitOutput(ctx, root, 0, "ls-tree", "-r", "-z", commit)
	if err != nil {
		return nil, err
	}
	return parseEntries(data, func(fields []string) gitEntry { return gitEntry{fields[0], fields[1], fields[2]} })
}

// indexEntries is every staged file by path. A path with an unresolved merge
// has more than one entry and is kept with kind "conflict".
func indexEntries(ctx context.Context, root string) (map[string]gitEntry, error) {
	data, err := gitOutput(ctx, root, 0, "ls-files", "--stage", "-z")
	if err != nil {
		return nil, err
	}
	return parseEntries(data, func(fields []string) gitEntry {
		if fields[2] != "0" {
			return gitEntry{fields[0], "conflict", fields[1]}
		}
		return gitEntry{fields[0], "blob", fields[1]}
	})
}

func parseEntries(data []byte, entry func(fields []string) gitEntry) (map[string]gitEntry, error) {
	out := map[string]gitEntry{}
	for line := range strings.SplitSeq(strings.TrimSuffix(string(data), "\x00"), "\x00") {
		if line == "" {
			continue
		}
		header, path, ok := strings.Cut(line, "\t")
		fields := strings.Fields(header)
		if !ok || len(fields) != 3 {
			return nil, fmt.Errorf("review: unexpected git listing entry %q", line)
		}
		out[path] = entry(fields)
	}
	return out, nil
}

// images reads the files at paths from entries; an absent path is the zero
// image. A file over MaxFileBytes keeps its size and hash, not its content.
func images(ctx context.Context, root string, entries map[string]gitEntry, paths []string) (map[string]FileImage, error) {
	wanted := map[string]FileImage{}
	var oids []string
	for _, path := range paths {
		entry, ok := entries[path]
		if !ok {
			continue
		}
		if entry.kind != "blob" {
			return nil, fmt.Errorf("review: %s is a %s, not one file", path, entry.kind)
		}
		if _, seen := wanted[entry.oid]; !seen {
			wanted[entry.oid] = FileImage{}
			oids = append(oids, entry.oid)
		}
	}
	sizes, err := blobSizes(ctx, root, oids)
	if err != nil {
		return nil, err
	}
	var batch []string
	held := int64(0)
	flush := func() error {
		if len(batch) == 0 {
			return nil
		}
		data, err := gitInvocation(ctx, root, 0, "", []byte(strings.Join(batch, "\n")+"\n"), "cat-file", "--batch")
		if err != nil {
			return err
		}
		for _, oid := range batch {
			_, rest, ok := bytes.Cut(data, []byte("\n"))
			size := int(sizes[oid])
			if !ok || len(rest) < size+1 {
				return errors.New("review: git returned less file content than it announced")
			}
			content := bytes.Clone(rest[:size])
			wanted[oid] = FileImage{SHA256: digest(content), Content: content}
			data = rest[size+1:]
		}
		batch, held = nil, 0
		return nil
	}
	for _, oid := range oids {
		size, ok := sizes[oid]
		if !ok {
			return nil, fmt.Errorf("review: git has no file content %s", oid)
		}
		if size > MaxFileBytes {
			sum, err := gitBlob(ctx, root, oid, io.Discard)
			if err != nil {
				return nil, err
			}
			// oid is a field of the one listing string, so storing it as-is would keep
			// that whole listing alive behind this one image.
			wanted[oid] = FileImage{SHA256: sum, Size: size, Blob: strings.Clone(oid)}
			continue
		}
		batch, held = append(batch, oid), held+size
		if held >= gitBatchBytes {
			if err := flush(); err != nil {
				return nil, err
			}
		}
	}
	if err := flush(); err != nil {
		return nil, err
	}
	out := make(map[string]FileImage, len(paths))
	for _, path := range paths {
		if entry, ok := entries[path]; ok {
			image := wanted[entry.oid]
			// The mode is a field of the one listing string; clone it so the caller's
			// image does not retain that listing.
			image.Exists, image.Mode = true, strings.Clone(entry.mode)
			out[path] = image
		}
	}
	return out, nil
}

// blobSizes is the size of each object git holds; one it does not hold is absent.
func blobSizes(ctx context.Context, root string, oids []string) (map[string]int64, error) {
	out := make(map[string]int64, len(oids))
	if len(oids) == 0 {
		return out, nil
	}
	data, err := gitInvocation(ctx, root, 0, "", []byte(strings.Join(oids, "\n")+"\n"), "cat-file", "--batch-check=%(objectname) %(objectsize)")
	if err != nil {
		return nil, err
	}
	for line := range strings.Lines(string(data)) {
		if oid, size, ok := strings.Cut(strings.TrimSpace(line), " "); ok {
			if n, err := strconv.ParseInt(size, 10, 64); err == nil {
				out[oid] = n
			}
		}
	}
	return out, nil
}

func committedImages(ctx context.Context, root, commit string, paths []string) (map[string]FileImage, error) {
	entries, err := treeEntries(ctx, root, commit)
	if err != nil {
		return nil, err
	}
	return images(ctx, root, entries, paths)
}

// checkoutImages is the staged and the working file at each path.
func checkoutImages(ctx context.Context, root string, paths []string, config FileSemantics) (staged, working map[string]FileImage, err error) {
	entries, err := indexEntries(ctx, root)
	if err != nil {
		return nil, nil, err
	}
	if staged, err = images(ctx, root, entries, paths); err != nil {
		return nil, nil, err
	}
	working = make(map[string]FileImage, len(paths))
	for _, path := range paths {
		image, err := workingImageContext(ctx, root, path)
		if err != nil {
			return nil, nil, err
		}
		working[path] = withIndexMode(image, staged[path], config)
	}
	return staged, working, nil
}

func filePathsOf(files []FileChange) []string {
	paths := make([]string, len(files))
	for i, file := range files {
		paths[i] = file.Path
	}
	return paths
}
