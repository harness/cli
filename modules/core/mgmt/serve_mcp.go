// Copyright © 2026 Harness Inc.
// SPDX-License-Identifier: Apache-2.0

package mgmt

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"

	"github.com/harness/cli/v3/pkg/auth"
	"github.com/harness/cli/v3/pkg/cmdctx"
	"github.com/harness/cli/v3/pkg/hbase"
	"github.com/harness/cli/v3/pkg/plugin"
)

const mcpAuditFileName = "mcp-audit.jsonl"

// ServeMCPHandler runs the installed Harness MCP server over stdio, with the
// active profile's credentials in its environment. On Unix it replaces this
// process, so nothing of the CLI's own output can reach the client's JSON-RPC
// stream on stdout; every message before the exec goes to the error return.
func ServeMCPHandler(ctx *cmdctx.Ctx) error {
	resolved, err := auth.LoadWithOverrides(
		cmdctx.GetString(ctx.FlagValues, "profile"),
		cmdctx.GetString(ctx.FlagValues, "org"),
		cmdctx.GetString(ctx.FlagValues, "project"),
	)
	if err != nil {
		return err
	}
	env, err := mcpServerEnv(resolved, cmdctx.GetBool(ctx.FlagValues, "write"), hbase.GetHarnessHomeDir())
	if err != nil {
		return err
	}
	entry, err := mcpEntryPoint(MCPInstallDir())
	if err != nil {
		return err
	}
	if err := requireNode(); err != nil {
		return err
	}
	node, err := exec.LookPath("node")
	if err != nil {
		return err
	}

	for _, k := range mcpStaleEnvKeys(env) {
		if err := os.Unsetenv(k); err != nil {
			return fmt.Errorf("unset %s: %w", k, err)
		}
	}
	for k, v := range env {
		if err := os.Setenv(k, v); err != nil {
			return fmt.Errorf("set %s: %w", k, err)
		}
	}
	return plugin.Exec(node, []string{entry})
}

var mcpScopeEnvKeys = []string{
	"HARNESS_ACCOUNT_ID",
	"HARNESS_BASE_URL",
	"HARNESS_ORG",
	"HARNESS_PROJECT",
	"HARNESS_DEFAULT_ORG_ID",
	"HARNESS_DEFAULT_PROJECT_ID",
}

// mcpStaleEnvKeys lists the scope variables the profile does not set, so values
// inherited from the shell can't point the server at another account or project.
func mcpStaleEnvKeys(env map[string]string) []string {
	var stale []string
	for _, k := range mcpScopeEnvKeys {
		if _, ok := env[k]; !ok {
			stale = append(stale, k)
		}
	}
	return stale
}

// mcpServerEnv translates a resolved profile into the variables the MCP server
// reads. Only PAT/SAT keys are supported: the server's single-user stdio mode
// takes an API key, and SSO profiles have none.
func mcpServerEnv(r *auth.ResolvedAuth, write bool, harnessHome string) (map[string]string, error) {
	if r.AuthType == auth.AuthTypeSSO {
		return nil, errors.New("serve mcp does not support SSO profiles yet — use a profile logged in with a PAT or SAT (harness auth login)")
	}
	if r.PATToken == "" {
		return nil, errors.New("no API token for this profile — run 'harness auth login'")
	}
	env := map[string]string{
		"HARNESS_API_KEY":    r.PATToken,
		"HARNESS_MCP_MODE":   "single-user",
		"HARNESS_READ_ONLY":  fmt.Sprint(!write),
		"HARNESS_AUDIT_FILE": filepath.Join(harnessHome, mcpAuditFileName),
	}
	for k, v := range map[string]string{
		"HARNESS_ACCOUNT_ID": r.AccountID,
		"HARNESS_BASE_URL":   r.APIUrl,
		"HARNESS_ORG":        r.OrgID,
		"HARNESS_PROJECT":    r.ProjectID,
	} {
		if v != "" {
			env[k] = v
		}
	}
	return env, nil
}

// mcpEntryPoint returns the script `node` should run, taken from the package's
// own "bin" field so a layout change upstream doesn't break the launcher.
func mcpEntryPoint(dir string) (string, error) {
	pkgDir := filepath.Join(dir, "node_modules", mcpPackage)
	data, err := os.ReadFile(filepath.Join(pkgDir, "package.json"))
	if err != nil {
		return "", errors.New("MCP server is not installed — run 'harness install mcp'")
	}
	var pkg struct {
		Bin json.RawMessage `json:"bin"`
	}
	if err := json.Unmarshal(data, &pkg); err != nil {
		return "", fmt.Errorf("read %s package.json: %w", mcpPackage, err)
	}
	var single string
	var named map[string]string
	var rel string
	switch {
	case json.Unmarshal(pkg.Bin, &single) == nil && single != "":
		rel = single
	case json.Unmarshal(pkg.Bin, &named) == nil && named[mcpPackage] != "":
		rel = named[mcpPackage]
	default:
		return "", fmt.Errorf("%s package.json has no usable bin entry — reinstall with 'harness install mcp --force'", mcpPackage)
	}
	return filepath.Join(pkgDir, filepath.FromSlash(rel)), nil
}
