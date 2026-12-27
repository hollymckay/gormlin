package workspace

import (
	"os"
	"path/filepath"
)

// DefaultFolder returns the folder Gormlin in the person's home, creating it
// when it is not there. An app started from Finder, the Dock or a desktop entry
// can stand in "/", the whole disk; agents then work here instead.
func DefaultFolder() (Root, error) {
	home, err := os.UserHomeDir()
	if err != nil {
		return Root{}, err
	}
	path := filepath.Join(home, "Gormlin")
	if err := os.MkdirAll(path, 0o755); err != nil {
		return Root{}, err
	}
	return Root{Path: path, Source: SourceDefaultFolder}, nil
}
