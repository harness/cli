// Copyright © 2026 Harness Inc.
// SPDX-License-Identifier: Apache-2.0

package repopath

import (
	"os"
	"path/filepath"
	"testing"
)

func TestCoverageReadGoModuleName_StripsTrailingComment(t *testing.T) {
	root := t.TempDir()
	modPath := filepath.Join(root, "go.mod")
	if err := os.WriteFile(modPath, []byte("module example.com/app // some comment\n\ngo 1.22\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	name, err := readGoModuleName(modPath)
	if err != nil {
		t.Fatalf("readGoModuleName() error = %v", err)
	}
	if name != "example.com/app" {
		t.Fatalf("name = %q, want example.com/app (trailing comment stripped)", name)
	}
}
