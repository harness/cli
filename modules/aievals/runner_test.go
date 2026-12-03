// Copyright © 2026 Harness Inc.
// SPDX-License-Identifier: Apache-2.0

package aievals

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/harness/cli/v3/pkg/cmdctx"
	"go.yaml.in/yaml/v3"
)

func TestVerifyRunnerRefreshesStaleHandshakeAfterSuccessfulProbes(t *testing.T) {
	home := t.TempDir()
	if err := os.MkdirAll(filepath.Dir(pythonBin(home)), 0o755); err != nil {
		t.Fatal(err)
	}
	for _, path := range []string{pythonBin(home), bin(home, "ai-evals")} {
		if err := os.WriteFile(path, nil, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	stale := handshake{Package: RunnerPackage, Version: "0.7.12", Schema: SchemaVersion, Command: OnboardCommand}
	data, err := json.Marshal(stale)
	if err != nil {
		t.Fatal(err)
	}
	data = append(data, '\n')
	if err := writeAtomic(handshakePath(home), data); err != nil {
		t.Fatal(err)
	}
	var calls []string
	_, err = VerifyRunner(home, func(name string, args []string, env []string, dir string) (CommandResult, error) {
		switch {
		case slices.Equal(args, []string{"-I", "-c", runnerVersionProbe}):
			calls = append(calls, "version")
			return CommandResult{Stdout: RunnerVersion + "\n"}, nil
		case slices.Equal(args, []string{OnboardCommand, "--help"}):
			calls = append(calls, "help")
			return CommandResult{}, nil
		case isCapabilityProbeArgs(args):
			calls = append(calls, "capability")
			return CommandResult{Stdout: runnerCapabilityProbeSuccess}, nil
		default:
			t.Fatalf("unexpected runner invocation: %s %v", name, args)
			return CommandResult{}, nil
		}
	})
	if err != nil {
		t.Fatalf("VerifyRunner() error = %v, want stale record refresh", err)
	}
	if !slices.Equal(calls, []string{"version", "help", "capability"}) {
		t.Fatalf("probe order = %v, want version, help, capability", calls)
	}
	recorded, err := readHandshake(home)
	if err != nil || recorded != wantedHandshake() {
		t.Fatalf("refreshed handshake = %+v, %v; want %+v", recorded, err, wantedHandshake())
	}
}

func TestVerifyRunnerReportsHandshakeReadFailures(t *testing.T) {
	for _, kind := range []string{"malformed JSON", "wrong field type", "unreadable directory"} {
		t.Run(kind, func(t *testing.T) {
			home := t.TempDir()
			if err := os.MkdirAll(filepath.Dir(pythonBin(home)), 0o755); err != nil {
				t.Fatal(err)
			}
			for _, path := range []string{pythonBin(home), bin(home, "ai-evals")} {
				if err := os.WriteFile(path, nil, 0o755); err != nil {
					t.Fatal(err)
				}
			}
			path := handshakePath(home)
			data := []byte(`{"version":`)
			if kind == "wrong field type" {
				data = []byte(`{"version":[]}`)
			}
			if kind == "unreadable directory" {
				if err := os.Mkdir(path, 0o755); err != nil {
					t.Fatal(err)
				}
			} else if err := os.WriteFile(path, data, 0o600); err != nil {
				t.Fatal(err)
			}
			_, err := VerifyRunner(home, func(string, []string, []string, string) (CommandResult, error) {
				t.Fatal("verification proceeded after an unreadable handshake")
				return CommandResult{}, nil
			})
			if err == nil || !strings.Contains(err.Error(), path) || !strings.Contains(err.Error(), "repair or remove") || strings.Contains(err.Error(), "is not installed") {
				t.Fatalf("VerifyRunner() error = %v, want handshake repair diagnostic", err)
			}
			var syntax *json.SyntaxError
			var fieldType *json.UnmarshalTypeError
			var readFailure *os.PathError
			if (kind == "malformed JSON" && !errors.As(err, &syntax)) ||
				(kind == "wrong field type" && !errors.As(err, &fieldType)) ||
				(kind == "unreadable directory" && !errors.As(err, &readFailure)) {
				t.Fatalf("handshake error lost its underlying cause for %s", kind)
			}
		})
	}
}

func TestRunnerHandshakeReadErrorKeepsPrivateCauseOutOfMessage(t *testing.T) {
	cause := errors.New("synthetic-private-handshake-detail")
	err := &runnerHandshakeReadError{path: filepath.Join(t.TempDir(), "handshake.json"), cause: cause}
	if strings.Contains(err.Error(), cause.Error()) || !errors.Is(err, cause) {
		t.Fatal("handshake diagnostic exposed its private cause or lost its error chain")
	}
}

func TestVerifyRunnerRejectsInstalledMismatchWithMatchingHandshake(t *testing.T) {
	for _, recorded := range []bool{true, false} {
		name := "without handshake"
		if recorded {
			name = "with matching handshake"
		}
		t.Run(name, func(t *testing.T) {
			home := t.TempDir()
			if err := os.MkdirAll(filepath.Dir(pythonBin(home)), 0o755); err != nil {
				t.Fatal(err)
			}
			for _, path := range []string{pythonBin(home), bin(home, "ai-evals")} {
				if err := os.WriteFile(path, nil, 0o755); err != nil {
					t.Fatal(err)
				}
			}
			if recorded {
				if err := writeHandshake(home); err != nil {
					t.Fatal(err)
				}
			}
			const wrongVersion = "999.0.0"
			_, err := VerifyRunner(home, func(executable string, args []string, _ []string, _ string) (CommandResult, error) {
				if executable != pythonBin(home) || !slices.Equal(args, []string{"-I", "-c", runnerVersionProbe}) {
					t.Fatal("runner invoked despite installed package mismatch or with an unexpected probe")
				}
				return CommandResult{Stdout: wrongVersion + "\n"}, nil
			})
			if err == nil || !strings.Contains(err.Error(), wrongVersion) {
				t.Fatalf("VerifyRunner() error = %v, want installed version rejection", err)
			}
			if !recorded {
				if _, err := readHandshake(home); !os.IsNotExist(err) {
					t.Fatalf("invalid install should not be recorded; read error = %v", err)
				}
			}
		})
	}
}

func TestVerifyRunnerRecordsMissingHandshakeAfterAllProbes(t *testing.T) {
	home := t.TempDir()
	if err := os.MkdirAll(filepath.Dir(pythonBin(home)), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(pythonBin(home), []byte("python"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(bin(home, "ai-evals"), []byte("runner"), 0o755); err != nil {
		t.Fatal(err)
	}
	var calls []string
	if _, err := VerifyRunner(home, func(name string, args []string, env []string, dir string) (CommandResult, error) {
		switch {
		case slices.Equal(args, []string{"-I", "-c", runnerVersionProbe}):
			calls = append(calls, "version")
			return CommandResult{Stdout: RunnerVersion + "\n"}, nil
		case slices.Equal(args, []string{OnboardCommand, "--help"}):
			calls = append(calls, "help")
			return CommandResult{Code: 0}, nil
		case isCapabilityProbeArgs(args):
			calls = append(calls, "capability")
			return CommandResult{Stdout: runnerCapabilityProbeSuccess + "\n"}, nil
		default:
			t.Fatalf("unexpected runner invocation: %s %v", name, args)
			return CommandResult{}, nil
		}
	}); err != nil {
		t.Fatalf("VerifyRunner() error = %v", err)
	}
	if !slices.Equal(calls, []string{"version", "help", "capability"}) {
		t.Fatalf("probe order = %v, want version, help, and actual capability", calls)
	}
	if _, err := readHandshake(home); err != nil {
		t.Fatalf("VerifyRunner() did not record handshake: %v", err)
	}
}

func TestVerifyRunnerRejectsCapabilityFailureWithoutHandshake(t *testing.T) {
	home := t.TempDir()
	if err := os.MkdirAll(filepath.Dir(pythonBin(home)), 0o755); err != nil {
		t.Fatal(err)
	}
	for _, path := range []string{pythonBin(home), bin(home, "ai-evals")} {
		if err := os.WriteFile(path, nil, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	calls := make([]string, 0, 3)
	_, err := VerifyRunner(home, func(name string, args []string, _ []string, _ string) (CommandResult, error) {
		switch {
		case slices.Equal(args, []string{"-I", "-c", runnerVersionProbe}):
			calls = append(calls, "version")
			return CommandResult{Stdout: RunnerVersion + "\n"}, nil
		case slices.Equal(args, []string{OnboardCommand, "--help"}):
			calls = append(calls, "help")
			return CommandResult{Code: 0}, nil
		case isCapabilityProbeArgs(args):
			calls = append(calls, "capability")
			return CommandResult{Code: 1, Stderr: "unsupported v1 feature"}, nil
		default:
			t.Fatalf("unexpected runner invocation: %s %v", name, args)
			return CommandResult{}, nil
		}
	})
	if err == nil || !strings.Contains(err.Error(), "does not support onboarding/v1") {
		t.Fatalf("VerifyRunner() error = %v, want v1 capability remediation", err)
	}
	if !slices.Equal(calls, []string{"version", "help", "capability"}) {
		t.Fatalf("probe order = %v, want version, help, then failing capability", calls)
	}
	if _, err := readHandshake(home); !os.IsNotExist(err) {
		t.Fatalf("unsupported runner was recorded; handshake read error = %v", err)
	}
}

func TestVerifyRunnerRejectsStaleHandshakeWhenInstalledPinIsWrong(t *testing.T) {
	home := t.TempDir()
	if err := os.MkdirAll(filepath.Dir(pythonBin(home)), 0o755); err != nil {
		t.Fatal(err)
	}
	for _, path := range []string{pythonBin(home), bin(home, "ai-evals")} {
		if err := os.WriteFile(path, nil, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	stale := []byte(`{"package":"ai-evals-runner","version":"0.7.12","schema":"onboarding/v1","command":"onboard-run"}`)
	if err := writeAtomic(handshakePath(home), stale); err != nil {
		t.Fatal(err)
	}
	const installedVersion = "0.7.12"
	_, err := VerifyRunner(home, func(_ string, args []string, _ []string, _ string) (CommandResult, error) {
		if !slices.Equal(args, []string{"-I", "-c", runnerVersionProbe}) {
			t.Fatalf("runner proceeded past wrong installed version: %v", args)
		}
		return CommandResult{Stdout: installedVersion + "\n"}, nil
	})
	if err == nil || !strings.Contains(err.Error(), installedVersion) {
		t.Fatalf("VerifyRunner() error = %v, want installed pin rejection", err)
	}
	got, readErr := os.ReadFile(handshakePath(home))
	if readErr != nil || !bytes.Equal(got, stale) {
		t.Fatalf("failed verification changed stale handshake: read error = %v", readErr)
	}
}

func TestVerifyRunnerLeavesStaleHandshakeUntouchedWhenCapabilityFails(t *testing.T) {
	home := t.TempDir()
	if err := os.MkdirAll(filepath.Dir(pythonBin(home)), 0o755); err != nil {
		t.Fatal(err)
	}
	for _, path := range []string{pythonBin(home), bin(home, "ai-evals")} {
		if err := os.WriteFile(path, nil, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	stale := []byte(`{"package":"ai-evals-runner","version":"0.7.12","schema":"onboarding/v1","command":"onboard-run"}`)
	if err := writeAtomic(handshakePath(home), stale); err != nil {
		t.Fatal(err)
	}
	_, err := VerifyRunner(home, func(_ string, args []string, _ []string, _ string) (CommandResult, error) {
		switch {
		case slices.Equal(args, []string{"-I", "-c", runnerVersionProbe}):
			return CommandResult{Stdout: RunnerVersion}, nil
		case slices.Equal(args, []string{OnboardCommand, "--help"}):
			return CommandResult{}, nil
		case isCapabilityProbeArgs(args):
			return CommandResult{Code: 1}, nil
		default:
			t.Fatalf("unexpected runner invocation: %v", args)
			return CommandResult{}, nil
		}
	})
	if err == nil || !strings.Contains(err.Error(), "does not support onboarding/v1") {
		t.Fatalf("VerifyRunner() error = %v, want capability failure", err)
	}
	got, readErr := os.ReadFile(handshakePath(home))
	if readErr != nil || !bytes.Equal(got, stale) {
		t.Fatalf("failed capability probe changed stale handshake: read error = %v", readErr)
	}
}

func TestVerifyRunnerDoesNotRefreshStaleHandshakeWhenPersistenceIsDisabled(t *testing.T) {
	home := t.TempDir()
	if err := os.MkdirAll(filepath.Dir(pythonBin(home)), 0o755); err != nil {
		t.Fatal(err)
	}
	for _, path := range []string{pythonBin(home), bin(home, "ai-evals")} {
		if err := os.WriteFile(path, nil, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	stale := []byte(`{"package":"ai-evals-runner","version":"0.7.12","schema":"onboarding/v1","command":"onboard-run"}`)
	if err := writeAtomic(handshakePath(home), stale); err != nil {
		t.Fatal(err)
	}
	run := func(_ string, args []string, _ []string, _ string) (CommandResult, error) {
		switch {
		case slices.Equal(args, []string{"-I", "-c", runnerVersionProbe}):
			return CommandResult{Stdout: RunnerVersion}, nil
		case slices.Equal(args, []string{OnboardCommand, "--help"}):
			return CommandResult{}, nil
		case isCapabilityProbeArgs(args):
			return CommandResult{Stdout: runnerCapabilityProbeSuccess}, nil
		default:
			t.Fatalf("unexpected runner invocation: %v", args)
			return CommandResult{}, nil
		}
	}
	if _, err := verifyRunner(home, run, false); err != nil {
		t.Fatalf("non-persisting verification rejected correct installed pin: %v", err)
	}
	got, readErr := os.ReadFile(handshakePath(home))
	if readErr != nil || !bytes.Equal(got, stale) {
		t.Fatalf("non-persisting verification changed stale handshake: read error = %v", readErr)
	}
}

func TestEnsureRunnerInstallRejectsCapabilityFailureWithoutHandshake(t *testing.T) {
	home := t.TempDir()
	look := func(name string) (string, error) {
		if name == "uv" {
			return "uv", nil
		}
		return "", fmt.Errorf("not found")
	}
	calls := make([]string, 0, 5)
	run := func(name string, args []string, _ []string, _ string) (CommandResult, error) {
		switch {
		case name == "uv" && slices.Equal(args, []string{"venv", home}):
			if err := os.MkdirAll(filepath.Dir(pythonBin(home)), 0o755); err != nil {
				return CommandResult{}, err
			}
			for _, path := range []string{pythonBin(home), bin(home, "ai-evals")} {
				if err := os.WriteFile(path, nil, 0o755); err != nil {
					return CommandResult{}, err
				}
			}
			calls = append(calls, "venv")
		case name == "uv" && len(args) >= 2 && slices.Equal(args[:2], []string{"pip", "install"}):
			calls = append(calls, "install")
		case slices.Equal(args, []string{"-I", "-c", runnerVersionProbe}):
			calls = append(calls, "version")
			return CommandResult{Stdout: RunnerVersion + "\n"}, nil
		case slices.Equal(args, []string{OnboardCommand, "--help"}):
			calls = append(calls, "help")
			return CommandResult{Code: 0}, nil
		case isCapabilityProbeArgs(args):
			calls = append(calls, "capability")
			return CommandResult{Code: 1, Stderr: "unsupported v1 feature"}, nil
		default:
			t.Fatalf("unexpected installer or runner invocation: %s %v", name, args)
			return CommandResult{}, nil
		}
		return CommandResult{Code: 0}, nil
	}
	_, err := EnsureRunner(home, look, run)
	if err == nil || !strings.Contains(err.Error(), "does not support onboarding/v1") {
		t.Fatalf("EnsureRunner() error = %v, want v1 capability remediation", err)
	}
	if !slices.Equal(calls, []string{"venv", "install", "version", "help", "capability"}) {
		t.Fatalf("install probe order = %v, want install then all compatibility probes", calls)
	}
	if _, err := readHandshake(home); !os.IsNotExist(err) {
		t.Fatalf("unsupported install was recorded; handshake read error = %v", err)
	}
}

func isCapabilityProbeArgs(args []string) bool {
	return slices.Equal(args, []string{"-I", "-c", runnerCapabilityProbe})
}

func TestRunnerEnvPassesOnlyOptedInApplicationVariables(t *testing.T) {
	for _, name := range []string{"HARNESS_API_KEY", "HARNESS_TOKEN", "AWS_SECRET_ACCESS_KEY", "GITHUB_TOKEN", "APP_SELECTED"} {
		t.Setenv(name, "fixture")
	}
	t.Setenv("PYTHON_DOTENV_DISABLED", "0")
	selected, err := selectedRunnerEnv([]string{"APP_SELECTED"})
	if err != nil {
		t.Fatal(err)
	}
	env := strings.Join(sanitizedRunnerEnv(selected), "\n")
	for _, name := range []string{"HARNESS_API_KEY", "HARNESS_TOKEN", "AWS_SECRET_ACCESS_KEY", "GITHUB_TOKEN"} {
		if strings.Contains(env, name+"=") {
			t.Fatalf("runner inherited %s", name)
		}
	}
	if !strings.Contains(env, "APP_SELECTED=fixture") || !strings.Contains(env, "PYTHON_DOTENV_DISABLED=1") {
		t.Fatal("runner needs the selected variable and the fixed dotenv policy")
	}
	for _, name := range []string{"HaRNeSS_TOKEN", "PYTHON_DOTENV_DISABLED", "LD_PRELOAD", "APP_SELECTED=fixture"} {
		if _, err := selectedRunnerEnv([]string{name}); err == nil {
			t.Fatal("accepted a reserved variable or assignment")
		}
	}
}

func TestRunAgentPassesOptedInEnvOnlyToExecution(t *testing.T) {
	home := t.TempDir()
	if err := os.MkdirAll(filepath.Dir(pythonBin(home)), 0o755); err != nil {
		t.Fatal(err)
	}
	for _, file := range []string{pythonBin(home), bin(home, "ai-evals")} {
		if err := os.WriteFile(file, nil, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	t.Setenv("TARGET_AUTH_TEST", "fixture")
	root := t.TempDir()
	called := false
	run := func(name string, args, env []string, dir string) (CommandResult, error) {
		if len(args) > 2 && args[2] == onboardBootstrap {
			called = true
			if name != pythonBin(home) || args[0] != "-I" || args[3] != OnboardCommand || dir != filepath.Dir(root) {
				t.Fatal("runner must launch the pinned interpreter in isolated mode")
			}
			if len(env) != 1 || env[0] != "TARGET_AUTH_TEST=fixture" {
				t.Fatal("execution did not receive exactly the selected variable")
			}
		} else if len(env) != 0 {
			t.Fatal("a runner probe received application credentials")
		}
		switch {
		case slices.Equal(args, []string{"-I", "-c", runnerVersionProbe}):
			return CommandResult{Stdout: RunnerVersion}, nil
		case slices.Equal(args, []string{"-I", "-c", runnerCapabilityProbe}):
			return CommandResult{Stdout: runnerCapabilityProbeSuccess}, nil
		default:
			return CommandResult{Code: 0}, nil
		}
	}
	if code, err := runAgent(context.Background(), home, root, "agent", "local", []string{"TARGET_AUTH_TEST"}, nil, nil, run); code != 0 || err != nil || !called {
		t.Fatalf("runAgent() = (%d, %v), execution called: %t", code, err, called)
	}
}

func TestRunAgentForwardsStdoutAndStderrSeparately(t *testing.T) {
	home := t.TempDir()
	if err := os.MkdirAll(filepath.Dir(pythonBin(home)), 0o755); err != nil {
		t.Fatal(err)
	}
	for _, file := range []string{pythonBin(home), bin(home, "ai-evals")} {
		if err := os.WriteFile(file, nil, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	root := t.TempDir()
	for _, tc := range []struct {
		name    string
		result  CommandResult
		wantErr string
	}{
		{name: "success JSON output", result: CommandResult{Stdout: "{\"status\":\"ok\"}\n", Stderr: "diagnostic\n"}},
		{name: "failure output", result: CommandResult{Code: 7, Stdout: "partial output\n", Stderr: "failure details\n"}, wantErr: "failure details"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var stdout, stderr bytes.Buffer
			run := func(name string, args []string, _ []string, _ string) (CommandResult, error) {
				switch {
				case slices.Equal(args, []string{"-I", "-c", runnerVersionProbe}):
					return CommandResult{Stdout: RunnerVersion}, nil
				case slices.Equal(args, []string{OnboardCommand, "--help"}):
					return CommandResult{}, nil
				case isCapabilityProbeArgs(args):
					return CommandResult{Stdout: runnerCapabilityProbeSuccess}, nil
				case len(args) > 2 && args[2] == onboardBootstrap:
					return tc.result, nil
				default:
					t.Fatalf("unexpected runner invocation: %s %v", name, args)
					return CommandResult{}, nil
				}
			}
			code, err := runAgent(context.Background(), home, root, "agent", "local", nil, &stdout, &stderr, run)
			if string(stdout.Bytes()) != tc.result.Stdout || string(stderr.Bytes()) != tc.result.Stderr {
				t.Fatalf("runAgent() streams = (%q, %q), want (%q, %q)", stdout.String(), stderr.String(), tc.result.Stdout, tc.result.Stderr)
			}
			if code != tc.result.Code {
				t.Fatalf("runAgent() code = %d, want %d", code, tc.result.Code)
			}
			if tc.wantErr == "" {
				if err != nil {
					t.Fatalf("runAgent() error = %v, want nil", err)
				}
			} else if err == nil || !strings.Contains(err.Error(), tc.wantErr) {
				t.Fatalf("runAgent() error = %v, want %q", err, tc.wantErr)
			}
		})
	}
}

func TestMetricCatalogUsesVerifiedRunnerWithoutWritingHandshake(t *testing.T) {
	home := t.TempDir()
	if err := os.MkdirAll(filepath.Dir(pythonBin(home)), 0o755); err != nil {
		t.Fatal(err)
	}
	for _, path := range []string{pythonBin(home), bin(home, "ai-evals")} {
		if err := os.WriteFile(path, nil, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	run := func(name string, args []string, _ []string, _ string) (CommandResult, error) {
		switch {
		case name == pythonBin(home) && slices.Equal(args, []string{"-I", "-c", runnerVersionProbe}):
			return CommandResult{Stdout: RunnerVersion + "\n"}, nil
		case name == bin(home, "ai-evals") && len(args) == 2 && args[0] == OnboardCommand && args[1] == "--help":
			return CommandResult{}, nil
		case name == pythonBin(home) && slices.Equal(args, []string{"-I", "-c", runnerCapabilityProbe}):
			return CommandResult{Stdout: runnerCapabilityProbeSuccess}, nil
		case name == pythonBin(home) && len(args) == 3 && args[0] == "-I" && args[2] == metricCatalogSnippet:
			return CommandResult{Stdout: `[{"kind":"contains","supported":true},{"kind":"custom","supported":false}]`}, nil
		default:
			t.Fatalf("unexpected runner invocation: %s", name)
			return CommandResult{}, nil
		}
	}
	metrics, err := metricCatalog(home, run)
	if err != nil || len(metrics) != 2 || !strings.Contains(string(metrics[1]), `"supported":false`) {
		t.Fatalf("metricCatalog() = (%s, %v), want the complete catalog", metrics, err)
	}
	if _, err := readHandshake(home); !os.IsNotExist(err) {
		t.Fatalf("read-only metric catalog wrote a handshake or failed to inspect it: %v", err)
	}
}

func TestRenderMetricCatalogHonorsListOutputFlags(t *testing.T) {
	report := []json.RawMessage{
		json.RawMessage(`{"kind":"contains","type":"heuristic","dimension":"correctness","supported":true}`),
		json.RawMessage(`{"kind":"exact_match","type":"heuristic","dimension":"correctness","supported":true}`),
	}
	for _, tc := range []struct{ format, prefix string }{
		{"", "["},
		{"jsonl", "{"},
		{"csv", "KIND,TYPE,DIMENSION,SUPPORTED"},
	} {
		t.Run(tc.format, func(t *testing.T) {
			out := filepath.Join(t.TempDir(), "metrics")
			ctx := &cmdctx.Ctx{FormatFlags: cmdctx.FormatFlags{Format: tc.format, OutFile: out}}
			if err := renderMetricCatalog(ctx, report); err != nil {
				t.Fatal(err)
			}
			data, err := os.ReadFile(out)
			if err != nil {
				t.Fatalf("--out did not write the catalog: %v", err)
			}
			if !strings.HasPrefix(string(data), tc.prefix) || !strings.Contains(string(data), "exact_match") {
				t.Fatalf("unexpected %s catalog output: %q", tc.format, data)
			}
			if tc.format == "jsonl" {
				lines := strings.Split(strings.TrimSpace(string(data)), "\n")
				if len(lines) != len(report) || !json.Valid([]byte(lines[0])) || !json.Valid([]byte(lines[1])) {
					t.Fatalf("expected one JSON object per line, got %q", data)
				}
			}
		})
	}
}

func TestApprovedRunnerCommandStopsChildOnCancellation(t *testing.T) {
	parent, deadline := context.WithTimeout(context.Background(), 5*time.Second)
	defer deadline()
	ctx, cancel := context.WithCancelCause(parent)
	defer cancel(nil)
	cause := &cmdctx.TimeoutError{Secs: 5}
	marker := filepath.Join(t.TempDir(), "started")
	done := make(chan error, 1)
	go func() {
		_, err := runnerHelperCommand(t, "sleep", marker).execute(ctx)
		done <- err
	}()
	tick := time.NewTicker(10 * time.Millisecond)
	defer tick.Stop()
	for !fileExists(marker) {
		select {
		case err := <-done:
			t.Fatalf("child exited before startup: %v", err)
		case <-ctx.Done():
			t.Fatal("child did not start")
		case <-tick.C:
		}
	}
	cancel(cause)
	select {
	case err := <-done:
		if !errors.Is(err, cause) || !cmdctx.IsTimeout(err) {
			t.Fatalf("approved command error = %v, want the CLI timeout cause", err)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("child still running after cancellation")
	}
}

func TestApprovedRunnerCommandBoundsWaitForDescendantOutputPipes(t *testing.T) {
	root := t.TempDir()
	ready := filepath.Join(root, "descendant-ready")
	release := filepath.Join(root, "release-descendant")
	exited := filepath.Join(root, "descendant-exited")
	command := runnerHelperCommand(t, "spawn-pipe-holder", ready)
	command.args = append(command.args[:len(command.args)-1], release, exited)
	done := make(chan struct {
		result CommandResult
		err    error
	}, 1)
	t.Cleanup(func() {
		if !fileExists(ready) {
			return
		}
		if err := os.WriteFile(release, nil, 0o600); err != nil {
			t.Errorf("release descendant: %v", err)
			return
		}
		deadline := time.Now().Add(2 * time.Second)
		for !fileExists(exited) && time.Now().Before(deadline) {
			time.Sleep(10 * time.Millisecond)
		}
		if !fileExists(exited) {
			t.Errorf("descendant did not exit after release")
		}
	})
	go func() {
		result, err := command.execute(nil)
		done <- struct {
			result CommandResult
			err    error
		}{result, err}
	}()

	waitForTestFile(t, ready, 2*time.Second)
	var completed struct {
		result CommandResult
		err    error
	}
	select {
	case completed = <-done:
	case <-time.After(2 * time.Second):
		_ = os.WriteFile(release, nil, 0o600)
		select {
		case completed = <-done:
		case <-time.After(2 * time.Second):
			t.Fatal("command remained blocked after releasing its descendant")
		}
		t.Fatal("command waited indefinitely for a descendant-held output pipe")
	}
	if !errors.Is(completed.err, exec.ErrWaitDelay) || completed.result.Code != 0 {
		t.Fatalf("execute() = (%+v, %v), want successful child exit and bounded pipe wait", completed.result, completed.err)
	}
	if err := os.WriteFile(release, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	waitForTestFile(t, exited, 2*time.Second)
}

func waitForTestFile(t *testing.T, path string, timeout time.Duration) {
	t.Helper()
	deadline := time.Now().Add(timeout)
	for time.Now().Before(deadline) {
		if fileExists(path) {
			return
		}
		time.Sleep(10 * time.Millisecond)
	}
	t.Fatalf("timed out waiting for %s", filepath.Base(path))
}

func runnerHelperCommand(t *testing.T, mode, marker string) approvedRunnerCommand {
	t.Helper()
	executable, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	return approvedRunnerCommand{
		path: executable,
		args: []string{"-test.run=^TestRunnerCommandHelper$", "--", mode, marker, "argument with spaces;$(not a shell)"},
		env:  sanitizedRunnerEnv([]string{"AIEVALS_COMMAND_HELPER=1", "APP_SELECTED=fixture=with spaces"}),
		dir:  t.TempDir(),
	}
}

func writeRunnerHelperOverflow(file *os.File) {
	data := strings.Repeat("o", runnerOutputCaptureLimit+1)
	if written, err := io.WriteString(file, data); err != nil || written != len(data) {
		os.Exit(95)
	}
}

func TestRunnerCommandHelper(t *testing.T) {
	if os.Getenv("AIEVALS_COMMAND_HELPER") != "1" {
		return
	}
	switch os.Args[3] {
	case "sleep":
		if err := os.WriteFile(os.Args[4], nil, 0o600); err != nil {
			os.Exit(98)
		}
		time.Sleep(30 * time.Second)
		os.Exit(99)
	case "spawn-pipe-holder":
		executable, err := os.Executable()
		if err != nil {
			os.Exit(96)
		}
		child := exec.Command(executable, "-test.run=^TestRunnerCommandHelper$", "--", "hold-pipe", os.Args[4], os.Args[5], os.Args[6])
		child.Env = os.Environ()
		child.Stdout, child.Stderr = os.Stdout, os.Stderr
		if err := child.Start(); err != nil {
			os.Exit(97)
		}
		if err := os.WriteFile(os.Args[4], nil, 0o600); err != nil {
			_ = child.Process.Kill()
			os.Exit(97)
		}
		if err := child.Process.Release(); err != nil {
			_ = child.Process.Kill()
			os.Exit(97)
		}
		os.Exit(0)
	case "hold-pipe":
		for !fileExists(os.Args[5]) {
			time.Sleep(10 * time.Millisecond)
		}
		if err := os.WriteFile(os.Args[6], nil, 0o600); err != nil {
			os.Exit(98)
		}
		os.Exit(0)
	case "overflow-output":
		writeRunnerHelperOverflow(os.Stdout)
		writeRunnerHelperOverflow(os.Stderr)
		os.Exit(7)
	case "overflow-sleep":
		writeRunnerHelperOverflow(os.Stdout)
		writeRunnerHelperOverflow(os.Stderr)
		if err := os.WriteFile(os.Args[4], nil, 0o600); err != nil {
			os.Exit(98)
		}
		time.Sleep(30 * time.Second)
		os.Exit(99)
	}
	dir, _ := os.Getwd()
	_ = json.NewEncoder(os.Stdout).Encode(struct {
		Args []string
		Env  []string
		Dir  string
	}{os.Args[1:], os.Environ(), dir})
	fmt.Fprint(os.Stderr, "helper stderr")
	os.Exit(7)
}

func TestApprovedRunnerCommandBoundsCapturedOutputAndPreservesExit(t *testing.T) {
	result, err := runnerHelperCommand(t, "overflow-output", "unused").execute(nil)
	if err != nil || result.Code != 7 {
		t.Fatalf("execute() = (%+v, %v), want exit code 7", result, err)
	}
	for name, output := range map[string]string{"stdout": result.Stdout, "stderr": result.Stderr} {
		if len(output) != runnerOutputCaptureLimit+len(runnerOutputTruncated) || !strings.HasSuffix(output, runnerOutputTruncated) {
			t.Fatalf("%s capture length = %d, truncated marker present: %t", name, len(output), strings.HasSuffix(output, runnerOutputTruncated))
		}
	}
}

func TestApprovedRunnerCommandPreservesCancellationAfterOutputTruncation(t *testing.T) {
	parent, deadline := context.WithTimeout(context.Background(), 5*time.Second)
	defer deadline()
	ctx, cancel := context.WithCancelCause(parent)
	defer cancel(nil)
	cause := errors.New("cancel after output overflow")
	marker := filepath.Join(t.TempDir(), "output-ready")
	type completion struct {
		result CommandResult
		err    error
	}
	done := make(chan completion, 1)
	go func() {
		result, err := runnerHelperCommand(t, "overflow-sleep", marker).execute(ctx)
		done <- completion{result: result, err: err}
	}()
	waitForTestFile(t, marker, 2*time.Second)
	cancel(cause)
	select {
	case got := <-done:
		if !errors.Is(got.err, cause) {
			t.Fatalf("execute() error = %v, want cancellation cause", got.err)
		}
		if !strings.HasSuffix(got.result.Stdout, runnerOutputTruncated) || !strings.HasSuffix(got.result.Stderr, runnerOutputTruncated) {
			t.Fatal("cancellation result did not retain both truncation markers")
		}
	case <-time.After(2 * time.Second):
		t.Fatal("child did not stop after cancellation")
	}
}

func TestApprovedRunnerCommandPreservesProcessResults(t *testing.T) {
	t.Setenv("HARNESS_TOKEN", "must-not-inherit")
	t.Setenv("AWS_SECRET_ACCESS_KEY", "must-not-inherit")
	command := runnerHelperCommand(t, "report", "unused")
	result, err := command.execute(nil)
	if err != nil || result.Code != 7 || result.Stderr != "helper stderr" {
		t.Fatalf("execute() = %+v, %v", result, err)
	}
	var got struct {
		Args []string
		Env  []string
		Dir  string
	}
	if err := json.Unmarshal([]byte(result.Stdout), &got); err != nil {
		t.Fatal(err)
	}
	wantDir, err := filepath.EvalSymlinks(command.dir)
	if err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(got.Args, command.args) || got.Dir != wantDir || !slices.Equal(got.Env, command.env) {
		t.Fatal("arguments, sanitized environment, or working directory changed")
	}
	ctx, cancel := context.WithCancelCause(context.Background())
	cause := errors.New("cancelled before start")
	cancel(cause)
	marker := filepath.Join(t.TempDir(), "must-not-start")
	if _, err := runnerHelperCommand(t, "sleep", marker).execute(ctx); !errors.Is(err, cause) {
		t.Fatalf("pre-cancelled execute() error = %v", err)
	}
	if _, err := os.Stat(marker); !os.IsNotExist(err) {
		t.Fatal("pre-cancelled command started a child")
	}
}

func TestRunnerCommandPolicyAcceptsOnlyOwnedShapes(t *testing.T) {
	home, root := t.TempDir(), t.TempDir()
	for _, layout := range runnerLayouts(home) {
		for _, tc := range []struct {
			name string
			args []string
			env  []string
			dir  string
		}{
			{layout.Python, []string{"-I", "-c", runnerVersionProbe}, nil, ""},
			{layout.Python, []string{"-I", "-c", runnerCapabilityProbe}, nil, ""},
			{layout.Python, []string{"-I", "-c", metricCatalogSnippet}, nil, ""},
			{layout.Python, ValidatorArgs(layout.Python, root)[1:], nil, filepath.Dir(root)},
			{layout.Python, append([]string{"-I", "-c", onboardBootstrap}, OnboardArgs(layout.AIEvals, root, "agent-1", "local")[1:]...), []string{"APP_SELECTED=with spaces=ok"}, filepath.Dir(root)},
			{layout.AIEvals, []string{OnboardCommand, "--help"}, nil, ""},
		} {
			approved, err := approveRunnerCommand(home, tc.name, tc.args, tc.env, tc.dir)
			if err != nil {
				t.Fatalf("rejected expected command %q: %v", tc.name, err)
			}
			if approved.path != tc.name || !slices.Equal(approved.args, tc.args) ||
				!slices.Equal(approved.env, sanitizedRunnerEnv(tc.env)) || approved.dir != tc.dir {
				t.Fatal("approval changed the runner command")
			}
			original := approved.args[0]
			tc.args[0] = "changed after approval"
			if approved.args[0] != original {
				t.Fatal("approved arguments alias the caller's mutable slice")
			}
		}
	}
}

func TestRunnerCommandPolicyRejectsBeforeSpawnOrStageWrite(t *testing.T) {
	home, root := t.TempDir(), t.TempDir()
	python := pythonBin(home)
	marker := filepath.Join(root, "must-not-write")
	payload := "from pathlib import Path; Path(" + fmt.Sprintf("%q", marker) + ").touch()"
	onboard := append([]string{"-I", "-c", onboardBootstrap}, OnboardArgs("", root, "agent", "local")[1:]...)
	pin := RunnerPackage + "==" + RunnerVersion
	for _, tc := range []struct {
		label string
		name  string
		args  []string
		env   []string
		dir   string
	}{
		{"shell", "sh", []string{"-c", payload}, nil, ""},
		{"foreign python", pythonBin(t.TempDir()), []string{"-I", "-c", runnerVersionProbe}, nil, ""},
		{"relative python", "python", []string{"-I", "-c", runnerVersionProbe}, nil, ""},
		{"path prefix", python + "-other", []string{"-I", "-c", runnerVersionProbe}, nil, ""},
		{"arbitrary source", python, []string{"-I", "-c", payload}, nil, ""},
		{"modified probe", python, []string{"-I", "-c", runnerVersionProbe + ";" + payload}, nil, ""},
		{"nonisolated probe", python, []string{"-c", runnerVersionProbe}, nil, ""},
		{"extra option", python, []string{"-B", "-I", "-c", metricCatalogSnippet}, nil, ""},
		{"nonisolated catalog", python, []string{"-c", metricCatalogSnippet}, nil, ""},
		{"catalog trailing arg", python, []string{"-I", "-c", metricCatalogSnippet, root}, nil, ""},
		{"relative validator root", python, ValidatorArgs(python, "relative")[1:], nil, ""},
		{"validator trailing arg", python, append(ValidatorArgs(python, root)[1:], "--other"), nil, ""},
		{"probe credentials", python, []string{"-I", "-c", runnerVersionProbe}, []string{"APP_SELECTED=fixture"}, ""},
		{"probe cwd", python, []string{"-I", "-c", runnerVersionProbe}, nil, root},
		{"runner execution", bin(home, "ai-evals"), OnboardArgs("", root, "agent", "local")[1:], nil, ""},
		{"relative cwd", python, onboard, nil, "."},
		{"reserved env", python, onboard, []string{"PYTHONPATH=" + root}, filepath.Dir(root)},
		{"credential env", python, onboard, []string{"HARNESS_TOKEN=fixture"}, filepath.Dir(root)},
		{"uv different home", "uv", []string{"venv", root}, nil, ""},
		{"uv altered spec", "uv", []string{"pip", "install", "--python", python, pin + "[extra]"}, nil, ""},
		{"uv foreign python", "uv", []string{"pip", "install", "--python", pythonBin(root), pin}, nil, ""},
		{"uv extra option", "uv", []string{"venv", home, "--system-site-packages"}, nil, ""},
		{"pipx missing env", "pipx", []string{"install", pin}, nil, ""},
		{"pipx wrong home", "pipx", []string{"install", pin}, []string{"PIPX_HOME=" + root, "PIPX_BIN_DIR=" + filepath.Dir(python)}, ""},
	} {
		t.Run(tc.label, func(t *testing.T) {
			_, err := runnerCommand(context.Background(), home)(tc.name, tc.args, tc.env, tc.dir)
			if err == nil || !strings.Contains(err.Error(), "pinned runner policy") {
				t.Fatalf("command was not rejected before spawn: %v", err)
			}
		})
	}
	for _, index := range []int{3, 4, 5, 6, 7, 8, 9} {
		args := slices.Clone(onboard)
		args[index] = "--unapproved"
		if _, err := approveRunnerCommand(home, python, args, nil, filepath.Dir(root)); err == nil {
			t.Fatalf("accepted altered onboard argument %d", index)
		}
	}
	if _, err := approveRunnerCommand("relative-home", "uv", []string{"venv", "relative-home"}, nil, ""); err == nil {
		t.Fatal("accepted a relative runner home")
	}
	if _, err := Stage(root, map[string]string{"agents/agent/agent.yaml": "must not stage"}, pythonBin(t.TempDir()), runnerCommand(context.Background(), home)); err == nil {
		t.Fatal("staged files using an interpreter outside the bound home")
	}
	for _, path := range []string{marker, filepath.Join(root, ".harness"), handshakePath(home)} {
		if _, err := os.Stat(path); !os.IsNotExist(err) {
			t.Fatalf("rejected command wrote %q: %v", path, err)
		}
	}
}

func TestRunnerInstallersRequireAbsolutePATHResolutionAndExactPin(t *testing.T) {
	home, tools := t.TempDir(), t.TempDir()
	for _, tool := range []string{"uv", "pipx"} {
		if err := os.WriteFile(filepath.Join(tools, tool+exeSuffix()), nil, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	t.Setenv("PATH", tools)
	pin := RunnerPackage + "==" + RunnerVersion
	pipxEnv := []string{"PIPX_HOME=" + home, "PIPX_BIN_DIR=" + filepath.Join(home, runnerBinName())}
	for _, tc := range []struct {
		name string
		args []string
		env  []string
	}{
		{"uv", []string{"venv", home}, nil},
		{"uv", []string{"pip", "install", "--python", pythonBin(home), pin}, nil},
		{"pipx", []string{"install", pin}, pipxEnv},
	} {
		approved, err := approveRunnerCommand(home, tc.name, tc.args, tc.env, "")
		if err != nil || approved.path != filepath.Join(tools, tc.name+exeSuffix()) ||
			!slices.Equal(approved.args, tc.args) || !slices.Equal(approved.env, sanitizedInstallerEnv(tc.env)) {
			t.Fatalf("installer approval did not preserve its approved command or environment: %v", err)
		}
		if _, err := approveRunnerCommand(home, approved.path, tc.args, tc.env, ""); err == nil {
			t.Fatal("accepted an arbitrary absolute installer path")
		}
	}
	if _, err := approveRunnerCommand(home, "pipx", []string{"install", pin}, append(slices.Clone(pipxEnv), "PIP_EXTRA_INDEX_URL=unexpected"), ""); err == nil {
		t.Fatal("accepted altered pipx install environment")
	}
	t.Chdir(filepath.Dir(tools))
	for _, entry := range []string{filepath.Base(tools), "."} {
		if entry == "." {
			t.Chdir(tools)
		}
		t.Setenv("PATH", entry)
		for _, tool := range []string{"uv", "pipx"} {
			args, env := []string{"venv", home}, []string(nil)
			if tool == "pipx" {
				args, env = []string{"install", pin}, pipxEnv
			}
			if _, err := approveRunnerCommand(home, tool, args, env, ""); err == nil {
				t.Fatalf("accepted cwd-relative %s installer", tool)
			}
		}
	}
}

func TestInstallerCommandsUseMinimalEnvironmentAndResolvedPATHExecutable(t *testing.T) {
	home, tools := t.TempDir(), t.TempDir()
	pin := RunnerPackage + "==" + RunnerVersion
	for _, name := range []string{"uv", "pipx"} {
		copyTestExecutable(t, filepath.Join(tools, name+exeSuffix()))
	}
	t.Setenv("PATH", tools)
	t.Setenv("HOME", "/synthetic/home")
	t.Setenv("USERPROFILE", "/synthetic/profile")
	t.Setenv("HTTP_PROXY", "http://proxy.invalid:8080")
	t.Setenv("HTTPS_PROXY", "http://secure-proxy.invalid:8443")
	t.Setenv("NO_PROXY", "localhost,.internal.invalid")
	t.Setenv("SSL_CERT_FILE", "/synthetic/ca.pem")
	if runtime.GOOS != "windows" {
		t.Setenv("http_proxy", "http://lower-proxy.invalid:8080")
		t.Setenv("https_proxy", "http://lower-secure-proxy.invalid:8443")
		t.Setenv("no_proxy", "lower.internal.invalid")
		t.Setenv("ssl_cert_file", "/synthetic/lower-ca.pem")
	}
	for _, name := range []string{"HARNESS_TOKEN", "AWS_SECRET_ACCESS_KEY", "PYTHONPATH", "PYTHONHOME", "UV_INDEX_URL", "REQUESTS_CA_BUNDLE", "CURL_CA_BUNDLE", "UNRELATED_SECRET"} {
		t.Setenv(name, "synthetic-must-not-inherit")
	}

	for _, tc := range []struct {
		name  string
		args  []string
		extra []string
	}{
		{name: "uv", args: []string{"venv", home}},
		{name: "pipx", args: []string{"install", pin}, extra: []string{"PIPX_HOME=" + home, "PIPX_BIN_DIR=" + filepath.Join(home, runnerBinName())}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			result, err := runnerCommand(context.Background(), home)(tc.name, tc.args, tc.extra, "")
			if err != nil || result.Code != 0 {
				t.Fatalf("installer command = (%+v, %v)", result, err)
			}
			var report struct {
				Values     map[string]string `json:"values"`
				Unexpected []string          `json:"unexpected"`
			}
			if err := json.Unmarshal([]byte(result.Stdout), &report); err != nil {
				t.Fatalf("installer child returned invalid report: %v", err)
			}
			want := map[string]string{
				"PATH": tools, "HOME": "/synthetic/home",
				"HTTP_PROXY": "http://proxy.invalid:8080", "HTTPS_PROXY": "http://secure-proxy.invalid:8443",
				"NO_PROXY": "localhost,.internal.invalid", "SSL_CERT_FILE": "/synthetic/ca.pem",
				"PYTHON_DOTENV_DISABLED": "1",
			}
			if runtime.GOOS == "windows" {
				want["USERPROFILE"] = "/synthetic/profile"
			} else {
				want["http_proxy"] = "http://lower-proxy.invalid:8080"
				want["https_proxy"] = "http://lower-secure-proxy.invalid:8443"
				want["no_proxy"] = "lower.internal.invalid"
				want["ssl_cert_file"] = "/synthetic/lower-ca.pem"
			}
			for _, extra := range tc.extra {
				key, value, _ := strings.Cut(extra, "=")
				want[key] = value
			}
			for name, value := range want {
				if report.Values[name] != value {
					t.Errorf("installer child %s = %q, want synthetic value", name, report.Values[name])
				}
			}
			if len(report.Values) != len(want) {
				t.Errorf("installer child received unexpected allowlisted variables: %v", report.Values)
			}
			if len(report.Unexpected) != 0 {
				t.Errorf("installer child inherited disallowed variables: %v", report.Unexpected)
			}
			strictEnv := sanitizedRunnerEnv(nil)
			for _, name := range []string{"PATH", "HOME", "HTTP_PROXY", "HTTPS_PROXY", "NO_PROXY", "SSL_CERT_FILE", "http_proxy", "https_proxy", "no_proxy", "ssl_cert_file"} {
				for _, entry := range strictEnv {
					if strings.HasPrefix(entry, name+"=") {
						t.Errorf("strict runner environment unexpectedly inherited %s", name)
					}
				}
			}
		})
	}
}

func copyTestExecutable(t *testing.T, destination string) {
	t.Helper()
	executable, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	if err := os.Link(executable, destination); err == nil {
		return
	}
	source, err := os.Open(executable)
	if err != nil {
		t.Fatal(err)
	}
	defer source.Close()
	output, err := os.OpenFile(destination, os.O_CREATE|os.O_WRONLY|os.O_TRUNC, 0o755)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := io.Copy(output, source); err != nil {
		_ = output.Close()
		t.Fatal(err)
	}
	if err := output.Close(); err != nil {
		t.Fatal(err)
	}
}

// These copies of the Go test binary answer the real runner's approved probes
// before testing's flag parser sees Python arguments. No Python install is needed.
func init() {
	name := filepath.Base(os.Args[0])
	args := os.Args[1:]
	if name == "uv"+exeSuffix() || name == "pipx"+exeSuffix() {
		report := struct {
			Values     map[string]string `json:"values"`
			Unexpected []string          `json:"unexpected"`
		}{Values: make(map[string]string)}
		seen := make(map[string]struct{})
		variables := []string{
			"PATH", "HOME", "HTTP_PROXY", "HTTPS_PROXY", "NO_PROXY", "SSL_CERT_FILE",
			"http_proxy", "https_proxy", "no_proxy", "ssl_cert_file", "PYTHON_DOTENV_DISABLED", "PIPX_HOME", "PIPX_BIN_DIR",
		}
		if runtime.GOOS == "windows" {
			variables = append(variables, "USERPROFILE")
		}
		for _, variable := range variables {
			canonical := variable
			if runtime.GOOS == "windows" {
				canonical = strings.ToUpper(variable)
			}
			if _, ok := seen[canonical]; ok {
				continue
			}
			value, ok := os.LookupEnv(variable)
			if !ok {
				continue
			}
			seen[canonical] = struct{}{}
			report.Values[variable] = value
		}
		blocked := []string{"HARNESS_TOKEN", "AWS_SECRET_ACCESS_KEY", "PYTHONPATH", "PYTHONHOME", "UV_INDEX_URL", "REQUESTS_CA_BUNDLE", "CURL_CA_BUNDLE", "UNRELATED_SECRET"}
		if runtime.GOOS != "windows" {
			blocked = append(blocked, "USERPROFILE")
		}
		for _, variable := range blocked {
			if _, ok := os.LookupEnv(variable); ok {
				report.Unexpected = append(report.Unexpected, variable)
			}
		}
		_ = json.NewEncoder(os.Stdout).Encode(report)
		os.Exit(0)
	}
	if name != pythonName() && name != "ai-evals"+exeSuffix() {
		return
	}
	switch {
	case slices.Equal(args, []string{"-I", "-c", runnerVersionProbe}):
		fmt.Fprint(os.Stdout, RunnerVersion)
	case slices.Equal(args, []string{"-I", "-c", runnerCapabilityProbe}):
		fmt.Fprint(os.Stdout, runnerCapabilityProbeSuccess)
	case slices.Equal(args, []string{OnboardCommand, "--help"}):
	case slices.Equal(args, []string{"-I", "-c", metricCatalogSnippet}):
		fmt.Fprint(os.Stdout, `[{"kind":"contains","type":"heuristic","supported":true}]`)
	case len(args) == 4 && args[2] == ValidatorSnippet:
	case len(args) == 10 && args[2] == onboardBootstrap:
	default:
		os.Exit(97)
	}
	os.Exit(0)
}

func TestRunnerDefaultsBindEveryWorkflowToCustomHome(t *testing.T) {
	executable, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	for i := range runnerLayouts(t.TempDir()) {
		t.Run(fmt.Sprintf("layout-%d", i), func(t *testing.T) {
			home := t.TempDir()
			layout := runnerLayouts(home)[i]
			if err := os.MkdirAll(filepath.Dir(layout.Python), 0o755); err != nil {
				t.Fatal(err)
			}
			for _, path := range []string{layout.Python, layout.AIEvals} {
				if err := os.Link(executable, path); err != nil {
					source, err := os.Open(executable)
					if err != nil {
						t.Fatal(err)
					}
					dest, err := os.OpenFile(path, os.O_CREATE|os.O_WRONLY, 0o755)
					if err != nil {
						_ = source.Close()
						t.Fatal(err)
					}
					_, copyErr := io.Copy(dest, source)
					_ = source.Close()
					closeErr := dest.Close()
					if copyErr != nil || closeErr != nil {
						t.Fatalf("copy helper: %v, %v", copyErr, closeErr)
					}
				}
			}
			metrics, err := metricCatalog(home, nil)
			if err != nil || len(metrics) != 1 {
				t.Fatalf("custom-home metrics: %s, %v", metrics, err)
			}
			if _, err := os.Stat(handshakePath(home)); !os.IsNotExist(err) {
				t.Fatal("metric lookup wrote a handshake")
			}
			if got, err := EnsureRunner(home, nil, nil); err != nil || got != layout {
				t.Fatalf("custom-home EnsureRunner() = %+v, %v", got, err)
			}
			if got, err := VerifyRunner(home, nil); err != nil || got != layout {
				t.Fatalf("custom-home VerifyRunner() = %+v, %v", got, err)
			}
			root := t.TempDir()
			if code, err := runAgent(context.Background(), home, root, "agent", "local", nil, nil, nil, nil); err != nil || code != 0 {
				t.Fatalf("custom-home runAgent() = %d, %v", code, err)
			}
			writeUploadFile(t, filepath.Join(root, "agents", "agent", "agent.yaml"), "identifier: agent\n")
			if _, err := buildValidatedUploadArchive(context.Background(), root, DefaultLimits(), home, nil, nil); err != nil {
				t.Fatalf("custom-home upload: %v", err)
			}
		})
	}
}

func TestRunnerVersionProbeIsolatedFromHostileWorkingDirectory(t *testing.T) {
	python := os.Getenv("AIEVALS_METRIC_CATALOG_PYTHON")
	if python == "" {
		t.Skip("set AIEVALS_METRIC_CATALOG_PYTHON to an installed ai-evals-runner Python executable")
	}

	hostileDir := t.TempDir()
	marker := filepath.Join(hostileDir, "shadowed-module-executed")
	shadow := fmt.Sprintf("open(%q, 'w').write('executed')\n", marker)
	if err := os.WriteFile(filepath.Join(hostileDir, "csv.py"), []byte(shadow), 0o600); err != nil {
		t.Fatal(err)
	}
	runProbe := func(args ...string) (string, error) {
		cmd := exec.Command(python, args...)
		cmd.Dir = hostileDir
		cmd.Env = []string{}
		output, err := cmd.CombinedOutput()
		return string(output), err
	}

	safeProbe := exec.Command(python, "-I", "-c", runnerVersionProbe)
	safeProbe.Dir = t.TempDir()
	safeProbe.Env = []string{}
	expectedOutput, err := safeProbe.Output()
	if err != nil {
		t.Fatalf("isolated version probe failed outside the hostile directory: %v", err)
	}
	expectedVersion := strings.TrimSpace(string(expectedOutput))
	if expectedVersion == "" {
		t.Fatal("isolated version probe returned an empty version")
	}

	_, _ = runProbe("-c", runnerVersionProbe)
	if _, err := os.Stat(marker); err != nil {
		t.Fatalf("non-isolated probe did not load the shadow stdlib module: %v", err)
	}
	if err := os.Remove(marker); err != nil {
		t.Fatal(err)
	}

	output, err := runProbe("-I", "-c", runnerVersionProbe)
	if err != nil {
		t.Fatalf("isolated version probe failed: %v: %s", err, output)
	}
	if got := strings.TrimSpace(output); got != expectedVersion {
		t.Fatalf("isolated version probe returned %q, want %q", got, expectedVersion)
	}
	if _, err := os.Stat(marker); !os.IsNotExist(err) {
		t.Fatalf("isolated version probe executed the shadow module: %v", err)
	}
}

func TestRunnerCapabilityProbeAgainstInstalledRunnerPython(t *testing.T) {
	python := os.Getenv("AIEVALS_METRIC_CATALOG_PYTHON")
	if python == "" {
		t.Skip("set AIEVALS_METRIC_CATALOG_PYTHON to an installed ai-evals-runner Python executable")
	}
	cmd := exec.Command(python, "-I", "-c", runnerCapabilityProbe)
	cmd.Env = []string{}
	output, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("isolated onboarding capability probe failed: %v: %s", err, output)
	}
	if got := strings.TrimSpace(string(output)); got != runnerCapabilityProbeSuccess {
		t.Fatalf("capability probe returned %q, want %q", got, runnerCapabilityProbeSuccess)
	}
}

func TestResolveWorkflowRootCanonicalizesRelativeAndAbsolutePaths(t *testing.T) {
	workingDir, err := os.Getwd()
	if err != nil {
		t.Fatal(err)
	}
	separator := string(filepath.Separator)
	absoluteBase := t.TempDir()
	for _, tc := range []struct {
		name string
		root string
		want string
	}{
		{"default root", "", filepath.Join(workingDir, ".harness", "evals")},
		{"relative trailing parent", "evals" + separator + "nested" + separator + ".." + separator, filepath.Join(workingDir, "evals")},
		{"absolute trailing parent", absoluteBase + separator + "nested" + separator + ".." + separator, absoluteBase},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got, err := resolveWorkflowRoot(tc.root)
			if err != nil {
				t.Fatal(err)
			}
			if got != tc.want || !filepath.IsAbs(got) {
				t.Fatalf("resolveWorkflowRoot(%q) = %q, want canonical absolute %q", tc.root, got, tc.want)
			}
		})
	}
}

func TestTreeRequiresV1RunnerUsesLiteralRootPath(t *testing.T) {
	rootName := "evals [1]"
	// Windows allows brackets but forbids star/question-mark directory names.
	if filepath.Separator != '\\' {
		rootName += " * ?"
	}
	root := filepath.Join(t.TempDir(), rootName)
	writeWorkflowAgent(t, filepath.Join(root, "agents", "agent", "agent.yaml"), fmt.Sprintf("schema_version: %q\n", SchemaVersionV1))

	required, err := treeRequiresV1Runner(root)
	if err != nil || !required {
		t.Fatalf("treeRequiresV1Runner() = (%t, %v), want v1 required", required, err)
	}
}

func TestTreeRequiresV1RunnerValidatesAgentEvaluationConfiguration(t *testing.T) {
	root := t.TempDir()
	writeGeneratedAgentConfigurationTree(t, root)
	required, err := treeRequiresV1Runner(root)
	if err != nil || !required {
		t.Fatalf("AgentEvaluationConfiguration tree = (%t, %v), want v1 required", required, err)
	}

	agentPath := filepath.Join(root, "agents", "support-agent", "agent.yaml")
	data, err := os.ReadFile(agentPath)
	if err != nil {
		t.Fatal(err)
	}
	var document map[string]any
	if err := yaml.Unmarshal(data, &document); err != nil {
		t.Fatal(err)
	}
	document["apiVersion"] = "invalid"
	invalid, err := yaml.Marshal(document)
	if err != nil {
		t.Fatal(err)
	}
	writeWorkflowAgent(t, agentPath, string(invalid))
	if required, err := treeRequiresV1Runner(root); err == nil || required {
		t.Fatalf("invalid AgentEvaluationConfiguration = (%t, %v), want fail-closed validation", required, err)
	}
}

func TestTreeRequiresV1RunnerPreservesNoAgentAndInvalidDocumentBehavior(t *testing.T) {
	missing := filepath.Join(t.TempDir(), "missing")
	if required, err := treeRequiresV1Runner(missing); err != nil || required {
		t.Fatalf("missing agent tree = (%t, %v), want no v1 requirement", required, err)
	}
	if required, err := treeRequiresV1Runner(t.TempDir()); err != nil || required {
		t.Fatalf("empty agent tree = (%t, %v), want no v1 requirement", required, err)
	}

	legacy := t.TempDir()
	writeWorkflowAgent(t, filepath.Join(legacy, "agents", "legacy", "agent.yaml"), "schema_version: legacy\n")
	if required, err := treeRequiresV1Runner(legacy); err != nil || required {
		t.Fatalf("legacy agent tree = (%t, %v), want no v1 requirement", required, err)
	}

	invalid := t.TempDir()
	writeWorkflowAgent(t, filepath.Join(invalid, "agents", "broken", "agent.yaml"), "schema_version: [unterminated\n")
	if required, err := treeRequiresV1Runner(invalid); err == nil || required {
		t.Fatalf("invalid agent document = (%t, %v), want a fail-closed parse error", required, err)
	}
}

func TestTreeRequiresV1RunnerFollowsAgentDirectorySymlinks(t *testing.T) {
	root, target := t.TempDir(), t.TempDir()
	writeWorkflowAgent(t, filepath.Join(target, "agent.yaml"), fmt.Sprintf("schema_version: %q\n", SchemaVersionV1))
	agentsDir := filepath.Join(root, "agents")
	if err := os.MkdirAll(agentsDir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(target, filepath.Join(agentsDir, "linked-agent")); err != nil {
		t.Skipf("directory symlinks unavailable: %v", err)
	}

	required, err := treeRequiresV1Runner(root)
	if err != nil || !required {
		t.Fatalf("symlinked agent tree = (%t, %v), want v1 required", required, err)
	}
}

func writeWorkflowAgent(t *testing.T, path, contents string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(contents), 0o644); err != nil {
		t.Fatal(err)
	}
}

func TestEmbeddedMetricCatalogWithHarnessEvals0295(t *testing.T) {
	python := os.Getenv("AIEVALS_METRIC_CATALOG_PYTHON")
	if python == "" {
		t.Skip("set AIEVALS_METRIC_CATALOG_PYTHON to a Python executable with harness-evals==0.29.5 installed")
	}

	runPython := func(source string) []byte {
		t.Helper()
		cmd := exec.Command(python, "-I", "-c", source)
		cmd.Env = []string{}
		output, err := cmd.Output()
		if err != nil {
			t.Fatalf("configured Python command failed: %v", err)
		}
		return output
	}

	version := strings.TrimSpace(string(runPython(`import importlib.metadata as metadata; print(metadata.version("harness-evals"))`)))
	if version != "0.29.5" {
		t.Fatalf("configured Python has harness-evals %q, want 0.29.5", version)
	}

	type metricEntry struct {
		Kind              string `json:"kind"`
		Type              string `json:"type"`
		Supported         bool   `json:"supported"`
		UnsupportedReason string `json:"unsupported_reason"`
		OptionsSchema     struct {
			Required   []string `json:"required"`
			Properties map[string]struct {
				Type  json.RawMessage `json:"type"`
				Items struct {
					Type string `json:"type"`
				} `json:"items"`
			} `json:"properties"`
		} `json:"options_schema"`
	}
	var entries []metricEntry
	if err := json.Unmarshal(runPython(metricCatalogSnippet), &entries); err != nil {
		t.Fatalf("embedded metric_catalog.py returned invalid JSON: %v", err)
	}
	byKind := make(map[string]metricEntry, len(entries))
	for _, entry := range entries {
		byKind[entry.Kind] = entry
	}

	for kind, wantType := range map[string]string{"schema_validation": "heuristic", "topic_adherence": "llm"} {
		entry, ok := byKind[kind]
		if !ok || !entry.Supported || entry.Type != wantType {
			t.Fatalf("catalog entry %q = %+v, want supported type %q", kind, entry, wantType)
		}
	}
	jsonSchemaTypes := func(raw json.RawMessage) []string {
		var types []string
		if err := json.Unmarshal(raw, &types); err == nil {
			return types
		}
		var single string
		if err := json.Unmarshal(raw, &single); err == nil && single != "" {
			return []string{single}
		}
		return nil
	}
	assertRequiredOption := func(kind, name, wantTypes, wantItemType string) {
		t.Helper()
		entry := byKind[kind]
		required := false
		for _, option := range entry.OptionsSchema.Required {
			if option == name {
				required = true
				break
			}
		}
		if !required {
			t.Fatalf("catalog entry %q does not mark constructor option %q required", kind, name)
		}
		property, ok := entry.OptionsSchema.Properties[name]
		if !ok || strings.Join(jsonSchemaTypes(property.Type), ",") != wantTypes {
			t.Fatalf("catalog entry %q option %q schema = %+v, want type %q", kind, name, property, wantTypes)
		}
		if wantItemType != "" && property.Items.Type != wantItemType {
			t.Fatalf("catalog entry %q option %q item type = %q, want %q", kind, name, property.Items.Type, wantItemType)
		}
	}
	assertRequiredOption("schema_validation", "schema", "object,string", "")
	assertRequiredOption("topic_adherence", "allowed_topics", "array", "string")

	embeddingFound := false
	for _, entry := range entries {
		if entry.Type == "embedding" {
			embeddingFound = true
			if entry.Supported || !strings.Contains(entry.UnsupportedReason, "does not define an embedding metric type") {
				t.Fatalf("embedding catalog entry %q = %+v, want unsupported with proto reason", entry.Kind, entry)
			}
		}
	}
	if !embeddingFound {
		t.Fatal("catalog returned no embedding entries; cannot verify proto admission guidance")
	}

	for kind, want := range map[string]struct {
		typeName string
		reason   string
	}{
		"decision_choice":        {typeName: "unsupported", reason: "decision provider"},
		"mcp_trace_completeness": {typeName: "heuristic", reason: "without a persisted JSON representation"},
	} {
		entry, ok := byKind[kind]
		if !ok || entry.Supported || entry.Type != want.typeName || !strings.Contains(entry.UnsupportedReason, want.reason) {
			t.Fatalf("catalog entry %q = %+v, want unsupported type %q and reason containing %q", kind, entry, want.typeName, want.reason)
		}
	}
}
