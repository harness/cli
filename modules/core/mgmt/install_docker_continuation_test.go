// Copyright © 2026 Harness Inc.
// SPDX-License-Identifier: Apache-2.0

package mgmt

import (
	"errors"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/harness/cli/v3/pkg/cmdctx"
	"github.com/harness/cli/v3/pkg/hbase"
)

func TestInstallCLIHelperFailureContinuation(t *testing.T) {
	for _, coreOnly := range []bool{false, true} {
		t.Run(map[bool]string{false: "full upgrade", true: "core only"}[coreOnly], func(t *testing.T) {
			installDir := t.TempDir()
			installFakeCLIRelease(t, "v2.0.0")
			setInstallTestVersion(t, "1.0.0")

			oldHelperInstall := installDockerCredentialHelperFn
			oldRunInstalled := runInstalledBinaryFn
			t.Cleanup(func() {
				installDockerCredentialHelperFn = oldHelperInstall
				runInstalledBinaryFn = oldRunInstalled
			})
			helperErr := errors.New("synthetic helper installation failure")
			installDockerCredentialHelperFn = func(string) error { return helperErr }
			var calls []string
			runInstalledBinaryFn = func(_ string, args ...string) error {
				calls = append(calls, strings.Join(args, " "))
				if len(args) > 0 && args[0] == hbase.PostUpgradeFlag {
					return errors.New("synthetic post-upgrade failure")
				}
				return errors.New("synthetic plugin failure")
			}

			stdout, err := captureInstallStdout(t, func() error {
				return InstallCLIHandler(&cmdctx.Ctx{FlagValues: map[string]any{
					"install-dir": installDir,
					"version":     "v2.0.0",
					"force":       true,
					"core-only":   coreOnly,
				}})
			})
			if !errors.Is(err, helperErr) {
				t.Fatalf("InstallCLIHandler error = %v, want helper failure", err)
			}
			if _, readErr := os.ReadFile(filepath.Join(installDir, installedBinaryName(installBinaryName))); readErr != nil {
				t.Fatalf("replacement core binary is unavailable: %v", readErr)
			}

			if coreOnly {
				if len(calls) != 0 {
					t.Fatalf("core-only invoked remaining upgrade steps: %v", calls)
				}
				if strings.Contains(stdout, "post-upgrade") || strings.Contains(stdout, "update plugins") {
					t.Fatalf("core-only emitted full-upgrade warnings: %q", stdout)
				}
				return
			}
			wantCalls := []string{"install plugin all", hbase.PostUpgradeFlag}
			if strings.Join(calls, "|") != strings.Join(wantCalls, "|") {
				t.Fatalf("remaining upgrade calls = %v, want %v", calls, wantCalls)
			}
			for _, warning := range []string{
				"warning: could not update plugins: synthetic plugin failure",
				"warning: post-upgrade hook failed: synthetic post-upgrade failure",
			} {
				if !strings.Contains(stdout, warning) {
					t.Errorf("stdout %q does not contain %q", stdout, warning)
				}
			}
		})
	}
}

func captureInstallStdout(t *testing.T, fn func() error) (string, error) {
	t.Helper()
	reader, writer, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	oldStdout := os.Stdout
	os.Stdout = writer
	callErr := fn()
	os.Stdout = oldStdout
	if err := writer.Close(); err != nil {
		t.Fatal(err)
	}
	output, err := io.ReadAll(reader)
	if err != nil {
		t.Fatal(err)
	}
	if err := reader.Close(); err != nil {
		t.Fatal(err)
	}
	return string(output), callErr
}
