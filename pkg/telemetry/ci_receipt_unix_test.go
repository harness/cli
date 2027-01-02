// Copyright © 2026 Harness Inc.
// SPDX-License-Identifier: Apache-2.0

//go:build !windows

package telemetry

import (
	"os"
	"path/filepath"
	"syscall"
	"testing"
)

func TestWriteCIReceiptFileReadableByOtherUsers(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "receipts")
	oldUmask := syscall.Umask(0o077)
	t.Cleanup(func() { syscall.Umask(oldUmask) })

	if err := writeCIReceiptFile(dir, CIReceipt{}); err != nil {
		t.Fatal(err)
	}

	files, err := filepath.Glob(filepath.Join(dir, "receipt-*.json"))
	if err != nil || len(files) != 1 {
		t.Fatalf("got receipts %v, err %v; want one", files, err)
	}
	for path, want := range map[string]os.FileMode{dir: 0o755, files[0]: 0o644} {
		info, err := os.Stat(path)
		if err != nil {
			t.Fatal(err)
		}
		if got := info.Mode().Perm(); got != want {
			t.Errorf("%s permissions = %o, want %o", path, got, want)
		}
	}
}
