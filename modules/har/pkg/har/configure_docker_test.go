// Copyright © 2026 Harness Inc.
// SPDX-License-Identifier: Apache-2.0

package har

import (
	"bytes"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/harness/cli/v3/pkg/auth"
	"github.com/harness/cli/v3/pkg/cmdctx"
	"github.com/harness/cli/v3/pkg/config"
	"github.com/harness/cli/v3/pkg/hbase"
)

func decodeDockerConfig(t *testing.T, path string) map[string]any {
	t.Helper()
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	decoder := json.NewDecoder(bytes.NewReader(data))
	decoder.UseNumber()
	var got map[string]any
	if err := decoder.Decode(&got); err != nil {
		t.Fatal(err)
	}
	return got
}

func dockerBackups(t *testing.T, home string) []string {
	t.Helper()
	matches, err := filepath.Glob(filepath.Join(home, ".harness", "docker-config-backup-*"))
	if err != nil {
		t.Fatal(err)
	}
	return matches
}

func TestUpdateDockerCredHelperCreatesConfig(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	path := filepath.Join(home, "new", "docker", "config.json")
	changed, backup, err := updateDockerCredHelper(path, "registry.example.test")
	if err != nil || !changed || backup != "" {
		t.Fatalf("changed=%v backup=%q error=%v", changed, backup, err)
	}
	got := decodeDockerConfig(t, path)
	helpers := got["credHelpers"].(map[string]any)
	if helpers["registry.example.test"] != "harness" {
		t.Errorf("credHelpers = %v", helpers)
	}
	if backups := dockerBackups(t, home); len(backups) != 0 {
		t.Errorf("unexpected backups %v", backups)
	}
}

func TestUpdateDockerCredHelperBacksUpPreservesAndIsIdempotent(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	path := filepath.Join(home, ".docker", "config.json")
	if err := os.MkdirAll(filepath.Dir(path), 0700); err != nil {
		t.Fatal(err)
	}
	original := []byte(`{
  "auths": {"other.example.test": {"auth": "keep"}},
  "credsStore": "desktop",
  "credHelpers": {"other.example.test": "other"},
  "experimental": "enabled",
  "nested": {"largeNumber": 12345678901234567890, "items": [true, null]}
}`)
	if err := os.WriteFile(path, original, 0600); err != nil {
		t.Fatal(err)
	}

	changed, backup, err := updateDockerCredHelper(path, "Registry.Example.test")
	if err != nil || !changed || backup == "" {
		t.Fatalf("changed=%v backup=%q error=%v", changed, backup, err)
	}
	backupData, err := os.ReadFile(backup)
	if err != nil || !bytes.Equal(backupData, original) {
		t.Fatalf("backup does not match original: %v", err)
	}
	got := decodeDockerConfig(t, path)
	if got["credsStore"] != "desktop" || got["experimental"] != "enabled" {
		t.Errorf("top-level settings were not preserved: %v", got)
	}
	helpers := got["credHelpers"].(map[string]any)
	if helpers["other.example.test"] != "other" || helpers["Registry.Example.test"] != "harness" {
		t.Errorf("credHelpers = %v", helpers)
	}
	nested := got["nested"].(map[string]any)
	if nested["largeNumber"].(json.Number).String() != "12345678901234567890" {
		t.Errorf("unknown numeric value changed: %v", nested["largeNumber"])
	}

	firstWrite := decodeDockerConfig(t, path)
	fixedTime := time.Unix(123456789, 0)
	if err := os.Chtimes(path, fixedTime, fixedTime); err != nil {
		t.Fatal(err)
	}
	changed, secondBackup, err := updateDockerCredHelper(path, "Registry.Example.test")
	if err != nil || changed || secondBackup != "" {
		t.Fatalf("second run changed=%v backup=%q error=%v", changed, secondBackup, err)
	}
	info, err := os.Stat(path)
	if err != nil || !info.ModTime().Equal(fixedTime) {
		t.Errorf("idempotent run rewrote config: info=%v error=%v", info, err)
	}
	if backups := dockerBackups(t, home); len(backups) != 1 {
		t.Errorf("backups after idempotent run = %v", backups)
	}
	secondWrite := decodeDockerConfig(t, path)
	if !jsonEqual(firstWrite, secondWrite) {
		t.Errorf("idempotent run changed config: %v -> %v", firstWrite, secondWrite)
	}
}

func jsonEqual(a, b any) bool {
	aJSON, _ := json.Marshal(a)
	bJSON, _ := json.Marshal(b)
	return bytes.Equal(aJSON, bJSON)
}

func TestUpdateDockerCredHelperMalformedConfigIsUntouched(t *testing.T) {
	for _, tt := range []struct {
		name    string
		content string
	}{
		{name: "invalid JSON", content: `{not-json`},
		{name: "null document", content: `null`},
		{name: "non-object helpers", content: `{"credHelpers":[]}`},
		{name: "non-string active helper", content: `{"credHelpers":{"registry.example.test":42}}`},
	} {
		t.Run(tt.name, func(t *testing.T) {
			home := t.TempDir()
			t.Setenv("HOME", home)
			path := filepath.Join(home, ".docker", "config.json")
			if err := os.MkdirAll(filepath.Dir(path), 0700); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(path, []byte(tt.content), 0600); err != nil {
				t.Fatal(err)
			}
			changed, backup, err := updateDockerCredHelper(path, "registry.example.test")
			if err == nil || changed || backup != "" {
				t.Fatalf("changed=%v backup=%q error=%v", changed, backup, err)
			}
			got, readErr := os.ReadFile(path)
			if readErr != nil || string(got) != tt.content {
				t.Errorf("malformed config changed: %q, error=%v", got, readErr)
			}
			if backups := dockerBackups(t, home); len(backups) != 0 {
				t.Errorf("unexpected backups %v", backups)
			}
		})
	}
}

func TestDockerConfigPathHonorsDockerConfig(t *testing.T) {
	dir := t.TempDir()
	t.Setenv("DOCKER_CONFIG", dir)
	got, err := dockerConfigPath()
	if err != nil || got != filepath.Join(dir, "config.json") {
		t.Errorf("dockerConfigPath() = %q, %v", got, err)
	}
}

func TestConfigureDockerUsesCanonicalProfileRegistryHost(t *testing.T) {
	for _, tt := range []struct {
		name        string
		registryURL string
		wantHost    string
	}{
		{name: "DNS host", registryURL: "https://Registry.Example.test/", wantHost: "registry.example.test"},
		{name: "portless IPv6", registryURL: "https://[2001:DB8::1]/", wantHost: "[2001:db8::1]"},
	} {
		t.Run(tt.name, func(t *testing.T) {
			dir := t.TempDir()
			t.Setenv("DOCKER_CONFIG", dir)
			t.Setenv("HOME", t.TempDir())
			err := configureDocker(&cmdctx.Ctx{Auth: &auth.ResolvedAuth{
				Source:      "profile:default",
				AuthType:    auth.AuthTypeSSO,
				APIUrl:      hbase.DefaultAPIURL,
				RegistryURL: tt.registryURL,
			}})
			if err != nil {
				t.Fatal(err)
			}
			got := decodeDockerConfig(t, filepath.Join(dir, "config.json"))
			helpers := got["credHelpers"].(map[string]any)
			if len(helpers) != 1 || helpers[tt.wantHost] != "harness" {
				t.Errorf("credHelpers = %v", helpers)
			}
		})
	}
}

func TestConfigureDockerRejectsProfileWithFailedRegistryDiscovery(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv(hbase.EnvCLIHome, filepath.Join(home, ".harness"))
	t.Setenv(hbase.EnvAPIKey, "")
	t.Setenv(hbase.EnvProfile, "")
	dir := t.TempDir()
	t.Setenv("DOCKER_CONFIG", dir)
	if err := config.SaveConfig(&config.Config{Profiles: map[string]*config.Profile{
		"default": {APIUrl: "http://127.0.0.1:1", AccountID: "test-account", AuthType: auth.AuthTypeSSO},
	}}); err != nil {
		t.Fatal(err)
	}
	if err := auth.SetSSOCredentials("default", "test-access-token", "test-refresh-token"); err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(dir, "config.json")
	original := []byte(`{"credsStore":"desktop","credHelpers":{"other.example.test":"other"}}`)
	if err := os.WriteFile(path, original, 0600); err != nil {
		t.Fatal(err)
	}

	err := configureDocker(&cmdctx.Ctx{FlagValues: map[string]any{}})
	if err == nil || !strings.Contains(err.Error(), "missing registry_url") {
		t.Fatalf("configureDocker() error = %v, want missing registry_url", err)
	}
	got, readErr := os.ReadFile(path)
	if readErr != nil || !bytes.Equal(got, original) {
		t.Errorf("Docker config changed: %q, error=%v", got, readErr)
	}
	if backups := dockerBackups(t, home); len(backups) != 0 {
		t.Errorf("unexpected backups %v", backups)
	}
}

func TestConfigureDockerRejectsNonSSOBeforeWriting(t *testing.T) {
	dir := t.TempDir()
	t.Setenv("DOCKER_CONFIG", dir)
	for _, resolved := range []*auth.ResolvedAuth{
		{Source: "profile:default", AuthType: auth.AuthTypePAT},
		{Source: auth.SourceEnv, AuthType: auth.AuthTypeSSO},
	} {
		err := configureDocker(&cmdctx.Ctx{Auth: resolved})
		if err == nil || !strings.Contains(err.Error(), "saved SSO profile") {
			t.Errorf("configureDocker() error = %v", err)
		}
	}
	if _, err := os.Stat(filepath.Join(dir, "config.json")); !os.IsNotExist(err) {
		t.Errorf("config was created for non-SSO auth: %v", err)
	}
}
