//go:build unix

package main

// browser_mcp_image_quota.go -- the artifact root's one cross-process lock and
// the daily image reservation kept beside the artifacts. The lock is the flock
// on <root>/.lock so cooperating writers cannot change the directory concurrently.

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"syscall"
	"time"
)

const (
	browserMCPArtifactLock = ".lock"
	// browserMCPArtifactTemp marks interrupted writes for cleanup under the lock.
	browserMCPArtifactTemp = ".tmp-"
	browserMCPImageQuota   = ".image-quota.json"
	// browserMCPArtifactLockWait and browserMCPArtifactLockPoll bound lock acquisition.
	browserMCPArtifactLockWait = 10 * time.Second
	browserMCPArtifactLockPoll = 50 * time.Millisecond
	// browserMCPImageQuotaMax bounds the quota file a read accepts; a valid one is under 40 bytes.
	browserMCPImageQuotaMax = 256
	browserMCPImageDay      = "2006-01-02"
)

// browserMCPArtifactStore is the flock-backed reservation and publication; it exists only where flock does.
type browserMCPArtifactStore struct{}

func init() { browserMCPImageArtifacts = browserMCPArtifactStore{} }

func (browserMCPArtifactStore) reserve(dir string, n int, now time.Time) error {
	return browserMCPImageReserve(dir, n, now)
}

func (browserMCPArtifactStore) publish(dir, session string, images []browserMCPImageStaged, now time.Time) ([]browserMCPImageResult, error) {
	return browserMCPImagePublish(dir, session, images, now)
}

// browserMCPArtifactLocked runs fn under the root's exclusive flock.
// The directory and its ancestors are created and
// synced, the lock is tried every browserMCPArtifactLockPoll for at most
// browserMCPArtifactLockWait, and the directory is synced once it is held.
func browserMCPArtifactLocked(dir string, fn func() error) error {
	if err := browserMCPEnsureDir(dir); err != nil {
		return errors.New("generate_image: the artifact directory could not be prepared.")
	}
	fd, err := syscall.Open(filepath.Join(dir, browserMCPArtifactLock), syscall.O_RDWR|syscall.O_CREAT|syscall.O_CLOEXEC|syscall.O_NOFOLLOW, 0o600)
	if err != nil {
		return errors.New("generate_image: the artifact lock could not be opened.")
	}
	defer syscall.Close(fd)
	deadline := time.Now().Add(browserMCPArtifactLockWait)
	for {
		err := syscall.Flock(fd, syscall.LOCK_EX|syscall.LOCK_NB)
		if err == nil {
			break
		}
		if !errors.Is(err, syscall.EWOULDBLOCK) && !errors.Is(err, syscall.EINTR) {
			return errors.New("generate_image: the artifact lock could not be taken.")
		}
		if !time.Now().Before(deadline) {
			return fmt.Errorf("generate_image: another artifact writer held the lock for %s; retry.", browserMCPArtifactLockWait)
		}
		time.Sleep(browserMCPArtifactLockPoll)
	}
	if err := browserMCPSyncDir(dir); err != nil {
		return errors.New("generate_image: the artifact directory could not be synced.")
	}
	return fn()
}

// browserMCPEnsureDir creates and syncs the artifact path: every missing directory is made 0700 and every ancestor up to / is synced.
func browserMCPEnsureDir(dir string) error {
	abs, err := filepath.Abs(dir)
	if err != nil {
		return err
	}
	if err := os.MkdirAll(abs, 0o700); err != nil {
		return err
	}
	for path := abs; filepath.Dir(path) != path; {
		path = filepath.Dir(path)
		if err := browserMCPSyncDir(path); err != nil {
			return err
		}
	}
	return nil
}

func browserMCPSyncDir(dir string) error {
	handle, err := os.Open(dir)
	if err != nil {
		return err
	}
	defer handle.Close()
	return handle.Sync()
}

// browserMCPImageQuotaState is .image-quota.json: the UTC day of the last reservation and the images reserved that day.
type browserMCPImageQuotaState struct {
	Day   string `json:"day"`
	Count int    `json:"count"`
}

// browserMCPImageReserve adds n to today's count under the lock, or refuses
// with nothing written: a count past browserMCPImageDailyLimit, an unreadable
// or corrupt file, and a stored day after today (the clock went back) all
// refuse. Only a later day resets the count. The new state is a synced 0600
// temporary file renamed over the old one, then the directory is synced, so a
// crash leaves the old state or the new one and a reservation is never lost.
func browserMCPImageReserve(dir string, n int, now time.Time) error {
	today := now.UTC().Format(browserMCPImageDay)
	return browserMCPArtifactLocked(dir, func() error {
		state, err := browserMCPImageQuotaRead(dir)
		if err != nil {
			return err
		}
		switch {
		case state.Day > today:
			return fmt.Errorf("generate_image: the daily image count is dated %s, after today %s (UTC); the clock went back, so nothing is reserved until it passes that day.", state.Day, today)
		case state.Day < today:
			state = browserMCPImageQuotaState{Day: today}
		}
		if state.Count+n > browserMCPImageDailyLimit {
			return fmt.Errorf("generate_image: %d of the %d images a UTC day allows are reserved, so %d more cannot be; retry after 00:00 UTC.",
				state.Count, browserMCPImageDailyLimit, n)
		}
		state.Count += n
		encoded, err := json.Marshal(state)
		if err != nil {
			return errors.New("generate_image: the daily image count could not be encoded.")
		}
		renamed, err := browserMCPWriteRenamed(dir, browserMCPImageQuota, encoded)
		switch {
		case renamed && err != nil:
			return errBrowserMCPImageReserveUnsynced
		case err != nil:
			return errors.New("generate_image: the daily image count could not be saved.")
		}
		return nil
	})
}

// browserMCPImageQuotaRead reads the state without following a link, within browserMCPImageQuotaMax bytes; an absent file is a zero count.
func browserMCPImageQuotaRead(dir string) (browserMCPImageQuotaState, error) {
	corrupt := errors.New("generate_image: the daily image count file " + browserMCPImageQuota + " in the artifact directory is unreadable or corrupt; nothing is reserved until an operator repairs it.")
	file, err := os.OpenFile(filepath.Join(dir, browserMCPImageQuota), os.O_RDONLY|syscall.O_NOFOLLOW|syscall.O_NONBLOCK, 0)
	if errors.Is(err, os.ErrNotExist) {
		return browserMCPImageQuotaState{}, nil
	}
	if err != nil {
		return browserMCPImageQuotaState{}, corrupt
	}
	defer file.Close()
	info, err := file.Stat()
	if err != nil || !info.Mode().IsRegular() {
		return browserMCPImageQuotaState{}, corrupt
	}
	data, err := io.ReadAll(io.LimitReader(file, browserMCPImageQuotaMax+1)) // bound: browserMCPImageQuotaMax
	if err != nil || len(data) > browserMCPImageQuotaMax {
		return browserMCPImageQuotaState{}, corrupt
	}
	fields, ok := browserMCPJSONFields(data, "day", "count")
	rawDay, rawCount := fields["day"], fields["count"]
	var day string
	if !ok || len(fields) != 2 || len(rawDay) == 0 || rawDay[0] != '"' || json.Unmarshal(rawDay, &day) != nil {
		return browserMCPImageQuotaState{}, corrupt
	}
	if parsed, err := time.Parse(browserMCPImageDay, day); err != nil || parsed.Format(browserMCPImageDay) != day {
		return browserMCPImageQuotaState{}, corrupt
	}
	count, ok := browserMCPJSONInt(rawCount)
	if !ok || count > browserMCPImageDailyLimit {
		return browserMCPImageQuotaState{}, corrupt
	}
	return browserMCPImageQuotaState{Day: day, Count: int(count)}, nil
}

// browserMCPJSONInt accepts at most 12 decimal digits with no sign, leading zero, fraction or exponent.
func browserMCPJSONInt(raw json.RawMessage) (int64, bool) {
	if len(raw) == 0 || len(raw) > 12 || (raw[0] == '0' && len(raw) > 1) {
		return 0, false
	}
	var value int64
	for _, digit := range raw {
		if digit < '0' || digit > '9' {
			return 0, false
		}
		value = value*10 + int64(digit-'0')
	}
	return value, true
}

// browserMCPWriteRenamed renames a synced 0600 file and then syncs its directory.
// Once renamed is true, a sync error leaves the write uncertain rather than undone.
func browserMCPWriteRenamed(dir, name string, data []byte) (renamed bool, err error) {
	temp := filepath.Join(dir, fmt.Sprintf("%s%s-%d", browserMCPArtifactTemp, name, os.Getpid()))
	if err := browserMCPWriteSynced(temp, data); err != nil {
		return false, err
	}
	if err := os.Rename(temp, filepath.Join(dir, name)); err != nil {
		_ = os.Remove(temp)
		return false, err
	}
	return true, browserMCPQuotaDirSync(dir)
}

// browserMCPQuotaDirSync is the directory sync after the quota rename; the uncertain-commit test replaces it, because nothing else fails one fsync of a directory that was just written.
var browserMCPQuotaDirSync = browserMCPSyncDir

// browserMCPWriteSynced writes a new 0600 file without following a link and syncs it; a failure removes it.
func browserMCPWriteSynced(path string, data []byte) (err error) {
	_ = os.Remove(path) // a temporary file of this pid is one a crash of an earlier process with this pid left; the lock is held
	file, err := os.OpenFile(path, os.O_WRONLY|os.O_CREATE|os.O_EXCL|syscall.O_NOFOLLOW, 0o600)
	if err != nil {
		return err
	}
	defer func() {
		if closeErr := file.Close(); err == nil {
			err = closeErr
		}
		if err != nil {
			_ = os.Remove(path)
		}
	}()
	if _, err = file.Write(data); err != nil {
		return err
	}
	return file.Sync()
}
