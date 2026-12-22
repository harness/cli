// Copyright © 2026 Harness Inc.
// SPDX-License-Identifier: Apache-2.0

package harnessapp

import (
	"bytes"
	"encoding/base64"
	"encoding/json"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	coreauth "github.com/harness/cli/v3/pkg/auth"
	"github.com/harness/cli/v3/pkg/config"
	"github.com/harness/cli/v3/pkg/hbase"
)

func TestDockerCredentialHelperMulticall(t *testing.T) {
	if os.Getenv("HARNESS_TEST_DOCKER_CREDENTIAL_MULTICALL") == "1" {
		os.Args = []string{
			os.Getenv("HARNESS_TEST_DOCKER_CREDENTIAL_ARGV0"),
			os.Getenv("HARNESS_TEST_DOCKER_CREDENTIAL_OPERATION"),
		}
		Run(Options{})
		hbase.Exit(0)
	}

	for _, name := range []string{hbase.EnvProfile, hbase.EnvAPIKey, hbase.EnvSSOAuthServerURL, hbase.EnvSSOClientID} {
		t.Setenv(name, "")
	}
	t.Setenv(hbase.EnvCLIHome, t.TempDir())
	accessToken := multicallTestJWT(time.Now().Add(time.Hour))
	if err := coreauth.SetSSOCredentials("default", accessToken, multicallTestJWT(time.Now().Add(time.Hour))); err != nil {
		t.Fatal(err)
	}

	tests := []struct {
		name        string
		argv0       string
		registryURL string
		operation   string
		input       string
		wantExit    int
		wantStdout  string
		wantStderr  string
		wantSecret  bool
	}{
		{name: "optional scheme", argv0: "docker-credential-harness", registryURL: "https://registry.example.com", operation: "get", input: "registry.example.com\n", wantSecret: true},
		{name: "HTTPS explicit default port", argv0: "docker-credential-harness.exe", registryURL: "https://registry.example.com", operation: "get", input: "https://registry.example.com:443", wantSecret: true},
		{name: "HTTP downgrade explicit default port", argv0: "docker-credential-harness", registryURL: "https://registry.example.com", operation: "get", input: "http://registry.example.com:443", wantExit: 1, wantStderr: "credentials not found in native keychain\n"},
		{name: "HTTP downgrade explicit non-default port", argv0: "docker-credential-harness.exe", registryURL: "https://registry.example.com:8443", operation: "get", input: "http://registry.example.com:8443", wantExit: 1, wantStderr: "credentials not found in native keychain\n"},
		{name: "HTTP profile", argv0: "docker-credential-harness", registryURL: "http://registry.example.com", operation: "get", input: "http://registry.example.com:80", wantSecret: true},
		{name: "HTTPS upgrade", argv0: "docker-credential-harness", registryURL: "http://registry.example.com:8080", operation: "get", input: "https://registry.example.com:8080", wantExit: 1, wantStderr: "credentials not found in native keychain\n"},
		{name: "unknown host", argv0: "docker-credential-harness", registryURL: "https://registry.example.com", operation: "get", input: "other.example.com", wantExit: 1, wantStderr: "credentials not found in native keychain\n"},
		{name: "missing saved registry URL", argv0: "docker-credential-harness", operation: "get", input: "pkg.harness.io", wantExit: 1, wantStderr: "profile \"default\" has no saved registry_url; run 'harness auth login --profile default --sso' to reauthenticate and retry registry discovery\n"},
		{name: "store argument", argv0: "docker-credential-harness.exe", operation: "store", input: `{"ServerURL":"https://registry.example.com"}`},
		{name: "erase argument", argv0: "docker-credential-harness", operation: "erase"},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			if err := config.SaveConfig(&config.Config{Profiles: map[string]*config.Profile{
				"default": {AuthType: config.AuthTypeSSO, RegistryURL: tc.registryURL},
			}}); err != nil {
				t.Fatal(err)
			}
			cmd := exec.Command(os.Args[0], "-test.run=^TestDockerCredentialHelperMulticall$")
			cmd.Env = append(os.Environ(),
				"HARNESS_TEST_DOCKER_CREDENTIAL_MULTICALL=1",
				"HARNESS_TEST_DOCKER_CREDENTIAL_ARGV0="+filepath.Join("install dir with spaces", tc.argv0),
				"HARNESS_TEST_DOCKER_CREDENTIAL_OPERATION="+tc.operation,
			)
			cmd.Stdin = strings.NewReader(tc.input)
			var stdout, stderr bytes.Buffer
			cmd.Stdout, cmd.Stderr = &stdout, &stderr
			err := cmd.Run()
			exitCode := 0
			if err != nil {
				var exitErr *exec.ExitError
				if !errors.As(err, &exitErr) {
					t.Fatalf("starting multicall helper: %v", err)
				}
				exitCode = exitErr.ExitCode()
			}
			if exitCode != tc.wantExit {
				t.Fatalf("exit code = %d, want %d; stdout=%q stderr=%q err=%v", exitCode, tc.wantExit, stdout.String(), stderr.String(), err)
			}
			if stderr.String() != tc.wantStderr {
				t.Fatalf("stderr = %q, want %q", stderr.String(), tc.wantStderr)
			}
			if tc.wantSecret {
				credential := struct{ Username, Secret string }{}
				if err := json.Unmarshal(stdout.Bytes(), &credential); err != nil {
					t.Fatalf("stdout is not Docker credential JSON: %q: %v", stdout.String(), err)
				}
				if credential.Username != "_harness_sso_token" || credential.Secret != accessToken {
					t.Fatalf("unexpected Docker credential: %+v", credential)
				}
			} else if stdout.String() != tc.wantStdout {
				t.Fatalf("stdout = %q, want %q", stdout.String(), tc.wantStdout)
			}
			if tc.wantExit != 0 && strings.Contains(stdout.String(), accessToken) {
				t.Fatal("failed request emitted the SSO token")
			}
		})
	}
}

func multicallTestJWT(expiresAt time.Time) string {
	encode := func(value any) string {
		data, _ := json.Marshal(value)
		return base64.RawURLEncoding.EncodeToString(data)
	}
	return encode(map[string]string{"alg": "none"}) + "." + encode(map[string]int64{"exp": expiresAt.Unix()}) + ".signature"
}
