// Copyright © 2026 Harness Inc.
// SPDX-License-Identifier: Apache-2.0

package harnessapp

import (
	"bytes"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"runtime"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/harness/cli/v3/pkg/hbase"
)

func TestIsDockerHelperInvocation(t *testing.T) {
	tests := []struct {
		name string
		args []string
		want bool
	}{
		{name: "direct", args: []string{"harness", "auth", "docker-helper", "get"}, want: true},
		{name: "profile before command", args: []string{"harness", "--profile", "selected", "auth", "docker-helper", "get"}, want: true},
		{name: "flags within command", args: []string{"harness", "auth", "--debug", "docker-helper", "--profile=selected", "get"}, want: true},
		{name: "profile value resembles verb", args: []string{"harness", "--profile", "auth", "auth", "docker-helper", "get"}, want: true},
		{name: "other auth command", args: []string{"harness", "auth", "status"}, want: false},
		{name: "other command with helper words as arguments", args: []string{"harness", "get", "module", "auth", "docker-helper"}, want: false},
		{name: "profile value is not a command", args: []string{"harness", "--profile", "auth", "get", "module"}, want: false},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got := isDockerHelperInvocation(tt.args); got != tt.want {
				t.Errorf("isDockerHelperInvocation() = %v, want %v", got, tt.want)
			}
		})
	}
}

func TestDockerCredentialArgs(t *testing.T) {
	tests := []struct {
		name string
		args []string
		want []string
	}{
		{name: "empty", args: nil, want: nil},
		{name: "harness", args: []string{"harness", "version"}, want: []string{"harness", "version"}},
		{name: "helper", args: []string{"docker-credential-harness", "get"}, want: []string{"docker-credential-harness", "auth", "docker-helper", "get"}},
		{name: "executable suffix", args: []string{"/opt/harness/Docker-Credential-Harness.EXE", "list"}, want: []string{"/opt/harness/Docker-Credential-Harness.EXE", "auth", "docker-helper", "list"}},
		{name: "Unix path", args: []string{"/opt/harness/docker-credential-harness", "erase"}, want: []string{"/opt/harness/docker-credential-harness", "auth", "docker-helper", "erase"}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got := dockerCredentialArgs(tt.args); !reflect.DeepEqual(got, tt.want) {
				t.Errorf("dockerCredentialArgs() = %q, want %q", got, tt.want)
			}
		})
	}
}

func TestDockerHelperPublicUnusableConfigReturnsNotFound(t *testing.T) {
	root, err := filepath.Abs(filepath.Join("..", "..", ".."))
	if err != nil {
		t.Fatal(err)
	}
	binDir := t.TempDir()
	suffix := ""
	if runtime.GOOS == "windows" {
		suffix = ".exe"
	}
	harnessPath := filepath.Join(binDir, "harness"+suffix)
	build := exec.Command("go", "build", "-o", harnessPath, "./cmd/harness")
	build.Dir = root
	if output, err := build.CombinedOutput(); err != nil {
		t.Fatalf("building harness: %v\n%s", err, output)
	}
	helperPath := filepath.Join(binDir, "docker-credential-harness"+suffix)
	binary, err := os.ReadFile(harnessPath)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(helperPath, binary, 0o755); err != nil {
		t.Fatal(err)
	}
	linkedDir := filepath.Join(t.TempDir(), "hard link path with spaces")
	if err := os.MkdirAll(linkedDir, 0o755); err != nil {
		t.Fatal(err)
	}
	linkedHarnessPath := filepath.Join(linkedDir, "harness"+suffix)
	linkedHelperPath := filepath.Join(linkedDir, "docker-credential-harness"+suffix)
	if err := os.Link(harnessPath, linkedHarnessPath); err != nil {
		t.Fatal(err)
	}
	if err := os.Link(linkedHarnessPath, linkedHelperPath); err != nil {
		t.Fatal(err)
	}
	harnessInfo, err := os.Stat(linkedHarnessPath)
	if err != nil {
		t.Fatal(err)
	}
	helperInfo, err := os.Stat(linkedHelperPath)
	if err != nil {
		t.Fatal(err)
	}
	if !os.SameFile(harnessInfo, helperInfo) {
		t.Fatal("hard-linked helper and harness are independent physical files")
	}

	var oauthRequests atomic.Int32
	oauthServer := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		oauthRequests.Add(1)
		http.Error(w, "unexpected OAuth request", http.StatusInternalServerError)
	}))
	defer oauthServer.Close()

	configs := []struct {
		name string
		yaml string
	}{
		{name: "malformed YAML syntax", yaml: "profiles:\n  default:\n    account_id: synthetic-config-secret\n    auth_type: sso\n    registry_url: [\n"},
		{name: "invalid typed registry URL", yaml: "profiles:\n  default:\n    account_id: synthetic-config-secret\n    auth_type: sso\n    registry_url: [not-a-string]\n"},
	}
	entries := []struct {
		name    string
		path    string
		getArgs []string
	}{
		{name: "direct", path: harnessPath, getArgs: []string{"auth", "docker-helper", "get"}},
		{name: "copied helper", path: helperPath, getArgs: []string{"get"}},
		{name: "hard-linked helper", path: linkedHelperPath, getArgs: []string{"get"}},
	}
	for _, config := range configs {
		t.Run(config.name, func(t *testing.T) {
			home := t.TempDir()
			if err := os.WriteFile(filepath.Join(home, hbase.ConfigFileName), []byte(config.yaml), 0o600); err != nil {
				t.Fatal(err)
			}
			env := append(os.Environ(),
				hbase.EnvCLIHome+"="+home,
				hbase.EnvAPIKey+"=",
				hbase.EnvProfile+"=",
				hbase.EnvNoUpdateCheck+"=1",
				hbase.EnvNoTelemetry+"=1",
				hbase.EnvSSOAuthServerURL+"="+oauthServer.URL,
			)
			for _, entry := range entries {
				t.Run(entry.name, func(t *testing.T) {
					code, stdout, stderr := runPublicCLI(t, entry.path, entry.getArgs, env, "other.example.test\n")
					if code != 1 || stdout != "credentials not found in native keychain\n" || stderr != "" {
						t.Fatalf("exit=%d stdout=%q stderr=%q", code, stdout, stderr)
					}
					if strings.Contains(stdout+stderr, "synthetic-config-secret") {
						t.Fatal("helper exposed synthetic configuration data")
					}
				})
			}

			for _, args := range [][]string{
				{"auth", "status"},
				{"get", "module", "core"},
				{"--profile", "default", "auth", "status"},
				{"get", "module", "auth", "docker-helper"},
			} {
				code, stdout, stderr := runPublicCLI(t, harnessPath, args, env, "")
				if code != 1 || stdout != "" || !strings.Contains(stderr, "spec: load config: parsing config:") {
					t.Fatalf("unaffected command %v: exit=%d stdout=%q stderr=%q", args, code, stdout, stderr)
				}
				if strings.Contains(stdout+stderr, "credentials not found in native keychain") {
					t.Fatalf("unaffected command used helper error classification: %q", stderr)
				}
			}
		})
	}
	if got := oauthRequests.Load(); got != 0 {
		t.Fatalf("unusable configs caused %d OAuth requests, want 0", got)
	}
}

func runPublicCLI(t *testing.T, path string, args []string, env []string, input string) (int, string, string) {
	t.Helper()
	cmd := exec.Command(path, args...)
	cmd.Env = env
	cmd.Stdin = strings.NewReader(input)
	var stdout, stderr bytes.Buffer
	cmd.Stdout = &stdout
	cmd.Stderr = &stderr
	err := cmd.Run()
	if err == nil {
		return 0, stdout.String(), stderr.String()
	}
	if exitErr, ok := err.(*exec.ExitError); ok {
		return exitErr.ExitCode(), stdout.String(), stderr.String()
	}
	t.Fatalf("running %s: %v", path, err)
	return -1, "", ""
}
