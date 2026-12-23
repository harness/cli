// Copyright © 2026 Harness Inc.
// SPDX-License-Identifier: Apache-2.0

package har

import (
	"bytes"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"reflect"
	"runtime"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/harness/cli/v3/pkg/auth"
	"github.com/harness/cli/v3/pkg/cmdctx"
	"github.com/harness/cli/v3/pkg/config"
	"github.com/harness/cli/v3/pkg/hbase"
)

func TestConfigureDockerCreatesConfigAndParent(t *testing.T) {
	home, configPath := setupDockerConfigureProfiles(t, map[string]*config.Profile{
		"default": {AuthType: config.AuthTypeSSO, RegistryURL: "https://Registry.Example.com.:0443/a/registry/path"},
	})

	stdout, err := invokeConfigureDocker(t, "")
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(stdout, `Configured Docker credential helper "harness" for registry.example.com:443`) {
		t.Fatalf("stdout = %q, want normalized host success output", stdout)
	}
	assertDockerHelper(t, configPath, "registry.example.com:443", "harness")
	if info, err := os.Stat(configPath); err != nil || info.Mode().Perm() != 0600 {
		t.Fatalf("new Docker config mode = %v, err = %v; want 0600", info.Mode(), err)
	}
	if info, err := os.Stat(filepath.Dir(configPath)); err != nil || info.Mode().Perm() != 0700 {
		t.Fatalf("new Docker directory mode = %v, err = %v; want 0700", info.Mode(), err)
	}
	if backups := dockerConfigureBackups(t, home); len(backups) != 0 {
		t.Fatalf("new file backups = %v, want none", backups)
	}

	before, err := os.ReadFile(configPath)
	if err != nil {
		t.Fatal(err)
	}
	oldTime := time.Unix(123456789, 0)
	if err := os.Chtimes(configPath, oldTime, oldTime); err != nil {
		t.Fatal(err)
	}
	stdout, err = invokeConfigureDocker(t, "")
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(stdout, "already configured") {
		t.Fatalf("idempotent stdout = %q", stdout)
	}
	after, err := os.ReadFile(configPath)
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(after, before) {
		t.Fatalf("idempotent invocation changed config:\nbefore %s\nafter %s", before, after)
	}
	if info, err := os.Stat(configPath); err != nil || !info.ModTime().Equal(oldTime) {
		t.Fatalf("idempotent invocation rewrote config: modtime = %v, err = %v", info.ModTime(), err)
	}
	if backups := dockerConfigureBackups(t, home); len(backups) != 0 {
		t.Fatalf("idempotent invocation created backups: %v", backups)
	}
}

func TestConfigureDockerHonorsDockerConfig(t *testing.T) {
	home, defaultConfigPath := setupDockerConfigureProfiles(t, map[string]*config.Profile{
		"default": {AuthType: config.AuthTypeSSO, RegistryURL: "https://registry.example.com"},
	})
	defaultOriginal := []byte("{\n  \"auths\": {\"default.example.test\": {\"auth\": \"default-must-stay\"}},\n  \"credHelpers\": {\"default.example.test\": \"default-helper\"}\n}\n")
	writeDockerConfigureFile(t, defaultConfigPath, defaultOriginal, 0640)
	dockerDir := filepath.Join(home, "custom docker config with spaces")
	t.Setenv("DOCKER_CONFIG", dockerDir)
	configPath := filepath.Join(dockerDir, "config.json")

	stdout, err := invokeConfigureDocker(t, "")
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(stdout, configPath) {
		t.Fatalf("stdout = %q, want DOCKER_CONFIG path %q", stdout, configPath)
	}
	assertDockerHelper(t, configPath, "registry.example.com", "harness")
	assertDockerConfigureOriginal(t, defaultConfigPath, defaultOriginal, 0640)
	if backups := dockerConfigureBackups(t, home); len(backups) != 0 {
		t.Fatalf("new DOCKER_CONFIG file backups = %v, want none", backups)
	}

	original := []byte("{\n  \"auths\": {\"registry.example.com\": {\"auth\": \"custom-must-stay\"}},\n  \"credHelpers\": {\"other.example.com\": \"other\", \"registry.example.com\": \"stale\"}\n}\n")
	writeDockerConfigureFile(t, configPath, original, 0640)
	if _, err := invokeConfigureDocker(t, ""); err != nil {
		t.Fatal(err)
	}
	assertDockerHelper(t, configPath, "other.example.com", "other")
	assertDockerHelper(t, configPath, "registry.example.com", "harness")
	configured, err := os.ReadFile(configPath)
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Contains(configured, []byte("custom-must-stay")) {
		t.Fatalf("DOCKER_CONFIG auths entry was not preserved: %s", configured)
	}
	backups := dockerConfigureBackups(t, home)
	if len(backups) != 1 {
		t.Fatalf("DOCKER_CONFIG backups = %v, want one", backups)
	}
	assertDockerConfigureBackup(t, backups[0], original)
	assertDockerConfigureOriginal(t, defaultConfigPath, defaultOriginal, 0640)

	oldTime := time.Unix(123456789, 0)
	if err := os.Chtimes(configPath, oldTime, oldTime); err != nil {
		t.Fatal(err)
	}
	stdout, err = invokeConfigureDocker(t, "")
	if err != nil || !strings.Contains(stdout, "already configured") {
		t.Fatalf("idempotent DOCKER_CONFIG stdout = %q, err = %v", stdout, err)
	}
	if got, err := os.ReadFile(configPath); err != nil || !bytes.Equal(got, configured) {
		t.Fatalf("idempotent DOCKER_CONFIG invocation changed config: %s, %v", got, err)
	}
	if info, err := os.Stat(configPath); err != nil || info.Mode().Perm() != 0640 || !info.ModTime().Equal(oldTime) {
		t.Fatalf("idempotent DOCKER_CONFIG invocation changed metadata: %v, %v", info, err)
	}
	if got := dockerConfigureBackups(t, home); len(got) != 1 {
		t.Fatalf("idempotent DOCKER_CONFIG invocation created backup: %v", got)
	}
	assertDockerConfigureOriginal(t, defaultConfigPath, defaultOriginal, 0640)

	malformed := []byte("{\n  \"credHelpers\": [\n")
	writeDockerConfigureFile(t, configPath, malformed, 0640)
	if _, err := invokeConfigureDocker(t, ""); err == nil || !strings.Contains(err.Error(), "parsing Docker config") {
		t.Fatalf("malformed DOCKER_CONFIG error = %v", err)
	}
	assertDockerConfigureOriginal(t, configPath, malformed, 0640)
	assertDockerConfigureOriginal(t, defaultConfigPath, defaultOriginal, 0640)
	if got := dockerConfigureBackups(t, home); len(got) != 1 {
		t.Fatalf("malformed DOCKER_CONFIG invocation created backup: %v", got)
	}
}

func TestConfigureDockerPreservesUnrelatedJSONAndOtherHelpers(t *testing.T) {
	_, configPath := setupDockerConfigureProfiles(t, map[string]*config.Profile{
		"default": {AuthType: config.AuthTypeSSO, RegistryURL: "https://registry.example.com"},
	})
	original := []byte(`{
  "auths": {"other.example.com": {"auth": "synthetic-auth", "nested": [1, true, null]}},
  "credHelpers": {"other.example.com": "other-helper", "desktop.example.com": "desktop"},
  "credsStore": "desktop",
  "largeNumber": 9007199254740993,
  "experimental": {"enabled": false}
}`)
	writeDockerConfigureFile(t, configPath, original, 0640)

	if _, err := invokeConfigureDocker(t, ""); err != nil {
		t.Fatal(err)
	}
	before := decodeDockerConfigureObject(t, original)
	afterBytes, err := os.ReadFile(configPath)
	if err != nil {
		t.Fatal(err)
	}
	after := decodeDockerConfigureObject(t, afterBytes)
	for name, want := range before {
		if name == "credHelpers" {
			continue
		}
		if !jsonValuesEqual(t, want, after[name]) {
			t.Errorf("top-level field %q changed: before %s, after %s", name, want, after[name])
		}
	}
	assertDockerHelper(t, configPath, "other.example.com", "other-helper")
	assertDockerHelper(t, configPath, "desktop.example.com", "desktop")
	assertDockerHelper(t, configPath, "registry.example.com", "harness")
	if info, err := os.Stat(configPath); err != nil || info.Mode().Perm() != 0640 {
		t.Fatalf("Docker config mode = %v, err = %v; want original 0640", info.Mode(), err)
	}
}

func TestConfigureDockerReplacesOnlySelectedStaleEntry(t *testing.T) {
	_, configPath := setupDockerConfigureProfiles(t, map[string]*config.Profile{
		"default": {AuthType: config.AuthTypeSSO, RegistryURL: "https://registry.example.com"},
	})
	writeDockerConfigureFile(t, configPath, []byte(`{"auths":{"registry.example.com":{"auth":"synthetic-auth"}},"credHelpers":{"registry.example.com":"stale","other.example.com":"other"}}`), 0600)

	if _, err := invokeConfigureDocker(t, ""); err != nil {
		t.Fatal(err)
	}
	assertDockerHelper(t, configPath, "registry.example.com", "harness")
	assertDockerHelper(t, configPath, "other.example.com", "other")
	data, err := os.ReadFile(configPath)
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Contains(data, []byte(`"synthetic-auth"`)) {
		t.Fatalf("auths entry was not preserved: %s", data)
	}
}

func TestConfigureDockerBackupIdempotenceAndNonOverwrite(t *testing.T) {
	home, configPath := setupDockerConfigureProfiles(t, map[string]*config.Profile{
		"default": {AuthType: config.AuthTypeSSO, RegistryURL: "https://registry.example.com"},
	})
	original := []byte("{\n  \"credHelpers\": {\"registry.example.com\": \"stale\"}\n}\n")
	writeDockerConfigureFile(t, configPath, original, 0640)

	if _, err := invokeConfigureDocker(t, ""); err != nil {
		t.Fatal(err)
	}
	backups := dockerConfigureBackups(t, home)
	if len(backups) != 1 {
		t.Fatalf("backups after first mutation = %v, want one", backups)
	}
	assertDockerConfigureBackup(t, backups[0], original)
	firstBackupBytes, err := os.ReadFile(backups[0])
	if err != nil {
		t.Fatal(err)
	}
	firstBackupInfo, err := os.Stat(backups[0])
	if err != nil {
		t.Fatal(err)
	}

	configuredBytes, err := os.ReadFile(configPath)
	if err != nil {
		t.Fatal(err)
	}
	oldTime := time.Unix(123456789, 0)
	if err := os.Chtimes(configPath, oldTime, oldTime); err != nil {
		t.Fatal(err)
	}
	stdout, err := invokeConfigureDocker(t, "")
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(stdout, "already configured") {
		t.Fatalf("idempotent stdout = %q", stdout)
	}
	if got := dockerConfigureBackups(t, home); !reflect.DeepEqual(got, backups) {
		t.Fatalf("idempotent backups = %v, want unchanged %v", got, backups)
	}
	if got, err := os.ReadFile(configPath); err != nil || !bytes.Equal(got, configuredBytes) {
		t.Fatalf("idempotent config changed: %s, %v", got, err)
	}
	if info, err := os.Stat(configPath); err != nil || info.Mode().Perm() != 0640 || !info.ModTime().Equal(oldTime) {
		t.Fatalf("idempotent config metadata changed: info = %v, err = %v", info, err)
	}
	if got, err := os.ReadFile(backups[0]); err != nil || !bytes.Equal(got, firstBackupBytes) {
		t.Fatalf("idempotent backup content changed: %s, %v", got, err)
	}
	if got, err := os.Stat(backups[0]); err != nil || got.Mode() != firstBackupInfo.Mode() {
		t.Fatalf("idempotent backup mode changed: %v, %v", got, err)
	}

	secondOriginal := []byte(`{"credHelpers":{"registry.example.com":"another-stale"},"other":true}`)
	writeDockerConfigureFile(t, configPath, secondOriginal, 0640)
	if _, err := invokeConfigureDocker(t, ""); err != nil {
		t.Fatal(err)
	}
	backups = dockerConfigureBackups(t, home)
	if len(backups) != 2 {
		t.Fatalf("backups after second distinct original = %v, want two", backups)
	}
	if got, err := os.ReadFile(backups[0]); err != nil || !bytes.Equal(got, original) {
		t.Fatalf("first backup was overwritten: %s, %v", got, err)
	}
	assertDockerConfigureBackup(t, backups[1], secondOriginal)
}

func TestConfigureDockerRejectsUnsafeJSONWithoutMutation(t *testing.T) {
	tests := []struct {
		name string
		data string
	}{
		{name: "malformed JSON", data: `{"credHelpers":`},
		{name: "trailing JSON value", data: `{} {}`},
		{name: "top-level array", data: `[]`},
		{name: "top-level null", data: `null`},
		{name: "top-level string", data: `"config"`},
		{name: "credHelpers array", data: `{"credHelpers":[]}`},
		{name: "credHelpers null", data: `{"credHelpers":null}`},
		{name: "credHelpers string", data: `{"credHelpers":"harness"}`},
		{name: "selected null entry", data: `{"credHelpers":{"registry.example.com":null}}`},
		{name: "selected object entry", data: `{"credHelpers":{"registry.example.com":{}}}`},
		{name: "selected number entry", data: `{"credHelpers":{"registry.example.com":1}}`},
		{name: "selected boolean entry", data: `{"credHelpers":{"registry.example.com":true}}`},
		{name: "unrelated invalid entry", data: `{"credHelpers":{"registry.example.com":"harness","other.example.com":[]}}`},
		{name: "duplicate top-level key", data: `{"auths":{},"auths":{"other.example.com":{}}}`},
		{name: "duplicate helper key", data: `{"credHelpers":{"registry.example.com":"stale","registry.example.com":"harness"}}`},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			home, configPath := setupDockerConfigureProfiles(t, map[string]*config.Profile{
				"default": {AuthType: config.AuthTypeSSO, RegistryURL: "https://registry.example.com"},
			})
			original := []byte(tt.data)
			writeDockerConfigureFile(t, configPath, original, 0640)

			if _, err := invokeConfigureDocker(t, ""); err == nil {
				t.Fatal("configureDocker succeeded on unsafe JSON")
			}
			if got, err := os.ReadFile(configPath); err != nil || !bytes.Equal(got, original) {
				t.Fatalf("original bytes changed: %q, %v", got, err)
			}
			if info, err := os.Stat(configPath); err != nil || info.Mode().Perm() != 0640 {
				t.Fatalf("original mode changed: %v, %v", info, err)
			}
			if backups := dockerConfigureBackups(t, home); len(backups) != 0 {
				t.Fatalf("unsafe JSON created backups: %v", backups)
			}
		})
	}
}

func TestConfigureDockerRequiresUsableSavedProfileRegistryURL(t *testing.T) {
	tests := []struct {
		name        string
		registryURL string
	}{
		{name: "legacy missing URL"},
		{name: "whitespace URL", registryURL: " \t"},
		{name: "unsupported scheme", registryURL: "ftp://registry.example.com"},
		{name: "invalid port", registryURL: "https://registry.example.com:65536"},
		{name: "user information", registryURL: "https://synthetic-user@registry.example.com"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			home, configPath := setupDockerConfigureProfiles(t, map[string]*config.Profile{
				"work": {AuthType: config.AuthTypeSSO, RegistryURL: tt.registryURL},
			})
			_, err := invokeConfigureDocker(t, "work")
			if err == nil || !strings.Contains(err.Error(), `profile "work"`) || !strings.Contains(err.Error(), "harness --profile work auth login --sso --overwrite") {
				t.Fatalf("error = %v, want selected-profile SSO overwrite guidance", err)
			}
			if _, statErr := os.Stat(configPath); !errors.Is(statErr, os.ErrNotExist) {
				t.Fatalf("Docker config exists after profile error: %v", statErr)
			}
			if backups := dockerConfigureBackups(t, home); len(backups) != 0 {
				t.Fatalf("profile error created backups: %v", backups)
			}
		})
	}
}

func TestConfigureDockerProfilePrecedenceAndNoRediscovery(t *testing.T) {
	var infoRequests atomic.Int32
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		infoRequests.Add(1)
		http.Error(w, "unexpected discovery", http.StatusInternalServerError)
	}))
	defer server.Close()
	_, configPath := setupDockerConfigureProfiles(t, map[string]*config.Profile{
		"default":     {APIUrl: server.URL, AuthType: config.AuthTypeSSO, RegistryURL: "https://default.example.com"},
		"environment": {APIUrl: server.URL, AuthType: config.AuthTypeSSO, RegistryURL: "https://environment.example.com"},
		"explicit":    {APIUrl: server.URL, AuthType: config.AuthTypeSSO, RegistryURL: "https://explicit.example.com"},
	})
	t.Setenv(hbase.EnvProfile, "environment")
	t.Setenv(hbase.EnvAPIKey, "synthetic-environment-token-must-not-win")

	if _, err := invokeConfigureDocker(t, "explicit"); err != nil {
		t.Fatal(err)
	}
	assertDockerHelper(t, configPath, "explicit.example.com", "harness")
	if _, err := invokeConfigureDocker(t, ""); err != nil {
		t.Fatal(err)
	}
	assertDockerHelper(t, configPath, "environment.example.com", "harness")
	t.Setenv(hbase.EnvProfile, "")
	t.Setenv(hbase.EnvAPIKey, "")
	if _, err := invokeConfigureDocker(t, ""); err != nil {
		t.Fatal(err)
	}
	assertDockerHelper(t, configPath, "default.example.com", "harness")
	if got := infoRequests.Load(); got != 0 {
		t.Fatalf("configure made %d system/info requests, want none", got)
	}
}

func TestConfigureDockerHostNormalization(t *testing.T) {
	tests := []struct {
		name        string
		registryURL string
		wantHost    string
	}{
		{name: "case trailing dot and path", registryURL: "https://REGISTRY.EXAMPLE.COM./some/path", wantHost: "registry.example.com"},
		{name: "HTTPS explicit default port", registryURL: "https://registry.example.com:0443", wantHost: "registry.example.com:443"},
		{name: "HTTP explicit default port", registryURL: "http://registry.example.com:00080", wantHost: "registry.example.com:80"},
		{name: "nondefault port", registryURL: "https://registry.example.com:8443/v2/", wantHost: "registry.example.com:8443"},
		{name: "IPv6 default port", registryURL: "https://[2001:db8::1]/v2/", wantHost: "[2001:db8::1]"},
		{name: "IPv6 nondefault port", registryURL: "https://[2001:db8::1]:065535/v2/", wantHost: "[2001:db8::1]:65535"},
		{name: "application URL fallback", registryURL: "https://app.example.com/account", wantHost: "app.example.com"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			_, configPath := setupDockerConfigureProfiles(t, map[string]*config.Profile{
				"default": {AuthType: config.AuthTypeSSO, RegistryURL: tt.registryURL},
			})
			if _, err := invokeConfigureDocker(t, ""); err != nil {
				t.Fatal(err)
			}
			assertDockerHelper(t, configPath, tt.wantHost, "harness")
		})
	}
}

func TestConfigureDockerBackupFailureLeavesOriginalUntouched(t *testing.T) {
	home, configPath := setupDockerConfigureProfiles(t, map[string]*config.Profile{
		"default": {AuthType: config.AuthTypeSSO, RegistryURL: "https://registry.example.com"},
	})
	original := []byte(`{"credHelpers":{"other.example.com":"other"}}`)
	writeDockerConfigureFile(t, configPath, original, 0640)
	backupErr := errors.New("synthetic backup failure")
	originalBackup, originalWrite := dockerConfigBackupFile, dockerConfigAtomicWrite
	t.Cleanup(func() {
		dockerConfigBackupFile, dockerConfigAtomicWrite = originalBackup, originalWrite
	})
	dockerConfigBackupFile = func(string, string) (string, error) { return "", backupErr }
	writeCalled := false
	dockerConfigAtomicWrite = func(string, []byte, os.FileMode) error {
		writeCalled = true
		return nil
	}

	_, err := invokeConfigureDocker(t, "")
	if !errors.Is(err, backupErr) {
		t.Fatalf("error = %v, want backup cause", err)
	}
	if writeCalled {
		t.Fatal("Docker config write called after backup failure")
	}
	assertDockerConfigureOriginal(t, configPath, original, 0640)
	if backups := dockerConfigureBackups(t, home); len(backups) != 0 {
		t.Fatalf("backup failure created backups: %v", backups)
	}
}

func TestConfigureDockerWriteFailureLeavesOriginalAndBackupUntouched(t *testing.T) {
	home, configPath := setupDockerConfigureProfiles(t, map[string]*config.Profile{
		"default": {AuthType: config.AuthTypeSSO, RegistryURL: "https://registry.example.com"},
	})
	original := []byte(`{"credHelpers":{"other.example.com":"other"}}`)
	writeDockerConfigureFile(t, configPath, original, 0640)
	writeErr := errors.New("synthetic atomic write failure")
	originalBackup, originalWrite := dockerConfigBackupFile, dockerConfigAtomicWrite
	t.Cleanup(func() {
		dockerConfigBackupFile, dockerConfigAtomicWrite = originalBackup, originalWrite
	})
	dockerConfigAtomicWrite = func(string, []byte, os.FileMode) error { return writeErr }

	_, err := invokeConfigureDocker(t, "")
	if !errors.Is(err, writeErr) {
		t.Fatalf("error = %v, want write cause", err)
	}
	assertDockerConfigureOriginal(t, configPath, original, 0640)
	backups := dockerConfigureBackups(t, home)
	if len(backups) != 1 {
		t.Fatalf("backups = %v, want exact pre-write backup", backups)
	}
	assertDockerConfigureBackup(t, backups[0], original)
}

func TestConfigureDockerWarnsWhenHelperUsesAnotherProfile(t *testing.T) {
	setupDockerConfigureProfiles(t, map[string]*config.Profile{
		"default": {AuthType: config.AuthTypePAT},
		"work":    {AuthType: config.AuthTypeSSO, RegistryURL: "https://registry.example.com"},
	})
	for _, tc := range []struct {
		name, flag, env string
		wantWarning     bool
	}{
		{name: "flag only", flag: "work", wantWarning: true},
		{name: "already configured", flag: "work", wantWarning: true},
		{name: "HARNESS_PROFILE", env: "work"},
		{name: "flag overrides HARNESS_PROFILE", flag: "work", env: "default", wantWarning: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Setenv(hbase.EnvProfile, tc.env)
			stderrR, stderrW, err := os.Pipe()
			if err != nil {
				t.Fatal(err)
			}
			oldStderr := os.Stderr
			os.Stderr = stderrW
			_, configureErr := invokeConfigureDocker(t, tc.flag)
			os.Stderr = oldStderr
			_ = stderrW.Close()
			stderr, err := io.ReadAll(stderrR)
			_ = stderrR.Close()
			if configureErr != nil || err != nil {
				t.Fatal(configureErr, err)
			}
			if got := strings.Contains(string(stderr), "Set HARNESS_PROFILE=work"); got != tc.wantWarning {
				t.Fatalf("stderr = %q, want warning %v", stderr, tc.wantWarning)
			}
		})
	}
}

func TestConfigureDockerRequiresHelperOnPath(t *testing.T) {
	_, configPath := setupDockerConfigureProfiles(t, map[string]*config.Profile{
		"default": {AuthType: config.AuthTypeSSO, RegistryURL: "https://registry.example.com"},
	})
	t.Setenv("PATH", t.TempDir())
	if _, err := invokeConfigureDocker(t, ""); err == nil || !strings.Contains(err.Error(), "docker-credential-harness is not on PATH") {
		t.Fatalf("error = %v, want missing helper", err)
	}
	if _, err := os.Stat(configPath); !os.IsNotExist(err) {
		t.Fatalf("Docker config written without the helper: %v", err)
	}
}

func TestConfigureDockerKeepsSymlinkAndAcceptsEmptyConfig(t *testing.T) {
	home, configPath := setupDockerConfigureProfiles(t, map[string]*config.Profile{
		"default": {AuthType: config.AuthTypeSSO, RegistryURL: "https://registry.example.com"},
	})
	target := filepath.Join(home, "dotfiles", "docker.json")
	writeDockerConfigureFile(t, target, nil, 0640)
	if err := os.MkdirAll(filepath.Dir(configPath), 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(target, configPath); err != nil {
		t.Skipf("symlinks unavailable: %v", err)
	}
	if _, err := invokeConfigureDocker(t, ""); err != nil {
		t.Fatal(err)
	}
	if info, err := os.Lstat(configPath); err != nil || info.Mode()&os.ModeSymlink == 0 {
		t.Fatalf("config.json is no longer a symlink: %v, %v", info, err)
	}
	assertDockerHelper(t, target, "registry.example.com", "harness")
}

func setupDockerConfigureProfiles(t *testing.T, profiles map[string]*config.Profile) (string, string) {
	t.Helper()
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("USERPROFILE", home)
	t.Setenv(hbase.EnvCLIHome, filepath.Join(home, ".harness"))
	t.Setenv(hbase.EnvProfile, "")
	t.Setenv(hbase.EnvAPIKey, "")
	t.Setenv("DOCKER_CONFIG", "")
	bin := filepath.Join(home, "bin")
	helper := "docker-credential-harness"
	if runtime.GOOS == "windows" {
		helper += ".exe"
	}
	if err := os.MkdirAll(bin, 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(bin, helper), []byte("#!/bin/sh\n"), 0700); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", bin+string(os.PathListSeparator)+os.Getenv("PATH"))
	if err := config.SaveConfig(&config.Config{Profiles: profiles}); err != nil {
		t.Fatal(err)
	}
	for name, profile := range profiles {
		if profile.AuthType == config.AuthTypeSSO {
			if err := auth.SetSSOCredentials(name, "synthetic-sso-access", "synthetic-sso-refresh"); err != nil {
				t.Fatal(err)
			}
		} else if err := auth.SetCredential(name, "synthetic-pat"); err != nil {
			t.Fatal(err)
		}
	}
	return home, filepath.Join(home, ".docker", "config.json")
}

func invokeConfigureDocker(t *testing.T, profile string) (string, error) {
	t.Helper()
	stdoutR, stdoutW, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	oldStdout := os.Stdout
	os.Stdout = stdoutW
	defer func() { os.Stdout = oldStdout }()
	handlerErr := configureDocker(&cmdctx.Ctx{FlagValues: map[string]any{"profile": profile}})
	_ = stdoutW.Close()
	os.Stdout = oldStdout
	output, readErr := io.ReadAll(stdoutR)
	_ = stdoutR.Close()
	if readErr != nil {
		t.Fatal(readErr)
	}
	return string(output), handlerErr
}

func writeDockerConfigureFile(t *testing.T, path string, data []byte, perm os.FileMode) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, data, perm); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(path, perm); err != nil {
		t.Fatal(err)
	}
}

func assertDockerHelper(t *testing.T, path, host, want string) {
	t.Helper()
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	config := decodeDockerConfigureObject(t, data)
	helpers := decodeDockerConfigureObject(t, config["credHelpers"])
	var got string
	if err := json.Unmarshal(helpers[host], &got); err != nil || got != want {
		t.Fatalf("credHelpers[%q] = %q, err = %v; want %q; config = %s", host, got, err, want, data)
	}
}

func decodeDockerConfigureObject(t *testing.T, data []byte) map[string]json.RawMessage {
	t.Helper()
	object, err := decodeDockerJSONObject(data, "test JSON object")
	if err != nil {
		t.Fatal(err)
	}
	return object
}

func jsonValuesEqual(t *testing.T, left, right json.RawMessage) bool {
	t.Helper()
	decode := func(data json.RawMessage) any {
		decoder := json.NewDecoder(bytes.NewReader(data))
		decoder.UseNumber()
		var value any
		if err := decoder.Decode(&value); err != nil {
			t.Fatal(err)
		}
		return value
	}
	return reflect.DeepEqual(decode(left), decode(right))
}

func dockerConfigureBackups(t *testing.T, home string) []string {
	t.Helper()
	paths, err := filepath.Glob(filepath.Join(home, ".harness", "docker-config-backup-*"))
	if err != nil {
		t.Fatal(err)
	}
	return paths
}

func assertDockerConfigureBackup(t *testing.T, path string, want []byte) {
	t.Helper()
	got, err := os.ReadFile(path)
	if err != nil || !bytes.Equal(got, want) {
		t.Fatalf("backup %s = %q, %v; want exact original %q", path, got, err, want)
	}
	if info, err := os.Stat(path); err != nil || info.Mode().Perm() != 0600 {
		t.Fatalf("backup %s mode = %v, err = %v; want 0600", path, info.Mode(), err)
	}
}

func assertDockerConfigureOriginal(t *testing.T, path string, want []byte, wantMode os.FileMode) {
	t.Helper()
	got, err := os.ReadFile(path)
	if err != nil || !bytes.Equal(got, want) {
		t.Fatalf("original = %q, %v; want unchanged %q", got, err, want)
	}
	if info, err := os.Stat(path); err != nil || info.Mode().Perm() != wantMode {
		t.Fatalf("original mode = %v, err = %v; want %v", info.Mode(), err, wantMode)
	}
}
