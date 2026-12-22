// Copyright © 2026 Harness Inc.
// SPDX-License-Identifier: Apache-2.0

package har

import (
	"bytes"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/harness/cli/v3/pkg/config"
	"github.com/harness/cli/v3/pkg/hbase"
)

func TestConfigureDockerPublicPluginSmoke(t *testing.T) {
	root, err := filepath.Abs(filepath.Join("..", "..", "..", ".."))
	if err != nil {
		t.Fatal(err)
	}
	binDir := t.TempDir()
	suffix := ""
	if runtime.GOOS == "windows" {
		suffix = ".exe"
	}
	harnessPath := filepath.Join(binDir, "harness"+suffix)
	pluginPath := filepath.Join(binDir, "harness-har"+suffix)
	for _, build := range []struct {
		dir         string
		packagePath string
		output      string
	}{
		{dir: root, packagePath: "./cmd/harness", output: harnessPath},
		{dir: filepath.Join(root, "modules", "har"), packagePath: "./cmd/harness-har", output: pluginPath},
	} {
		cmd := exec.Command("go", "build", "-o", build.output, build.packagePath)
		cmd.Dir = build.dir
		if output, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("building %s: %v\n%s", build.packagePath, err, output)
		}
	}

	home, configPath := setupDockerConfigureProfiles(t, map[string]*config.Profile{
		"default": {AuthType: config.AuthTypeSSO, RegistryURL: "https://Registry.Example.com.:0443/a/registry/path"},
	})
	specDir := filepath.Join(home, ".harness", "spec")
	if err := os.MkdirAll(specDir, 0700); err != nil {
		t.Fatal(err)
	}
	spec, err := os.ReadFile(filepath.Join(root, "pkg", "spec", "har.spec.yaml"))
	if err != nil {
		t.Fatal(err)
	}
	provenance := fmt.Sprintf("version: 0.0.0\nbinary_path: %s\n", strconv.Quote(pluginPath))
	if err := os.WriteFile(filepath.Join(specDir, "har.spec.yaml"), append([]byte(provenance), spec...), 0600); err != nil {
		t.Fatal(err)
	}

	code, stdout, stderr := runDockerConfigurePublic(t, harnessPath, home, "--help")
	if code != 0 {
		t.Fatalf("help: exit = %d, stdout = %q, stderr = %q", code, stdout, stderr)
	}
	for _, documented := range []string{"$DOCKER_CONFIG/config.json", "DOCKER_CONFIG is nonempty", "~/.docker/config.json"} {
		if !strings.Contains(stdout, documented) {
			t.Errorf("help stdout = %q, want documented config path %q", stdout, documented)
		}
	}

	code, stdout, stderr = runDockerConfigurePublic(t, harnessPath, home)
	if code != 0 {
		t.Fatalf("create: exit = %d, stdout = %q, stderr = %q", code, stdout, stderr)
	}
	assertDockerHelper(t, configPath, "registry.example.com:443", "harness")

	original := []byte("{\n  \"auths\": {\"other.example.com\": {\"auth\": \"synthetic-auth\"}},\n  \"credHelpers\": {\"other.example.com\": \"other\", \"registry.example.com:443\": \"stale\"}\n}\n")
	writeDockerConfigureFile(t, configPath, original, 0640)
	code, stdout, stderr = runDockerConfigurePublic(t, harnessPath, home)
	if code != 0 {
		t.Fatalf("preserve: exit = %d, stdout = %q, stderr = %q", code, stdout, stderr)
	}
	assertDockerHelper(t, configPath, "other.example.com", "other")
	assertDockerHelper(t, configPath, "registry.example.com:443", "harness")
	backups := dockerConfigureBackups(t, home)
	if len(backups) != 1 {
		t.Fatalf("public preserve backups = %v, want one", backups)
	}
	assertDockerConfigureBackup(t, backups[0], original)

	configured, err := os.ReadFile(configPath)
	if err != nil {
		t.Fatal(err)
	}
	oldTime := time.Unix(123456789, 0)
	if err := os.Chtimes(configPath, oldTime, oldTime); err != nil {
		t.Fatal(err)
	}
	code, stdout, stderr = runDockerConfigurePublic(t, harnessPath, home)
	if code != 0 || !strings.Contains(stdout, "already configured") {
		t.Fatalf("idempotent: exit = %d, stdout = %q, stderr = %q", code, stdout, stderr)
	}
	if got, err := os.ReadFile(configPath); err != nil || !bytes.Equal(got, configured) {
		t.Fatalf("idempotent public invocation changed config: %s, %v", got, err)
	}
	if info, err := os.Stat(configPath); err != nil || info.Mode().Perm() != 0640 || !info.ModTime().Equal(oldTime) {
		t.Fatalf("idempotent public invocation changed metadata: %v, %v", info, err)
	}
	if got := dockerConfigureBackups(t, home); len(got) != 1 {
		t.Fatalf("idempotent public invocation created backup: %v", got)
	}

	malformed := []byte("{\n  \"credHelpers\": [\n")
	writeDockerConfigureFile(t, configPath, malformed, 0640)
	code, stdout, stderr = runDockerConfigurePublic(t, harnessPath, home)
	if code == 0 || !strings.Contains(stderr, "parsing Docker config") {
		t.Fatalf("malformed: exit = %d, stdout = %q, stderr = %q", code, stdout, stderr)
	}
	assertDockerConfigureOriginal(t, configPath, malformed, 0640)
	if got := dockerConfigureBackups(t, home); len(got) != 1 {
		t.Fatalf("malformed public invocation created backup: %v", got)
	}

	customHome, defaultConfigPath := setupDockerConfigureProfiles(t, map[string]*config.Profile{
		"default": {AuthType: config.AuthTypeSSO, RegistryURL: "https://Registry.Example.com.:0443/a/registry/path"},
	})
	customSpecDir := filepath.Join(customHome, ".harness", "spec")
	if err := os.MkdirAll(customSpecDir, 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(customSpecDir, "har.spec.yaml"), append([]byte(provenance), spec...), 0600); err != nil {
		t.Fatal(err)
	}
	defaultOriginal := []byte("{\n  \"auths\": {\"default.example.com\": {\"auth\": \"default-must-stay\"}},\n  \"credHelpers\": {\"default.example.com\": \"default-helper\"}\n}\n")
	writeDockerConfigureFile(t, defaultConfigPath, defaultOriginal, 0640)
	dockerDir := filepath.Join(customHome, "custom docker config with spaces")
	t.Setenv("DOCKER_CONFIG", dockerDir)
	customConfigPath := filepath.Join(dockerDir, "config.json")

	code, stdout, stderr = runDockerConfigurePublic(t, harnessPath, customHome)
	if code != 0 {
		t.Fatalf("DOCKER_CONFIG create: exit = %d, stdout = %q, stderr = %q", code, stdout, stderr)
	}
	if !strings.Contains(stdout, customConfigPath) {
		t.Fatalf("DOCKER_CONFIG stdout = %q, want custom config path %q", stdout, customConfigPath)
	}
	assertDockerHelper(t, customConfigPath, "registry.example.com:443", "harness")
	assertDockerConfigureOriginal(t, defaultConfigPath, defaultOriginal, 0640)

	customOriginal := []byte("{\n  \"auths\": {\"other.example.com\": {\"auth\": \"custom-must-stay\"}},\n  \"credHelpers\": {\"other.example.com\": \"other\", \"registry.example.com:443\": \"stale\"}\n}\n")
	writeDockerConfigureFile(t, customConfigPath, customOriginal, 0640)
	code, stdout, stderr = runDockerConfigurePublic(t, harnessPath, customHome)
	if code != 0 {
		t.Fatalf("DOCKER_CONFIG preserve: exit = %d, stdout = %q, stderr = %q", code, stdout, stderr)
	}
	assertDockerHelper(t, customConfigPath, "other.example.com", "other")
	assertDockerHelper(t, customConfigPath, "registry.example.com:443", "harness")
	customBackups := dockerConfigureBackups(t, customHome)
	if len(customBackups) != 1 {
		t.Fatalf("DOCKER_CONFIG preserve backups = %v, want one", customBackups)
	}
	assertDockerConfigureBackup(t, customBackups[0], customOriginal)
	assertDockerConfigureOriginal(t, defaultConfigPath, defaultOriginal, 0640)

	customConfigured, err := os.ReadFile(customConfigPath)
	if err != nil {
		t.Fatal(err)
	}
	customOldTime := time.Unix(123456789, 0)
	if err := os.Chtimes(customConfigPath, customOldTime, customOldTime); err != nil {
		t.Fatal(err)
	}
	code, stdout, stderr = runDockerConfigurePublic(t, harnessPath, customHome)
	if code != 0 || !strings.Contains(stdout, "already configured") {
		t.Fatalf("DOCKER_CONFIG idempotent: exit = %d, stdout = %q, stderr = %q", code, stdout, stderr)
	}
	if got, err := os.ReadFile(customConfigPath); err != nil || !bytes.Equal(got, customConfigured) {
		t.Fatalf("idempotent DOCKER_CONFIG invocation changed config: %s, %v", got, err)
	}
	if info, err := os.Stat(customConfigPath); err != nil || info.Mode().Perm() != 0640 || !info.ModTime().Equal(customOldTime) {
		t.Fatalf("idempotent DOCKER_CONFIG invocation changed metadata: %v, %v", info, err)
	}
	if got := dockerConfigureBackups(t, customHome); len(got) != 1 {
		t.Fatalf("idempotent DOCKER_CONFIG invocation created backup: %v", got)
	}
	assertDockerConfigureOriginal(t, defaultConfigPath, defaultOriginal, 0640)

	customMalformed := []byte("{\n  \"credHelpers\": [\n")
	writeDockerConfigureFile(t, customConfigPath, customMalformed, 0640)
	code, stdout, stderr = runDockerConfigurePublic(t, harnessPath, customHome)
	if code == 0 || !strings.Contains(stderr, "parsing Docker config") {
		t.Fatalf("DOCKER_CONFIG malformed: exit = %d, stdout = %q, stderr = %q", code, stdout, stderr)
	}
	assertDockerConfigureOriginal(t, customConfigPath, customMalformed, 0640)
	assertDockerConfigureOriginal(t, defaultConfigPath, defaultOriginal, 0640)
	if got := dockerConfigureBackups(t, customHome); len(got) != 1 {
		t.Fatalf("malformed DOCKER_CONFIG invocation created backup: %v", got)
	}
}

func runDockerConfigurePublic(t *testing.T, harnessPath, home string, args ...string) (int, string, string) {
	t.Helper()
	cmd := exec.Command(harnessPath, append([]string{"configure", "registry:docker"}, args...)...)
	cmd.Dir = home
	cmd.Env = append(os.Environ(),
		"HOME="+home,
		"USERPROFILE="+home,
		hbase.EnvCLIHome+"="+filepath.Join(home, ".harness"),
		hbase.EnvProfile+"=",
		hbase.EnvAPIKey+"=",
		hbase.EnvNoUpdateCheck+"=1",
		hbase.EnvNoTelemetry+"=1",
	)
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
	t.Fatalf("running public configure command: %v", err)
	return -1, "", ""
}
