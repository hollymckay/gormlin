//go:build darwin

package onboardinglocal

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"golang.org/x/sys/unix"
)

type darwinInstaller struct{}

// darwinDetachWait bounds the detach of the installer's disk image. The image is read-only and everything on it has been
// copied and checked by then, so it is forced: Spotlight and the signature check otherwise hold the volume for seconds.
const darwinDetachWait = 30 * time.Second

func newPlatformInstaller() platformInstaller { return darwinInstaller{} }

func (darwinInstaller) observe(ctx context.Context, m *Manager, op *operation) installObservation {
	obs := installObservation{platform: "darwin", state: "missing", minimumOS: "14.0", available: true,
		effects: []string{"Download the official Ollama disk image.", "Copy Ollama.app into " + darwinPlace(darwinApplications()) + ".", "Start its server now and whenever Gormlin starts, and pull the configured embedding model. macOS asks nothing and no administrator password is needed."}}
	osVersion, err := darwinOSVersion(ctx, m, op)
	if err != nil {
		obs.cause = "os_version_unavailable"
		return obs
	}
	for _, path := range darwinAppPaths() {
		if info, err := os.Stat(path); err != nil || !info.IsDir() {
			continue
		}
		executable, err := darwinBundleExecutable(ctx, m, op, path)
		if err == nil && executable != "" && filepath.Base(executable) == executable {
			_, err = os.Stat(filepath.Join(path, "Contents", "MacOS", executable))
		} else {
			err = os.ErrNotExist
		}
		if err != nil { // a broken copy hides no good one in the next folder
			obs.state, obs.available, obs.cause = "incomplete", false, "install_incomplete"
			continue
		}
		obs.state, obs.available, obs.cause, obs.appPath, obs.place = "installed", true, "", path, darwinPlace(filepath.Dir(path))
		if minimum, err := darwinMinimumOS(ctx, m, op, path); err == nil {
			obs.minimumOS = minimum
		} else {
			obs.cause = "minimum_os_unavailable"
		}
		break
	}
	if !versionAtLeast(osVersion, obs.minimumOS) {
		obs.available, obs.cause = false, "unsupported_os_version"
	}
	return obs
}

func (darwinInstaller) install(ctx context.Context, m *Manager, op *operation) (err error) {
	applications := darwinApplications()
	if applications == "" {
		return &Error{Cause: "install_path_unavailable"}
	}
	staging, stagingID, err := m.createSetupStage(op, os.TempDir(), "gormlin-ollama-", "", "download_stage")
	if err != nil {
		return &Error{Cause: "install_staging_failed"}
	}
	stagingRemoved := false
	defer func() {
		if !stagingRemoved {
			_ = m.removeOwnedPath(op, staging)
		}
	}()
	dmg := filepath.Join(staging, "Ollama.dmg")
	if err := downloadFile(ctx, m.downloadClient, "https://ollama.com/download/Ollama.dmg", dmg); err != nil {
		return err
	}
	mount := filepath.Join(staging, "mount")
	mountID, err := m.reserveSetupResource(op, "macos_mount", staging, mount, stagingID)
	if err != nil {
		return err
	}
	if err := os.Mkdir(mount, 0700); err != nil {
		// This resource is the mount attachment; the attach command has not
		// been entered even if the mountpoint directory already existed.
		return errors.Join(&Error{Cause: "install_staging_failed"}, m.settleSetupResource(op, mountID, "not_created"))
	}
	mountAttempted := false
	detachMount := func() error {
		cleanup, cancel := context.WithTimeout(context.Background(), darwinDetachWait)
		defer cancel()
		_, _, err := runOwnedCommandForCleanup(cleanup, m, op, staging, "/usr/bin/hdiutil", "detach", "-force", mount)
		// Stop can end the attach before it says whether it mounted the image, and a detach of nothing
		// fails. What counts is that no volume is left on the owned folder: it is then on its parent's.
		if err != nil && darwinVolumeMounted(staging, mount) {
			return err
		}
		return m.settleSetupResource(op, mountID, "released")
	}
	// Reserve the one cleanup obligation before attach can have an effect.
	// Until attach returns or unwinds, retry cannot run the detach callback.
	detachReservation, err := m.reserveRetainedPathCleanup(op, staging, detachMount)
	if err != nil {
		return errors.Join(err, m.settleSetupResource(op, mountID, "not_created"))
	}
	defer func() {
		if err := m.finishRetainedPathCleanup(detachReservation, mountAttempted); err != nil {
			m.log.Warn("Ollama installer mount cleanup ownership remains unconfirmed", "module", "onboarding.local",
				"operation_id", operationID(op), "cause_type", "mount_detach_unconfirmed", "resource_retained", true)
			return
		}
		if !mountAttempted {
			_ = m.settleSetupResource(op, mountID, "not_created")
			return
		}
		// Ollama is started only once the image is gone: while it is being detached, every
		// other launch of this setup is refused. The detach took more than 4 s on GitHub's Mac.
		// The cleanup of the last command may have begun it already; this then waits for that one.
		for deadline := time.Now().Add(darwinDetachWait); !stagingRemoved && time.Now().Before(deadline); {
			stagingRemoved = m.waitRetainedPath(context.Background(), staging)
			if m.ctx.Err() != nil {
				break // Gormlin is closing
			}
			if !stagingRemoved {
				<-time.After(250 * time.Millisecond) // a detach that fails at once is not repeated in a tight loop
			}
		}
		if !stagingRemoved {
			m.log.Warn("Ollama installer mount detach remains unconfirmed", "module", "onboarding.local",
				"operation_id", operationID(op), "cause_type", "mount_detach_unconfirmed", "resource_retained", true)
			// Ollama is copied, but it cannot be started while its image is still held.
			if err == nil {
				err = &Error{Cause: "staging_cleanup_unconfirmed"}
			}
		}
	}()
	if op != nil {
		m.changedOperation(op)
	}
	if err := m.persistSetup(op); err != nil {
		return err
	}
	// A panic after entering the launcher cannot establish that no attach ran.
	mountAttempted = true
	_, created, err := runOwnedCommandWithCreation(ctx, m, op, "/usr/bin/hdiutil", "attach", "-readonly", "-nobrowse", "-mountpoint", mount, dmg)
	mountAttempted = created
	if err != nil {
		return &Error{Cause: "installer_mount_failed"}
	}
	source := filepath.Join(mount, "Ollama.app")
	if _, err := os.Stat(source); err != nil {
		return &Error{Cause: "installer_contents_unavailable"}
	}
	if _, err := runOwnedCommand(ctx, m, op, "/usr/bin/codesign", "--verify", "--deep", "--strict", source); err != nil {
		return &Error{Cause: "installer_signature_invalid"}
	}
	osVersion, err := darwinOSVersion(ctx, m, op)
	if err != nil {
		return &Error{Cause: "os_version_unavailable"}
	}
	minimum, err := darwinMinimumOS(ctx, m, op, source)
	if err != nil {
		return &Error{Cause: "minimum_os_unavailable"}
	}
	if !versionAtLeast(osVersion, minimum) {
		return &Error{Cause: "unsupported_os_version"}
	}
	if err := os.MkdirAll(applications, 0755); err != nil {
		return &Error{Cause: "install_path_unavailable"}
	}
	target := filepath.Join(applications, "Ollama.app")
	if _, err := os.Lstat(target); err == nil {
		return &Error{Cause: "install_target_exists"}
	} else if !errors.Is(err, os.ErrNotExist) {
		return &Error{Cause: "install_path_unavailable"}
	}
	copyPath, copyID, err := m.createSetupStage(op, applications, ".Ollama.app-install-", ".app", "macos_copy_stage")
	if err != nil {
		m.log.Warn("Ollama installer copy folder could not be prepared", "effect", "Ollama was not installed; the person can press Install Ollama again", "module", "onboarding.local", "operation_id", operationID(op), "cause", err.Error())
		return &Error{Cause: "install_staging_failed"}
	}
	published := false
	defer func() {
		if !published {
			_ = m.removeOwnedPath(op, copyPath)
		}
	}()
	if _, err := runOwnedCommand(ctx, m, op, "/usr/bin/ditto", source, copyPath); err != nil {
		return &Error{Cause: "install_copy_failed"}
	}
	if _, err := runOwnedCommand(ctx, m, op, "/usr/bin/codesign", "--verify", "--deep", "--strict", copyPath); err != nil {
		return &Error{Cause: "installer_signature_invalid"}
	}
	// The copy was made in a folder only this account may open. In /Applications every account of this Mac needs it.
	if err := os.Chmod(copyPath, 0755); err != nil {
		return &Error{Cause: "install_copy_failed"}
	}
	if err := unix.RenameatxNp(unix.AT_FDCWD, copyPath, unix.AT_FDCWD, target, unix.RENAME_EXCL); err != nil {
		if errors.Is(err, unix.EEXIST) {
			return &Error{Cause: "install_target_exists"}
		}
		return &Error{Cause: "install_publish_failed"}
	}
	published = true
	if err := m.settleSetupResource(op, copyID, "released"); err != nil {
		return err
	}
	return nil
}

func darwinOSVersion(ctx context.Context, m *Manager, op *operation) (string, error) {
	output, err := runOwnedCommand(ctx, m, op, "/usr/bin/sw_vers", "-productVersion")
	return strings.TrimSpace(string(output)), err
}

func darwinMinimumOS(ctx context.Context, m *Manager, op *operation, appPath string) (string, error) {
	plist := filepath.Join(appPath, "Contents", "Info.plist")
	output, err := runOwnedCommand(ctx, m, op, "/usr/bin/plutil", "-extract", "LSMinimumSystemVersion", "raw", "-o", "-", plist)
	return strings.TrimSpace(string(output)), err
}

func darwinBundleExecutable(ctx context.Context, m *Manager, op *operation, appPath string) (string, error) {
	plist := filepath.Join(appPath, "Contents", "Info.plist")
	output, err := runOwnedCommand(ctx, m, op, "/usr/bin/plutil", "-extract", "CFBundleExecutable", "raw", "-o", "-", plist)
	return strings.TrimSpace(string(output)), err
}

// start runs the bundled server itself, as on Windows and Linux. Opening Ollama.app instead shows two questions before
// its server starts: whether to move it to /Applications, and an administrator password for its command-line tool. Setup
// waited behind them without end (GitHub's Mac, run 52231373712).
func (darwinInstaller) start(ctx context.Context, m *Manager, op *operation, appPath string) error {
	if cause := ownedEndpointCause("darwin", op.endpoint); cause != "" {
		return &Error{Cause: cause}
	}
	if !filepath.IsAbs(appPath) || !strings.HasSuffix(appPath, ".app") {
		return &Error{Cause: "install_launch_failed"}
	}
	host, ok := ownedOllamaHost(op.endpoint)
	if !ok {
		return &Error{Cause: "owned_endpoint_unsupported"}
	}
	env := withOwnedEnvironment(os.Environ(), "OLLAMA_HOST", host, false)
	m.log.Info("starting owned Ollama server", "module", "onboarding.local", "operation_id", operationID(op), "config_revision", op.revision, "target", host)
	if err := startOwnedCommandWithEnv(ctx, m, op, filepath.Join(appPath, "Contents", "Resources", "ollama"), env, "serve"); err != nil {
		return &Error{Cause: "install_launch_failed"}
	}
	return nil
}

// darwinVolumeMounted reports whether mount is a volume of its own. A folder that cannot be read counts as one.
func darwinVolumeMounted(parent, mount string) bool {
	var outer, inner unix.Stat_t
	if unix.Lstat(parent, &outer) != nil || unix.Lstat(mount, &inner) != nil {
		return true
	}
	return outer.Dev != inner.Dev
}

const darwinSharedApplications = "/Applications"

// darwinApplications is the folder Ollama is copied into: /Applications when this account may write there, as an
// administrator's may without a password, else the Applications folder in the person's home. "" when there is none.
func darwinApplications() string {
	if unix.Access(darwinSharedApplications, unix.W_OK) == nil {
		return darwinSharedApplications
	}
	home, err := os.UserHomeDir()
	if err != nil {
		return ""
	}
	return filepath.Join(home, "Applications")
}

func darwinPlace(applications string) string {
	if applications == darwinSharedApplications {
		return "the Applications folder"
	}
	return "the Applications folder inside your home folder"
}

// darwinAppPaths includes the home folder on every account: an earlier Gormlin put Ollama there.
func darwinAppPaths() []string {
	home, _ := os.UserHomeDir()
	return []string{filepath.Join(darwinSharedApplications, "Ollama.app"), filepath.Join(home, "Applications", "Ollama.app")}
}

func versionAtLeast(actual, minimum string) bool {
	parse := func(value string) []int {
		parts := strings.Split(strings.TrimSpace(value), ".")
		result := make([]int, len(parts))
		for index, part := range parts {
			value, err := strconv.Atoi(part)
			if err != nil {
				return nil
			}
			result[index] = value
		}
		return result
	}
	left, right := parse(actual), parse(minimum)
	if left == nil || right == nil {
		return false
	}
	for index := 0; index < len(left) || index < len(right); index++ {
		var a, b int
		if index < len(left) {
			a = left[index]
		}
		if index < len(right) {
			b = right[index]
		}
		if a != b {
			return a > b
		}
	}
	return true
}
