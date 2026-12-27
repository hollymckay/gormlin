//go:build windows

package main

import (
	"errors"
	"fmt"
	"os"
	"syscall"
	"unsafe"

	"golang.org/x/sys/windows"
)

const (
	// processQueryLimitedInformation is PROCESS_QUERY_LIMITED_INFORMATION, the least access GetExitCodeProcess needs.
	processQueryLimitedInformation = 0x1000
	// errorInvalidParameter is ERROR_INVALID_PARAMETER, OpenProcess's answer for a pid that names no process.
	errorInvalidParameter = syscall.Errno(87)
	// stillActive is STILL_ACTIVE, the exit code of a running process.
	stillActive = 259
)

// headlessPIDGone reports true only when OpenProcess finds no process or the
// process has an exit code; access denied or any other failure keeps the root.
// A process that exited with code 259 reads as running and is kept.
func headlessPIDGone(pid int) bool {
	if pid <= 0 {
		return false
	}
	handle, err := syscall.OpenProcess(processQueryLimitedInformation, false, uint32(pid))
	if err != nil {
		return errors.Is(err, errorInvalidParameter)
	}
	defer syscall.CloseHandle(handle)
	var code uint32
	if err := syscall.GetExitCodeProcess(handle, &code); err != nil {
		return false
	}
	return code != stillActive
}

// restrictHeadlessDir makes the token's user the directory's owner and replaces
// its DACL with one protected owner-only entry that files and directories below
// inherit, then reads both back, because Mkdir's mode leaves the parent's
// inherited entries in force and a directory another account created keeps that
// account as owner; setting the owner needs WRITE_OWNER, so without it boot fails.
func restrictHeadlessDir(path string) error {
	owner, err := headlessOwnerSID()
	if err != nil {
		return err
	}
	descriptor, err := windows.SecurityDescriptorFromString("D:P(A;OICI;FA;;;" + owner.String() + ")")
	if err != nil {
		return fmt.Errorf("build owner-only DACL: %w", err)
	}
	dacl, _, err := descriptor.DACL()
	if err != nil {
		return fmt.Errorf("read owner-only DACL: %w", err)
	}
	flags := windows.SECURITY_INFORMATION(windows.OWNER_SECURITY_INFORMATION | windows.DACL_SECURITY_INFORMATION | windows.PROTECTED_DACL_SECURITY_INFORMATION)
	if err := windows.SetNamedSecurityInfo(path, windows.SE_FILE_OBJECT, flags, owner, nil, dacl, nil); err != nil {
		return fmt.Errorf("apply owner and owner-only DACL: %w", err)
	}
	return verifyHeadlessDirPrivate(path)
}

// verifyHeadlessDirPrivate requires a real directory whose owner and DACL privateDACL accepts.
func verifyHeadlessDirPrivate(path string) error {
	info, err := os.Lstat(path)
	if err != nil {
		return err
	}
	if !info.IsDir() {
		return fmt.Errorf("%s is %v, want a directory", path, info.Mode())
	}
	owner, err := headlessOwnerSID()
	if err != nil {
		return err
	}
	sd, err := windows.GetNamedSecurityInfo(path, windows.SE_FILE_OBJECT, windows.OWNER_SECURITY_INFORMATION|windows.DACL_SECURITY_INFORMATION)
	if err != nil {
		return fmt.Errorf("read owner and DACL of %s: %w", path, err)
	}
	dirOwner, _, err := sd.Owner()
	if err != nil || dirOwner == nil {
		return fmt.Errorf("read owner of %s: %v", path, err)
	}
	control, _, err := sd.Control()
	if err != nil {
		return fmt.Errorf("read DACL control of %s: %w", path, err)
	}
	dacl, _, err := sd.DACL()
	if err != nil && !errors.Is(err, windows.ERROR_OBJECT_NOT_FOUND) {
		return fmt.Errorf("read DACL of %s: %w", path, err)
	}
	var aces []headlessACE
	if dacl != nil {
		for i := range uint32(dacl.AceCount) {
			var ace *windows.ACCESS_ALLOWED_ACE
			if err := windows.GetAce(dacl, i, &ace); err != nil {
				return fmt.Errorf("read DACL entry %d of %s: %w", i, path, err)
			}
			sid := (*windows.SID)(unsafe.Pointer(&ace.SidStart)) // SidStart is the first word of the entry's SID
			aces = append(aces, headlessACE{allow: ace.Header.AceType == windows.ACCESS_ALLOWED_ACE_TYPE, sid: sid.String()})
		}
	}
	if err := privateDACL(dirOwner.String(), dacl != nil, control&windows.SE_DACL_PROTECTED != 0, aces, owner.String()); err != nil {
		return fmt.Errorf("%s: %w", path, err)
	}
	return nil
}

// headlessOwnerSID is the SID of the process token's user.
func headlessOwnerSID() (*windows.SID, error) {
	user, err := windows.GetCurrentProcessToken().GetTokenUser()
	if err != nil || user == nil || user.User.Sid == nil {
		return nil, fmt.Errorf("current user SID unavailable: %v", err)
	}
	return user.User.Sid, nil
}
