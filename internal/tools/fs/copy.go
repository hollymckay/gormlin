package fs

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
)

func rejectSameFile(source, destination string) error {
	src, err := os.Stat(source)
	if err != nil {
		return err
	}
	dst, err := os.Stat(destination)
	if os.IsNotExist(err) {
		return nil
	}
	if err != nil {
		return err
	}
	if os.SameFile(src, dst) {
		return fmt.Errorf("source and destination refer to the same file (including link aliases)")
	}
	return nil
}

type copiedIdentity struct {
	info os.FileInfo
	hash string
}

func (s *copiedIdentity) check(path string) error {
	f, err := os.Open(path)
	if err != nil {
		return err
	}
	defer f.Close()
	info, err := f.Stat()
	if err != nil {
		return err
	}
	if !os.SameFile(s.info, info) || s.info.ModTime() != info.ModTime() || s.info.Size() != info.Size() {
		return fmt.Errorf("source identity or metadata changed during copy")
	}
	hash := sha256.New()
	if _, err := io.Copy(hash, f); err != nil {
		return err
	}
	if hex.EncodeToString(hash.Sum(nil)) != s.hash {
		return fmt.Errorf("source bytes changed during copy")
	}
	return nil
}

// Copy to a sibling stage first. No destination is ever opened with O_TRUNC.
func copyFile(ctx context.Context, source, destination string, overwrite bool) (*copiedIdentity, error) {
	in, err := os.Open(source)
	if err != nil {
		return nil, err
	}
	defer in.Close()
	info, err := in.Stat()
	if err != nil {
		return nil, err
	}
	if !info.Mode().IsRegular() {
		return nil, fmt.Errorf("copy requires a regular source file")
	}
	if err := rejectSameFile(source, destination); err != nil {
		return nil, err
	}
	// Copy overwrite follows destination symlinks just as content writes do.
	if overwrite {
		destination, err = contentTarget(destination)
		if err != nil {
			return nil, err
		}
	}
	var destinationInfo os.FileInfo
	if overwrite {
		destinationInfo, err = os.Stat(destination)
		if err != nil && !os.IsNotExist(err) {
			return nil, err
		}
	}
	out, err := os.CreateTemp(filepath.Dir(destination), ".gormlin-fs-*")
	if err != nil {
		return nil, err
	}
	stage := out.Name()
	keepStage := false
	defer func() {
		if !keepStage {
			removeStage(stage)
		}
	}()
	if err = out.Close(); err != nil {
		return nil, err
	}
	mode := os.FileMode(0644)
	if destinationInfo != nil {
		mode = destinationInfo.Mode() & (os.ModePerm | os.ModeSetuid | os.ModeSetgid | os.ModeSticky)
	}
	out, err = os.OpenFile(stage, os.O_WRONLY|os.O_TRUNC, mode)
	if err != nil {
		return nil, err
	}
	hash := sha256.New()
	_, err = io.Copy(io.MultiWriter(out, hash), in)
	if err == nil {
		err = out.Chmod(mode)
	}
	if err == nil && destinationInfo != nil {
		err = preserveMetadata(destination, stage, destinationInfo)
	}
	if err == nil {
		err = out.Sync()
	}
	closeErr := out.Close()
	if err != nil {
		return nil, err
	}
	if closeErr != nil {
		return nil, closeErr
	}
	copied := &copiedIdentity{info: info, hash: hex.EncodeToString(hash.Sum(nil))}
	if err := copied.check(source); err != nil {
		return nil, err
	}
	if err := rejectSameFile(source, destination); err != nil {
		return nil, err
	}
	if ctx != nil && ctx.Err() != nil {
		return nil, ctx.Err()
	}
	if overwrite {
		// An overwrite destination was resolved by contentTarget above; the
		// resolved path must still resolve to itself before the stage replaces it.
		if err := recheckContentTarget(destination); err != nil {
			return nil, err
		}
	}
	if err := publishReplacement(stage, destination, overwrite && destinationInfo != nil); err != nil {
		var uncertain *publicationUncertain
		keepStage = errors.As(err, &uncertain)
		return nil, err
	}
	return copied, nil
}
