package fs

import (
	"path/filepath"
)

// byName is the folder of a mutation outside the Project tier.
func byName(path string) (*mutationFolder, string) {
	return &mutationFolder{path: filepath.Dir(path)}, filepath.Base(path)
}
