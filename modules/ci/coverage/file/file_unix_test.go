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

	"github.com/harness/cli/v3/modules/ci/coverage/format"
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

func TestCoverageLookup_UnreadableDiscoveredFileIsSkipped(t *testing.T) {
	if os.Geteuid() == 0 {
		t.Skip("root can read files regardless of mode")
	}
	tempDir := t.TempDir()
	chdir(t, tempDir)
	writeSample(t, filepath.Join(tempDir, "lcov.info"), format.FormatLCOV)
	if err := os.WriteFile(filepath.Join(tempDir, "coverage.out"), []byte("mode: set\n"), 0o000); err != nil {
		t.Fatalf("WriteFile() error = %v", err)
	}
	found, err := Lookup()
	if err != nil || len(found) != 1 || found[0].Format != format.FormatLCOV {
		t.Fatalf("Lookup() = %+v, %v; want only lcov.info", found, err)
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
