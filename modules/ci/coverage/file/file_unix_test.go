// Copyright © 2026 Harness Inc.
// SPDX-License-Identifier: Apache-2.0

//go:build unix

package file

import (
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
)

func TestCoverageLookup_FIFORejectedWithoutBlocking(t *testing.T) {
	path := filepath.Join(t.TempDir(), "coverage.out")
	if err := syscall.Mkfifo(path, 0o644); err != nil {
		t.Skipf("Mkfifo() error = %v", err)
	}
	if _, err := Lookup(path); err == nil || !strings.Contains(err.Error(), "not a regular file") {
		t.Fatalf("Lookup() error = %v, want not a regular file", err)
	}
}

func TestCoverageLookup_UnreadableEmptyLCOVFails(t *testing.T) {
	if os.Geteuid() == 0 {
		t.Skip("root can read files regardless of mode")
	}
	path := filepath.Join(t.TempDir(), "lcov.info")
	if err := os.WriteFile(path, nil, 0o000); err != nil {
		t.Fatalf("WriteFile() error = %v", err)
	}
	if _, err := Lookup(path); !errors.Is(err, fs.ErrPermission) {
		t.Fatalf("Lookup() error = %v, want permission error", err)
	}
}
