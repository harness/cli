// Copyright © 2026 Harness Inc.
// SPDX-License-Identifier: Apache-2.0

package mgmt

import (
	"os"
	"path/filepath"
	"runtime"
	"testing"

	"github.com/harness/cli/v3/pkg/cmdctx"
	"github.com/harness/cli/v3/pkg/hbase"
	"github.com/harness/cli/v3/pkg/release"
)

func stubCLIInstall(t *testing.T, binaryContent *string) {
	t.Helper()
	oldResolve := resolveCLIReleaseFn
	oldInstall := installCLIBinaryFn
	t.Cleanup(func() {
		resolveCLIReleaseFn = oldResolve
		installCLIBinaryFn = oldInstall
	})
	resolveCLIReleaseFn = func(_, _, _, _ string, _ bool) (*release.Release, string, error) {
		return &release.Release{TagName: "v9.9.9"}, "v9.9.9", nil
	}
	installCLIBinaryFn = func(_ *release.Release, _, _, _, destDir, binaryName, _ string) error {
		if err := os.MkdirAll(destDir, 0755); err != nil {
			return err
		}
		return os.WriteFile(filepath.Join(destDir, installedBinaryName(binaryName)), []byte(*binaryContent), 0755)
	}
}

func installCLIForTest(installDir string) error {
	return InstallCLIHandler(&cmdctx.Ctx{FlagValues: map[string]any{
		"install-dir": installDir,
		"force":       true,
		"core-only":   true,
	}})
}

func assertInstalledDockerHelper(t *testing.T, installDir, wantContent string) {
	t.Helper()
	for _, name := range []string{installBinaryName, dockerCredentialBinaryName} {
		path := filepath.Join(installDir, installedBinaryName(name))
		info, err := os.Stat(path)
		if err != nil {
			t.Fatalf("stat %s: %v", path, err)
		}
		data, err := os.ReadFile(path)
		if err != nil {
			t.Fatal(err)
		}
		if string(data) != wantContent {
			t.Errorf("%s content = %q, want %q", name, data, wantContent)
		}
		if runtime.GOOS != "windows" && info.Mode().Perm()&0111 == 0 {
			t.Errorf("%s is not executable: %v", path, info.Mode())
		}
	}
}

func TestInstallCLIInstallsDockerHelperInDefaultDirectory(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("LOCALAPPDATA", filepath.Join(home, "AppData", "Local"))
	content := "test-harness-binary"
	stubCLIInstall(t, &content)
	dockerConfig := filepath.Join(home, ".docker", "config.json")
	if err := os.MkdirAll(filepath.Dir(dockerConfig), 0700); err != nil {
		t.Fatal(err)
	}
	originalConfig := []byte(`{"credsStore":"existing"}`)
	if err := os.WriteFile(dockerConfig, originalConfig, 0600); err != nil {
		t.Fatal(err)
	}

	if err := installCLIForTest(""); err != nil {
		t.Fatalf("InstallCLIHandler: %v", err)
	}
	defaultDir, err := defaultInstallDir()
	if err != nil {
		t.Fatal(err)
	}
	assertInstalledDockerHelper(t, hbase.ExpandHomeDir(defaultDir), content)
	gotConfig, err := os.ReadFile(dockerConfig)
	if err != nil {
		t.Fatal(err)
	}
	if string(gotConfig) != string(originalConfig) {
		t.Errorf("install modified Docker config: %s", gotConfig)
	}
}

func TestInstallCLICustomDirectoryRefreshesDockerHelper(t *testing.T) {
	installDir := t.TempDir()
	content := "old-harness-binary"
	stubCLIInstall(t, &content)
	if err := installCLIForTest(installDir); err != nil {
		t.Fatalf("first InstallCLIHandler: %v", err)
	}
	assertInstalledDockerHelper(t, installDir, content)

	content = "upgraded-harness-binary"
	if err := installCLIForTest(installDir); err != nil {
		t.Fatalf("upgrade InstallCLIHandler: %v", err)
	}
	assertInstalledDockerHelper(t, installDir, content)
	if runtime.GOOS == "windows" && filepath.Ext(installedBinaryName(dockerCredentialBinaryName)) != ".exe" {
		t.Errorf("Windows helper name = %q, want .exe", installedBinaryName(dockerCredentialBinaryName))
	}
}
