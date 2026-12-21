// Copyright © 2026 Harness Inc.
// SPDX-License-Identifier: Apache-2.0

package aievals

import (
	"bytes"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"testing"

	"github.com/harness/cli/v3/pkg/cmdctx"
)

func TestSetupWorkflowPlacesSkill(t *testing.T) {
	destination := filepath.Join(t.TempDir(), "SKILL.md")
	ctx := &cmdctx.Ctx{FlagValues: map[string]any{"skill-dir": destination}}
	if err := setupWorkflow(ctx); err != nil {
		t.Fatalf("setupWorkflow returned error: %v", err)
	}
	body, err := os.ReadFile(destination)
	if err != nil {
		t.Fatal(err)
	}
	if string(body) != SkillText() {
		t.Fatal("installed skill differs from the embedded skill")
	}
}

func TestSkillExampleIsFormatOnlyWithoutMetricSteering(t *testing.T) {
	text := SkillText()
	_, example, ok := strings.Cut(text, "Example candidate file, illustrating the `onboarding/v1` shape only.")
	if !ok {
		t.Fatal("skill is missing its format-only candidate example")
	}
	example, _, ok = strings.Cut(example, "\n```\n")
	if !ok {
		t.Fatal("candidate example is not a closed code block")
	}
	for _, want := range []string{
		"shape only, not a recommendation",
		`"kind": "<metric-kind-from-catalog>"`,
	} {
		if !strings.Contains(example, want) {
			t.Errorf("candidate example is missing format-only marker: %s", want)
		}
	}
	if strings.Contains(example, `"kind": "contains"`) {
		t.Error("format-only candidate example still recommends the contains metric")
	}
}

func TestSkillPreservesExistingEvalGradingIntent(t *testing.T) {
	text := SkillText()
	for _, want := range []string{
		"Treat existing evals as the specification",
		"judge prompts, response mappings, and measurements",
		"every fact required by that row",
		"Never leave `expected` null when a selected metric requires it",
		"Reuse the repository's judge wording",
		"For every candidate metric, read its `eval_inputs` and `measure()` implementation",
		"against every proposed row, including missing, null, empty, or shared fields",
		"Before writing files, list every existing grading rule or measurement that cannot be represented",
		"tool match, no-tool-calls on refusals, tokens, and steps",
	} {
		if !strings.Contains(text, want) {
			t.Errorf("embedded skill is missing existing-eval grading guidance: %s", want)
		}
	}
}

func TestSkillChecksLatestCompatibleToolchain(t *testing.T) {
	text := SkillText()
	for _, want := range []string{
		"Always check the unified CLI, runner, and `harness-evals` versions before metric discovery, even when they are already installed",
		"gh release view --repo harness/cli",
		"uv pip install --dry-run --upgrade-package 'ai-evals-runner' --upgrade-package 'harness-evals'",
		"'ai-evals-runner' 'harness-evals'",
		"latest compatible",
		"Ask before upgrading an existing installation",
		"Do not install a second SDK",
		"newer SDK release is excluded by the runner's dependency constraint",
		"importlib.metadata.version",
	} {
		if !strings.Contains(text, want) {
			t.Errorf("embedded skill is missing latest-compatible version guidance: %s", want)
		}
	}
	if strings.Contains(text, "ai-evals-runner==0.7.18") {
		t.Error("embedded skill still uses a static runner pin instead of checking latest compatible releases")
	}
}

func TestSkillDocumentsExplicitApplicationEnvironmentOnly(t *testing.T) {
	text := SkillText()
	for _, want := range []string{
		"If the user approves archive upload, use the prompt header's `harness auth login` command",
		"Repeat `--env NAME` for each approved application variable.",
		"Harness credentials and unselected application variables are not exposed to the target run.",
	} {
		if !strings.Contains(text, want) {
			t.Errorf("embedded skill is missing credential-boundary guidance: %s", want)
		}
	}
	if strings.Contains(text, "A PAT or SAT is passed to the runner") {
		t.Error("embedded skill still instructs the agent to forward Harness credentials")
	}
}

func TestSkillSeparatesLocalGatewayAndHostedJudgeConfig(t *testing.T) {
	text := SkillText()
	for _, want := range []string{
		"Local runs do not resolve Harness connectors",
		"`llm_config`: `{\"connector_ref\": \"account.harnessLlm\", \"model\": \"openai/gpt-4o-mini\"}`",
		"`config.metadata.base_url`",
		"--env LLM_GATEWAY_API_KEY",
		"Do not try to pass `HARNESS_BASE_URL` or `HARNESS_TOKEN`",
	} {
		if !strings.Contains(text, want) {
			t.Errorf("embedded skill is missing LLM judge onboarding guidance: %s", want)
		}
	}
}

func TestSkillDocumentsPrivateRunnerRegistry(t *testing.T) {
	text := SkillText()
	for _, want := range []string{
		"not published to public PyPI",
		"`harness-pip-internal`",
		"https://harness0.harness.io/pkg/l7B_kbSEQD2wjrM7PShm5w/harness-pip-internal/python/simple/",
		"--extra-index-url 'https://harness0.harness.io/pkg/l7B_kbSEQD2wjrM7PShm5w/harness-pip-internal/python/simple/'",
		"'ai-evals-runner' 'harness-evals'",
		".netrc",
	} {
		if !strings.Contains(text, want) {
			t.Errorf("embedded skill is missing private-runner registry guidance: %s", want)
		}
	}
}

func TestSkillScopesUploadCredentialsWithoutShellEval(t *testing.T) {
	text := SkillText()
	if strings.Contains(text, "eval \"$(harness auth env") {
		t.Error("embedded skill still evaluates Harness CLI output in the user's shell")
	}
	for _, want := range []string{
		`HARNESS_TOKEN="$(harness auth fields token)"`,
		`HARNESS_ACCOUNT_ID="$(harness auth fields account)"`,
		`HARNESS_ORG_ID="$(harness auth fields org)"`,
		`HARNESS_PROJECT_ID="$(harness auth fields project)"`,
		`HARNESS_BASE_URL="$(harness auth fields api_url)"`,
	} {
		if !strings.Contains(text, want) {
			t.Errorf("embedded skill is missing process-scoped upload credential: %s", want)
		}
	}
}

func TestSkillCommandsUseTheApprovedRootForEveryRunAndUpload(t *testing.T) {
	text := SkillText()
	if !strings.Contains(text, "Selected root: `<repository>/.harness/evals`.") {
		t.Error("stage approval does not show the selected .harness/evals root")
	}
	if !strings.Contains(text, "--repo \"<repository>\"") {
		t.Error("stage command no longer scopes staging to the selected repository")
	}
	commands := 0
	for _, line := range strings.Split(text, "\n") {
		if strings.Contains(line, "ai-evals onboard-stage --confirm") {
			if !strings.Contains(line, "--repo \"<repository>\"") {
				t.Errorf("stage command does not use the selected repository: %s", line)
			}
			if !strings.Contains(line, "--file <path>") {
				t.Errorf("stage command does not pass the confirmed candidate file: %s", line)
			}
		}
		if !strings.Contains(line, "ai-evals onboard-run") && !strings.Contains(line, "ai-evals onboard-upload") {
			continue
		}
		commands++
		if !strings.Contains(line, "--root") || !strings.Contains(line, "<repository>/.harness/evals") {
			t.Errorf("run/upload command does not use the approved root: %s", line)
		}
	}
	if commands == 0 {
		t.Fatal("skill contains no run or upload command examples")
	}
}

func TestPlaceSkillSelectsOneDetectedAgentDirectory(t *testing.T) {
	repo := t.TempDir()
	if err := os.MkdirAll(filepath.Join(repo, ".cursor"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Join(repo, ".claude"), 0o755); err != nil {
		t.Fatal(err)
	}
	path, err := PlaceSkill(repo, "", nil)
	if err != nil {
		t.Fatalf("PlaceSkill() error = %v", err)
	}
	want := filepath.Join(repo, ".cursor", "skills", "aievals", "SKILL.md")
	if path != want {
		t.Fatalf("PlaceSkill() path = %q, want %q", path, want)
	}
	if _, err := os.Stat(filepath.Join(repo, ".claude", "skills", "aievals", "SKILL.md")); !os.IsNotExist(err) {
		t.Fatalf("PlaceSkill() wrote more than one detected destination: %v", err)
	}
}

func TestPlaceSkillPrintsWhenNoAgentDirectoryExists(t *testing.T) {
	repo := t.TempDir()
	var stdout bytes.Buffer
	path, err := PlaceSkill(repo, "", &stdout)
	if err != nil {
		t.Fatalf("PlaceSkill() error = %v", err)
	}
	if path != "" || stdout.String() != SkillText() {
		t.Fatalf("PlaceSkill() = (%q, %q), want stdout-only skill", path, stdout.String())
	}
	entries, err := os.ReadDir(repo)
	if err != nil {
		t.Fatal(err)
	}
	if len(entries) != 0 {
		t.Fatalf("stdout fallback created files: %v", entries)
	}
}

func TestPlaceSkillRefusesCustomizedExplicitFile(t *testing.T) {
	path := filepath.Join(t.TempDir(), "SKILL.md")
	const custom = "locally customized skill"
	if err := os.WriteFile(path, []byte(custom), 0o600); err != nil {
		t.Fatal(err)
	}
	gotPath, err := PlaceSkill("", path, nil)
	if gotPath != "" || err == nil || !strings.Contains(err.Error(), "refusing to overwrite") {
		t.Fatalf("PlaceSkill() = (%q, %v), want a clear no-overwrite error", gotPath, err)
	}
	got, err := os.ReadFile(path)
	if err != nil || string(got) != custom {
		t.Fatalf("PlaceSkill() changed customized content: got %q err=%v", got, err)
	}
}

func TestPlaceSkillSkipsSymlinkedDetectedDirectory(t *testing.T) {
	for _, rel := range []string{".cursor", ".cursor/skills", ".cursor/skills/aievals"} {
		t.Run(rel, func(t *testing.T) {
			repo := t.TempDir()
			outside := t.TempDir()
			link := filepath.Join(repo, filepath.FromSlash(rel))
			if err := os.MkdirAll(filepath.Dir(link), 0o755); err != nil {
				t.Fatal(err)
			}
			if err := os.Symlink(outside, link); err != nil {
				t.Skipf("symlink creation unavailable: %v", err)
			}
			var stdout bytes.Buffer
			path, err := PlaceSkill(repo, "", &stdout)
			if err != nil || path != "" || stdout.String() != SkillText() {
				t.Fatalf("symlinked destination did not fall back to stdout: path=%q err=%v", path, err)
			}
			if entries, err := os.ReadDir(outside); err != nil || len(entries) != 0 {
				t.Fatalf("symlink target was changed: %v (%v)", entries, err)
			}
		})
	}
}

func TestWriteSkillInstallsReadableGuidance(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("POSIX permission bits are not preserved on Windows")
	}
	path, err := writeSkill(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	info, err := os.Stat(path)
	if err != nil {
		t.Fatal(err)
	}
	if got := info.Mode().Perm(); got != 0o644 {
		t.Fatalf("installed skill permissions = %o, want 644", got)
	}
	data, err := os.ReadFile(path)
	if err != nil || string(data) != SkillText() {
		t.Fatalf("installed skill differs from embedded guidance: %v", err)
	}
}

func TestWriteSkillAtomicPreservesExistingContent(t *testing.T) {
	for _, tc := range []struct {
		name        string
		content     []byte
		wantErrText string
	}{
		{name: "different", content: []byte("customized skill"), wantErrText: "different content"},
		{name: "identical", content: []byte(SkillText())},
	} {
		t.Run(tc.name, func(t *testing.T) {
			path := filepath.Join(t.TempDir(), "SKILL.md")
			if err := os.WriteFile(path, tc.content, 0o600); err != nil {
				t.Fatal(err)
			}
			if err := writeSkillAtomic(path, []byte(SkillText())); tc.wantErrText == "" {
				if err != nil {
					t.Fatalf("identical existing skill should be a no-op: %v", err)
				}
			} else if err == nil || !strings.Contains(err.Error(), tc.wantErrText) || !strings.Contains(err.Error(), "refusing to overwrite") {
				t.Fatalf("different existing skill error = %v, want a clear no-overwrite error", err)
			}
			got, err := os.ReadFile(path)
			if err != nil || string(got) != string(tc.content) {
				t.Fatalf("existing content changed: got %q, err=%v", got, err)
			}
			if tc.name == "identical" && runtime.GOOS != "windows" {
				info, err := os.Stat(path)
				if err != nil || info.Mode().Perm() != 0o600 {
					t.Fatalf("identical no-op changed existing permissions: info=%v err=%v", info, err)
				}
			}
		})
	}
}

func TestWriteSkillAtomicFallsBackWhenHardLinksAreUnsupported(t *testing.T) {
	path := filepath.Join(t.TempDir(), "SKILL.md")
	payload := []byte("published through exclusive create")
	linkCalls := 0
	err := writeSkillAtomicWithLink(path, payload, func(_, _ string) error {
		linkCalls++
		return fmt.Errorf("link: %w", errors.ErrUnsupported)
	})
	if err != nil {
		t.Fatalf("unsupported hard link should use exclusive create: %v", err)
	}
	if linkCalls != 1 {
		t.Fatalf("hard link called %d times, want one unsupported result", linkCalls)
	}
	got, err := os.ReadFile(path)
	if err != nil || !bytes.Equal(got, payload) {
		t.Fatalf("fallback contents = %q, err=%v", got, err)
	}
	if runtime.GOOS != "windows" {
		info, err := os.Stat(path)
		if err != nil || info.Mode().Perm() != 0o644 {
			t.Fatalf("fallback permissions = %v, err=%v; want 644", info, err)
		}
	}
}

func TestWriteSkillAtomicDoesNotFallbackForPermissionErrors(t *testing.T) {
	path := filepath.Join(t.TempDir(), "SKILL.md")
	linkCalls := 0
	wantErr := fmt.Errorf("link: %w", os.ErrPermission)
	err := writeSkillAtomicWithLink(path, []byte("skill"), func(_, _ string) error {
		linkCalls++
		return wantErr
	})
	if !errors.Is(err, os.ErrPermission) || linkCalls != 1 {
		t.Fatalf("writeSkillAtomicWithLink() = %v after %d link calls; want permission error without fallback", err, linkCalls)
	}
	if _, err := os.Lstat(path); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("permission failure created a destination: %v", err)
	}
}

func TestWriteSkillAtomicUnsupportedFallbackPreservesConcurrentFiles(t *testing.T) {
	for _, tc := range []struct {
		name        string
		content     []byte
		wantErrText string
	}{
		{name: "identical", content: []byte(SkillText())},
		{name: "customized", content: []byte("customized skill"), wantErrText: "different content"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			path := filepath.Join(t.TempDir(), "SKILL.md")
			var originalMode os.FileMode
			err := writeSkillAtomicWithLink(path, []byte(SkillText()), func(_, destination string) error {
				if err := os.WriteFile(destination, tc.content, 0o600); err != nil {
					return err
				}
				info, err := os.Stat(destination)
				if err != nil {
					return err
				}
				originalMode = info.Mode().Perm()
				return fmt.Errorf("link: %w", errors.ErrUnsupported)
			})
			if tc.wantErrText == "" {
				if err != nil {
					t.Fatalf("identical concurrent file should be a no-op: %v", err)
				}
			} else if err == nil || !strings.Contains(err.Error(), tc.wantErrText) || !strings.Contains(err.Error(), "refusing to overwrite") {
				t.Fatalf("customized concurrent file error = %v, want a no-overwrite error", err)
			}
			got, err := os.ReadFile(path)
			if err != nil || !bytes.Equal(got, tc.content) {
				t.Fatalf("concurrent file changed: got %q, err=%v", got, err)
			}
			if runtime.GOOS != "windows" {
				info, err := os.Stat(path)
				if err != nil || info.Mode().Perm() != originalMode {
					t.Fatalf("concurrent file mode changed: info=%v err=%v", info, err)
				}
			}
		})
	}
}

func TestWriteSkillAtomicUnsupportedFallbackPreservesSymlink(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("symlink creation may require elevated permissions on Windows")
	}
	dir := t.TempDir()
	path := filepath.Join(dir, "SKILL.md")
	target := filepath.Join(dir, "customized.md")
	if err := os.WriteFile(target, []byte("customized target"), 0o600); err != nil {
		t.Fatal(err)
	}
	err := writeSkillAtomicWithLink(path, []byte(SkillText()), func(_, destination string) error {
		if err := os.Symlink(target, destination); err != nil {
			return err
		}
		return errors.ErrUnsupported
	})
	if err == nil || !strings.Contains(err.Error(), "symlink") || !strings.Contains(err.Error(), "refusing to overwrite") {
		t.Fatalf("symlink fallback error = %v, want a no-overwrite error", err)
	}
	info, err := os.Lstat(path)
	if err != nil || info.Mode()&os.ModeSymlink == 0 {
		t.Fatalf("destination symlink was replaced: info=%v err=%v", info, err)
	}
	got, err := os.ReadFile(target)
	if err != nil || string(got) != "customized target" {
		t.Fatalf("symlink target changed: got %q err=%v", got, err)
	}
}

func TestWriteSkillAtomicUnsupportedFallbackDoesNotReplaceConcurrentPublisher(t *testing.T) {
	path := filepath.Join(t.TempDir(), "SKILL.md")
	payloads := [][]byte{[]byte("first complete fallback"), []byte("second complete fallback")}
	start := make(chan struct{})
	results := make(chan error, len(payloads))
	for _, payload := range payloads {
		payload := payload
		go func() {
			<-start
			results <- writeSkillAtomicWithLink(path, payload, func(_, _ string) error {
				return errors.ErrUnsupported
			})
		}()
	}
	close(start)
	var successes, failures int
	for range payloads {
		if err := <-results; err == nil {
			successes++
		} else {
			if !strings.Contains(err.Error(), "refusing to overwrite") {
				t.Fatalf("concurrent fallback publisher error = %v, want a no-overwrite error", err)
			}
			failures++
		}
	}
	if successes != 1 || failures != 1 {
		t.Fatalf("concurrent fallback results: successes=%d failures=%d, want one each", successes, failures)
	}
	got, err := os.ReadFile(path)
	if err != nil || (string(got) != string(payloads[0]) && string(got) != string(payloads[1])) {
		t.Fatalf("fallback destination is not one complete version: got %q err=%v", got, err)
	}
}

type faultingExclusiveSkillFile struct {
	*os.File
	writeErr, chmodErr, closeErr error
	shortWrite                   bool
	afterClose                   func() error
}

func (file *faultingExclusiveSkillFile) Write(data []byte) (int, error) {
	if file.writeErr != nil || file.shortWrite {
		n, err := file.File.Write(data[:1])
		if err != nil {
			return n, err
		}
		return n, file.writeErr
	}
	return file.File.Write(data)
}

func (file *faultingExclusiveSkillFile) Chmod(mode os.FileMode) error {
	if file.chmodErr != nil {
		return file.chmodErr
	}
	return file.File.Chmod(mode)
}

func (file *faultingExclusiveSkillFile) Close() error {
	if err := file.File.Close(); err != nil {
		return err
	}
	if file.afterClose != nil {
		if err := file.afterClose(); err != nil {
			return err
		}
	}
	return file.closeErr
}

func TestCreateSkillExclusiveReportsRecoveryForEveryWritePhase(t *testing.T) {
	fault := errors.New("injected skill I/O failure")
	for _, tc := range []struct {
		name string
		file faultingExclusiveSkillFile
		want error
	}{
		{name: "write", file: faultingExclusiveSkillFile{writeErr: fault}, want: fault},
		{name: "short write", file: faultingExclusiveSkillFile{shortWrite: true}, want: io.ErrShortWrite},
		{name: "chmod", file: faultingExclusiveSkillFile{chmodErr: fault}, want: fault},
		{name: "close", file: faultingExclusiveSkillFile{closeErr: fault}, want: fault},
	} {
		t.Run(tc.name, func(t *testing.T) {
			path := filepath.Join(t.TempDir(), "SKILL.md")
			created, err := createSkillExclusiveWithOpen(path, []byte("skill"), func(path string, flags int, mode os.FileMode) (exclusiveSkillFile, error) {
				file, err := os.OpenFile(path, flags, mode)
				if err != nil {
					return nil, err
				}
				tc.file.File = file
				return &tc.file, nil
			})
			if !created || !errors.Is(err, tc.want) {
				t.Fatalf("created=%v err=%v, want original phase error %v", created, err, tc.want)
			}
			for _, guidance := range []string{path, "may be incomplete", "inspect and back it up", "retrying"} {
				if !strings.Contains(err.Error(), guidance) {
					t.Errorf("error %q lacks recovery guidance %q", err, guidance)
				}
			}
			if _, err := os.Stat(path); err != nil {
				t.Fatalf("failed publication removed destination: %v", err)
			}
			if _, err := tc.file.File.Stat(); !errors.Is(err, os.ErrClosed) {
				t.Fatalf("failed publication left file open: %v", err)
			}
		})
	}
}

func TestCreateSkillExclusiveCloseFailurePreservesConcurrentReplacement(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "SKILL.md")
	replacement := filepath.Join(dir, "replacement.md")
	if err := os.WriteFile(replacement, []byte("concurrent customized skill"), 0o600); err != nil {
		t.Fatal(err)
	}
	fault := errors.New("injected close failure")
	created, err := createSkillExclusiveWithOpen(path, []byte("original skill"), func(path string, flags int, mode os.FileMode) (exclusiveSkillFile, error) {
		file, err := os.OpenFile(path, flags, mode)
		if err != nil {
			return nil, err
		}
		return &faultingExclusiveSkillFile{File: file, closeErr: fault, afterClose: func() error {
			return os.Rename(replacement, path)
		}}, nil
	})
	if !created || !errors.Is(err, fault) {
		t.Fatalf("created=%v err=%v, want original close failure", created, err)
	}
	got, err := os.ReadFile(path)
	if err != nil || string(got) != "concurrent customized skill" {
		t.Fatalf("concurrent replacement was removed or modified: contents=%q err=%v", got, err)
	}
}

func TestWriteSkillAtomicDoesNotReplaceSymlinks(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("symlink creation may require elevated permissions on Windows")
	}
	for _, dangling := range []bool{false, true} {
		name := "target"
		if dangling {
			name = "dangling"
		}
		t.Run(name, func(t *testing.T) {
			dir := t.TempDir()
			path := filepath.Join(dir, "SKILL.md")
			target := filepath.Join(dir, "customized.md")
			if !dangling {
				if err := os.WriteFile(target, []byte("customized target"), 0o600); err != nil {
					t.Fatal(err)
				}
			}
			if err := os.Symlink(target, path); err != nil {
				t.Skipf("symlink creation unavailable: %v", err)
			}
			err := writeSkillAtomic(path, []byte(SkillText()))
			if err == nil || !strings.Contains(err.Error(), "symlink") || !strings.Contains(err.Error(), "refusing to overwrite") {
				t.Fatalf("symlink destination error = %v, want a clear no-overwrite error", err)
			}
			info, err := os.Lstat(path)
			if err != nil || info.Mode()&os.ModeSymlink == 0 {
				t.Fatalf("destination symlink was replaced: info=%v err=%v", info, err)
			}
			if !dangling {
				got, err := os.ReadFile(target)
				if err != nil || string(got) != "customized target" {
					t.Fatalf("symlink target changed: got %q err=%v", got, err)
				}
			}
		})
	}
}

func TestWriteSkillAtomicDoesNotReplaceConcurrentPublisher(t *testing.T) {
	path := filepath.Join(t.TempDir(), "SKILL.md")
	payloads := [][]byte{[]byte("first complete version"), []byte("second complete version")}
	start := make(chan struct{})
	results := make(chan error, len(payloads))
	for _, payload := range payloads {
		payload := payload
		go func() {
			<-start
			results <- writeSkillAtomic(path, payload)
		}()
	}
	close(start)
	var successes, failures int
	for range payloads {
		if err := <-results; err == nil {
			successes++
		} else {
			if !strings.Contains(err.Error(), "refusing to overwrite") {
				t.Fatalf("concurrent publisher error = %v, want a no-overwrite error", err)
			}
			failures++
		}
	}
	if successes != 1 || failures != 1 {
		t.Fatalf("concurrent publish results: successes=%d failures=%d, want one each", successes, failures)
	}
	got, err := os.ReadFile(path)
	if err != nil || (string(got) != string(payloads[0]) && string(got) != string(payloads[1])) {
		t.Fatalf("destination is not one complete published version: got %q err=%v", got, err)
	}
}

func TestWriteSkillTreatsOnlyExactSkillFileNameAsFile(t *testing.T) {
	repo := t.TempDir()
	dir := filepath.Join(repo, "team-SKILL.md")
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	path, err := writeSkill(dir)
	if err != nil {
		t.Fatalf("writeSkill() error = %v", err)
	}
	if path != filepath.Join(dir, "SKILL.md") {
		t.Fatalf("writeSkill() path = %q", path)
	}
}

func TestFormatSkillModuleSanitizesLabelsAndPreservesGeneratorInputs(t *testing.T) {
	skillPath := "skill\tpath\\with'quote\n"
	module := FormatSkillModule("source\nlabel", "body", skillPath)
	const marker = "// Do not edit by hand. Regenerate with: "
	_, command, ok := strings.Cut(module, marker)
	line, _, _ := strings.Cut(command, "\n")
	if !ok || !strings.Contains(line, "-source-label 'source label'") || strings.ContainsAny(line, "\t\r") {
		t.Fatalf("regeneration command was split or contains raw control characters: %q", line)
	}
	bash, err := exec.LookPath("bash")
	if err != nil {
		t.Skip("bash is unavailable to check the regeneration command's arguments")
	}
	// Stub Go to inspect the argument that the one-line command actually passes.
	line = strings.Replace(line, "<this-file>", "output.ts", 1)
	got, err := exec.Command(bash, "--noprofile", "--norc", "-c", `go() { printf '%s' "$4"; }; `+line).Output()
	if err != nil || string(got) != skillPath {
		t.Fatalf("regeneration -skill argument = %q (%v), want %q", got, err, skillPath)
	}
}
