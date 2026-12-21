// Copyright © 2026 Harness Inc.
// SPDX-License-Identifier: Apache-2.0

package mgmt

import (
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"

	"github.com/harness/cli/v3/pkg/cmdctx"
	"github.com/harness/cli/v3/pkg/hbase"
	"github.com/harness/cli/v3/pkg/hlog"
)

const (
	mcpPackage      = "harness-mcp-v2"
	mcpMinNodeMajor = 20
)

// Rejecting anything but plain semver keeps a user-supplied --version from
// ever being read by npm as a flag, a tag, or a range.
var reMCPVersion = regexp.MustCompile(`^\d+\.\d+\.\d+$`)

// MCPInstallDir is where `install mcp` puts the server, kept separate from
// ~/.harness/bin because it is a node package tree, not a single binary.
func MCPInstallDir() string {
	return filepath.Join(hbase.GetHarnessHomeDir(), "mcp")
}

// InstallMCPHandler installs the Harness MCP server (the npm package
// harness-mcp-v2) into ~/.harness/mcp, pinned to one resolved version.
func InstallMCPHandler(ctx *cmdctx.Ctx) error {
	version := cmdctx.GetString(ctx.FlagValues, "version")
	force := cmdctx.GetBool(ctx.FlagValues, "force")
	check := cmdctx.GetBool(ctx.FlagValues, "check")

	if err := requireNode(); err != nil {
		return err
	}
	npm, err := exec.LookPath("npm")
	if err != nil {
		return fmt.Errorf("npm not found on PATH — install Node.js %d or newer (https://nodejs.org)", mcpMinNodeMajor)
	}

	resolved, err := resolveMCPVersion(npm, version)
	if err != nil {
		return err
	}
	dir := MCPInstallDir()
	installed := installedMCPVersion(dir)

	if check {
		fmt.Println(describeMCPCheck(installed, resolved, version == "" || version == "latest"))
		return nil
	}
	if installed == resolved && !force {
		fmt.Printf("MCP server %s is already installed — use --force to reinstall\n", resolved)
		return nil
	}

	if err := os.MkdirAll(dir, 0o755); err != nil {
		return fmt.Errorf("create %s: %w", dir, err)
	}
	cmd := exec.Command(npm, "install", "--prefix", dir, "--no-audit", "--no-fund", "--loglevel=error", mcpPackage+"@"+resolved)
	cmd.Stdout = os.Stderr
	cmd.Stderr = os.Stderr
	hlog.Debug("running npm install", "dir", dir, "version", resolved)
	if err := cmd.Run(); err != nil {
		return fmt.Errorf("npm install %s@%s failed: %w", mcpPackage, resolved, err)
	}
	if got := installedMCPVersion(dir); got != resolved {
		return fmt.Errorf("npm install finished but %s is at %q, expected %s", mcpPackage, got, resolved)
	}
	fmt.Printf("Installed MCP server %s to %s\n", resolved, dir)
	return nil
}

func requireNode() error {
	node, err := exec.LookPath("node")
	if err != nil {
		return fmt.Errorf("node not found on PATH — install Node.js %d or newer (https://nodejs.org)", mcpMinNodeMajor)
	}
	out, err := exec.Command(node, "--version").Output()
	if err != nil {
		return fmt.Errorf("run node --version: %w", err)
	}
	major, err := nodeMajor(string(out))
	if err != nil {
		return err
	}
	if major < mcpMinNodeMajor {
		return fmt.Errorf("node %s is too old — the MCP server needs Node.js %d or newer", strings.TrimSpace(string(out)), mcpMinNodeMajor)
	}
	return nil
}

// nodeMajor parses the output of `node --version` (e.g. "v20.11.1\n").
func nodeMajor(out string) (int, error) {
	s := strings.TrimPrefix(strings.TrimSpace(out), "v")
	major, _, _ := strings.Cut(s, ".")
	n, err := strconv.Atoi(major)
	if err != nil {
		return 0, fmt.Errorf("unrecognised node version %q", strings.TrimSpace(out))
	}
	return n, nil
}

// resolveMCPVersion returns the exact version to install. "" and "latest"
// resolve to the registry's latest; an explicit version must exist there.
func resolveMCPVersion(npm, version string) (string, error) {
	spec := mcpPackage
	switch {
	case version == "" || version == "latest":
	case reMCPVersion.MatchString(strings.TrimPrefix(version, "v")):
		spec += "@" + strings.TrimPrefix(version, "v")
	default:
		return "", fmt.Errorf("invalid --version %q — use an exact version like 3.2.45, or \"latest\"", version)
	}
	out, err := exec.Command(npm, "view", spec, "version").Output()
	resolved := strings.TrimSpace(string(out))
	if err != nil || !reMCPVersion.MatchString(resolved) {
		return "", fmt.Errorf("version %s of %s not found on the npm registry", versionLabel(version), mcpPackage)
	}
	return resolved, nil
}

// installedMCPVersion returns the version recorded by npm in dir, or "" when
// nothing usable is installed.
func installedMCPVersion(dir string) string {
	data, err := os.ReadFile(filepath.Join(dir, "node_modules", mcpPackage, "package.json"))
	if err != nil {
		return ""
	}
	var pkg struct {
		Version string `json:"version"`
	}
	if json.Unmarshal(data, &pkg) != nil || !reMCPVersion.MatchString(pkg.Version) {
		return ""
	}
	return pkg.Version
}

func describeMCPCheck(installed, resolved string, isLatest bool) string {
	if installed == "" {
		return fmt.Sprintf("MCP server %s is available to install", resolved)
	}
	cmp, ok := cmpVersion(resolved, installed)
	switch {
	case !ok:
		return fmt.Sprintf("MCP server is installed (current: %s, latest: %s)", installed, resolved)
	case cmp > 0:
		return fmt.Sprintf("Upgrade available for the MCP server: %s (current: %s)", resolved, installed)
	case cmp < 0 && !isLatest:
		return fmt.Sprintf("Current version %s of the MCP server is newer than the requested %s", installed, resolved)
	case cmp < 0:
		return fmt.Sprintf("Current version %s of the MCP server is ahead of latest %s", installed, resolved)
	default:
		return fmt.Sprintf("MCP server is up to date (current: %s)", installed)
	}
}
