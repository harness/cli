// Copyright © 2026 Harness Inc.
// SPDX-License-Identifier: Apache-2.0

package mgmt

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/harness/cli/v3/pkg/auth"
)

func TestMCPServerEnv(t *testing.T) {
	pat := &auth.ResolvedAuth{
		AuthType: auth.AuthTypePAT, PATToken: "pat.tok", AccountID: "acct",
		APIUrl: "https://example.harness.test", OrgID: "org1",
	}

	env, err := mcpServerEnv(pat, false, "/home/.harness")
	if err != nil {
		t.Fatal(err)
	}
	want := map[string]string{
		"HARNESS_API_KEY":    "pat.tok",
		"HARNESS_MCP_MODE":   "single-user",
		"HARNESS_ACCOUNT_ID": "acct",
		"HARNESS_BASE_URL":   "https://example.harness.test",
		"HARNESS_ORG":        "org1",
		"HARNESS_READ_ONLY":  "true",
		"HARNESS_AUDIT_FILE": filepath.Join("/home/.harness", "mcp-audit.jsonl"),
	}
	for k, v := range want {
		if env[k] != v {
			t.Errorf("%s = %q, want %q", k, env[k], v)
		}
	}
	if _, ok := env["HARNESS_PROJECT"]; ok {
		t.Error("HARNESS_PROJECT set although the profile has no project")
	}

	env, err = mcpServerEnv(pat, true, "/home/.harness")
	if err != nil || env["HARNESS_READ_ONLY"] != "false" {
		t.Errorf("--write: read-only = %q, err = %v; want \"false\"", env["HARNESS_READ_ONLY"], err)
	}

	if _, err := mcpServerEnv(&auth.ResolvedAuth{AuthType: auth.AuthTypeSSO, SSOToken: "jwt"}, false, ""); err == nil || !strings.Contains(err.Error(), "SSO") {
		t.Errorf("SSO profile: err = %v, want an SSO error", err)
	}
	if _, err := mcpServerEnv(&auth.ResolvedAuth{AuthType: auth.AuthTypePAT}, false, ""); err == nil {
		t.Error("empty token: want an error")
	}
}

func TestMCPStaleEnvKeys(t *testing.T) {
	pat := &auth.ResolvedAuth{AuthType: auth.AuthTypePAT, PATToken: "pat.tok", AccountID: "acct", OrgID: "org1"}
	env, err := mcpServerEnv(pat, false, "/home/.harness")
	if err != nil {
		t.Fatal(err)
	}
	got := strings.Join(mcpStaleEnvKeys(env), ",")
	want := "HARNESS_BASE_URL,HARNESS_PROJECT,HARNESS_DEFAULT_ORG_ID,HARNESS_DEFAULT_PROJECT_ID"
	if got != want {
		t.Errorf("stale keys = %s, want %s", got, want)
	}
}

func TestMCPEntryPoint(t *testing.T) {
	dir := t.TempDir()
	if _, err := mcpEntryPoint(dir); err == nil || !strings.Contains(err.Error(), "harness install mcp") {
		t.Errorf("not installed: err = %v, want an install hint", err)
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
	for _, c := range []struct{ name, json, want string }{
		{"map", `{"bin": {"harness-mcp-v2": "build/index.js"}}`, "build/index.js"},
		{"string", `{"bin": "dist/main.js"}`, "dist/main.js"},
	} {
		write(c.json)
		got, err := mcpEntryPoint(dir)
		if err != nil || got != filepath.Join(pkgDir, filepath.FromSlash(c.want)) {
			t.Errorf("%s: got %q, %v", c.name, got, err)
		}
	}
	for _, bad := range []string{`{}`, `{"bin": {"other": "x.js"}}`, `{not json`} {
		write(bad)
		if _, err := mcpEntryPoint(dir); err == nil {
			t.Errorf("package.json %s: want an error", bad)
		}
	}
}
