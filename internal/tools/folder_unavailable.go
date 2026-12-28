package tools

import (
	"errors"
	"fmt"
	"io/fs"
	"path/filepath"
	"strings"

	"github.com/jeffpierce/gormlin/internal/seam"
)

// needsFolder reports whether a call works in the chat's folder. While that
// folder is gone such a call is refused: a write would make the folder again.
func needsFolder(execution ExecutionContext, family, action string, resource Resource) bool {
	var paths []string
	switch {
	case family == "exec" && execution.PermissionTier.Tier == seam.PermissionTierProject:
		return true
	case family == "exec":
		paths = []string{resource.Secondary}
	case family == "fs" && action == "move":
		paths = []string{resource.Primary, resource.Secondary}
	case family == "fs":
		paths = []string{resource.Primary}
	}
	for _, path := range paths {
		if !filepath.IsAbs(path) {
			return true
		}
		if rel, err := filepath.Rel(execution.WorkspaceRoot, path); err == nil && rel != ".." && !strings.HasPrefix(rel, ".."+string(filepath.Separator)) {
			return true
		}
	}
	return false
}

func folderUnavailable(root string, cause error) string {
	if errors.Is(cause, fs.ErrNotExist) {
		return fmt.Sprintf("The folder %s is gone. Nothing was done. Ask the operator to choose another folder or to bring it back.", root)
	}
	return fmt.Sprintf("The folder %s cannot be used: %v. Nothing was done. Ask the operator to choose another folder.", root, cause)
}
