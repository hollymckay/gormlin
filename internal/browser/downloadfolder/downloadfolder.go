// Package downloadfolder decides where a browser download is saved: the
// folder the operator set in Admin, or the operating system's Downloads
// folder when none is set, and a file name in it that nothing else is using.
// A folder that cannot take the file is a typed Failure, never a download
// left waiting for a Save As dialog nobody sees (gormlin_bugs:257).
package downloadfolder

import (
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"sync"
)

// Failure codes name why a download could not be given a place to save.
const (
	CodeDefaultUnavailable = "download_folder_default_unavailable" // the OS Downloads folder could not be found or made
	CodeNotAbsolute        = "download_folder_not_absolute"
	CodeMissing            = "download_folder_missing"
	CodeNotDirectory       = "download_folder_not_directory"
	CodeNotWritable        = "download_folder_not_writable"
	CodeNoFreeName         = "download_name_unavailable"
)

// Failure is why a download was refused. Folder is the folder that was tried.
type Failure struct {
	Code   string
	Folder string
	Cause  error
}

func (f *Failure) Error() string {
	what := map[string]string{
		CodeDefaultUnavailable: "the system Downloads folder could not be found or created",
		CodeNotAbsolute:        "the download folder is not an absolute path",
		CodeMissing:            "the download folder does not exist",
		CodeNotDirectory:       "the download folder is not a folder",
		CodeNotWritable:        "the download folder cannot be written to",
		CodeNoFreeName:         "no unused file name is left for this download",
	}[f.Code]
	if what == "" {
		what = f.Code
	}
	msg := what
	if f.Folder != "" {
		msg += " (" + f.Folder + ")"
	}
	if f.Cause != nil {
		msg += ": " + f.Cause.Error()
	}
	return msg
}

func (f *Failure) Unwrap() error { return f.Cause }

// Folder resolves the folder downloads go to. configured is the Admin
// setting; empty means the operating system's Downloads folder, which is
// created when missing. A configured folder must already exist: Gormlin does
// not create a folder the operator typed, because a typo would then hide.
func Folder(configured string) (string, error) {
	configured = strings.TrimSpace(configured)
	if configured == "" {
		dir, err := Default()
		if err != nil {
			return "", &Failure{Code: CodeDefaultUnavailable, Cause: err}
		}
		if err := os.MkdirAll(dir, 0o755); err != nil {
			return "", &Failure{Code: CodeDefaultUnavailable, Folder: dir, Cause: err}
		}
		return dir, writable(dir)
	}
	if !filepath.IsAbs(configured) {
		return "", &Failure{Code: CodeNotAbsolute, Folder: configured}
	}
	info, err := os.Stat(configured)
	switch {
	case errors.Is(err, fs.ErrNotExist):
		return "", &Failure{Code: CodeMissing, Folder: configured}
	case err != nil:
		return "", &Failure{Code: CodeNotWritable, Folder: configured, Cause: err}
	case !info.IsDir():
		return "", &Failure{Code: CodeNotDirectory, Folder: configured}
	}
	return configured, writable(configured)
}

// writable proves the folder takes a file by making and removing one.
func writable(dir string) error {
	probe, err := os.CreateTemp(dir, ".gormlin-download-check-*")
	if err != nil {
		return &Failure{Code: CodeNotWritable, Folder: dir, Cause: err}
	}
	name := probe.Name()
	_ = probe.Close()
	_ = os.Remove(name)
	return nil
}

// Names hands out file names so two downloads in flight never get the same
// one. Chromium writes "<name>.crdownload" first and renames at the end, so
// an existing partial file also counts as taken.
type Names struct {
	mu       sync.Mutex
	reserved map[string]uint32 // path -> download id
}

// Pick returns a free path for name in dir, reserved for download id until
// Release: "report.pdf", then "report (1).pdf", "report (2).pdf", ...
func (n *Names) Pick(dir, name string, id uint32) (string, error) {
	base := safeName(name)
	ext := filepath.Ext(base)
	stem := strings.TrimSuffix(base, ext)
	n.mu.Lock()
	defer n.mu.Unlock()
	if n.reserved == nil {
		n.reserved = map[string]uint32{}
	}
	for i := 0; i < 1000; i++ {
		candidate := base
		if i > 0 {
			candidate = fmt.Sprintf("%s (%d)%s", stem, i, ext)
		}
		path := filepath.Join(dir, candidate)
		if owner, taken := n.reserved[path]; taken && owner != id {
			continue
		}
		if exists(path) || exists(path+".crdownload") {
			continue
		}
		n.reserved[path] = id
		return path, nil
	}
	return "", &Failure{Code: CodeNoFreeName, Folder: dir}
}

// Path returns the path reserved for download id, or "".
func (n *Names) Path(id uint32) string {
	n.mu.Lock()
	defer n.mu.Unlock()
	for path, owner := range n.reserved {
		if owner == id {
			return path
		}
	}
	return ""
}

// Release frees the names held for a download that finished or stopped.
func (n *Names) Release(id uint32) {
	n.mu.Lock()
	defer n.mu.Unlock()
	for path, owner := range n.reserved {
		if owner == id {
			delete(n.reserved, path)
		}
	}
}

func exists(path string) bool {
	_, err := os.Lstat(path)
	return err == nil
}

// safeName keeps only a plain file name. Chromium already sanitizes the
// suggested name; this guards against separators or an empty name anyway.
func safeName(name string) string {
	name = strings.TrimSpace(name)
	name = strings.NewReplacer("/", "_", "\\", "_", "\x00", "").Replace(name)
	name = strings.TrimRight(name, ". ")
	if name == "" || name == "." || name == ".." {
		return "download"
	}
	return name
}
