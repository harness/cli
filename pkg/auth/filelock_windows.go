// Copyright © 2026 Harness Inc.
// SPDX-License-Identifier: Apache-2.0

//go:build windows

package auth

import (
	"errors"

	"golang.org/x/sys/windows"
)

// tryLockFile does not block: it returns ErrCredentialsLockBusy while another holder has the lock.
func tryLockFile(fd uintptr) error {
	ol := new(windows.Overlapped)
	err := windows.LockFileEx(windows.Handle(fd), windows.LOCKFILE_EXCLUSIVE_LOCK|windows.LOCKFILE_FAIL_IMMEDIATELY, 0, 1, 0, ol)
	if errors.Is(err, windows.ERROR_LOCK_VIOLATION) {
		return ErrCredentialsLockBusy
	}
	return err
}

func unlockFile(fd uintptr) error {
	ol := new(windows.Overlapped)
	return windows.UnlockFileEx(windows.Handle(fd), 0, 1, 0, ol)
}
