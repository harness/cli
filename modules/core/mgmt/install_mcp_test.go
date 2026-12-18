// Copyright © 2026 Harness Inc.
// SPDX-License-Identifier: Apache-2.0

package mgmt

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestNodeMajor(t *testing.T) {
	cases := []struct {
		in      string
		want    int
		wantErr bool
	}{
		{"v20.11.1\n", 20, false},
		{"v8.0.0", 8, false},
		{"22.1.0", 22, false},
		{"", 0, true},
		{"node: command not found", 0, true},
	}
	for _, c := range cases {
		got, err := nodeMajor(c.in)
		if (err != nil) != c.wantErr || got != c.want {
			t.Errorf("nodeMajor(%q) = %d, %v; want %d, err=%v", c.in, got, err, c.want, c.wantErr)
		}
	}
}

func TestResolveMCPVersionRejectsNonSemver(t *testing.T) {
	for _, v := range []string{"--registry=http://evil", "next", "3.2", "^3.2.0", "3.2.45 --foo"} {
		_, err := resolveMCPVersion("npm-must-not-run", v)
		if err == nil || !strings.Contains(err.Error(), "invalid --version") {
			t.Errorf("resolveMCPVersion(%q) err = %v, want invalid --version", v, err)
		}
	}
}

func TestInstalledMCPVersion(t *testing.T) {
	dir := t.TempDir()
	if got := installedMCPVersion(dir); got != "" {
		t.Errorf("empty dir: got %q, want empty", got)
	}
	pkgDir := filepath.Join(dir, "node_modules", mcpPackage)
	if err := os.MkdirAll(pkgDir, 0o755); err != nil {
		t.Fatal(err)
	}
	write := func(s string) {
		if err := os.WriteFile(filepath.Join(pkgDir, "package.json"), []byte(s), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	write(`{"version": "3.2.45"}`)
	if got := installedMCPVersion(dir); got != "3.2.45" {
		t.Errorf("valid: got %q", got)
	}
	write(`{not json`)
	if got := installedMCPVersion(dir); got != "" {
		t.Errorf("corrupt: got %q, want empty", got)
	}
	write(`{"version": "latest"}`)
	if got := installedMCPVersion(dir); got != "" {
		t.Errorf("non-semver: got %q, want empty", got)
	}
}

func TestDescribeMCPCheck(t *testing.T) {
	cases := []struct {
		installed, resolved string
		isLatest            bool
		want                string
	}{
		{"", "3.2.45", true, "available to install"},
		{"3.2.36", "3.2.45", true, "Upgrade available"},
		{"3.2.45", "3.2.45", true, "up to date"},
		{"3.3.0", "3.2.45", true, "ahead of latest"},
		{"3.3.0", "3.2.45", false, "newer than the requested 3.2.45"},
	}
	for _, c := range cases {
		if got := describeMCPCheck(c.installed, c.resolved, c.isLatest); !strings.Contains(got, c.want) {
			t.Errorf("describeMCPCheck(%q, %q, %v) = %q, want it to contain %q", c.installed, c.resolved, c.isLatest, got, c.want)
		}
	}
}
