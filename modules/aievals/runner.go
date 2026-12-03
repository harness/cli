// Copyright © 2026 Harness Inc.
// SPDX-License-Identifier: Apache-2.0

package aievals

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"runtime"
	"slices"
	"strings"
	"time"

	"github.com/harness/cli/v3/pkg/hbase"
)

type handshake struct {
	Package string `json:"package"`
	Version string `json:"version"`
	Schema  string `json:"schema"`
	Command string `json:"command"`
}

type runnerHandshakeReadError struct {
	path  string
	cause error
}

func (err *runnerHandshakeReadError) Error() string {
	// Parse failures can contain file values; expose repair guidance, not their text.
	return fmt.Sprintf("cannot read runner handshake at %s; repair or remove this file and retry", err.path)
}

func (err *runnerHandshakeReadError) Unwrap() error {
	return err.cause
}

func wantedHandshake() handshake {
	return handshake{
		Package: RunnerPackage,
		Version: RunnerVersion,
		Schema:  SchemaVersion,
		Command: OnboardCommand,
	}
}

// RunnerHome is the pinned environment directory under the CLI home.
func RunnerHome() string {
	return filepath.Join(hbase.GetHarnessHomeDir(), "aievals-runner")
}

// Remediation is the exact text printed when Python or the pinned package is missing.
func Remediation(home string) string {
	python := filepath.Join(home, runnerBinName(), pythonName())
	return fmt.Sprintf(`ai-evals-runner %s is not installed in %s.
The runner is pinned to %s==%s (schema %s) and will not upgrade.
Configure uv or pipx with your approved Harness Artifact Registry Python index first.
Install uv (https://docs.astral.sh/uv/) or pipx, then run exactly:
  uv venv %s
  uv pip install --python %s '%s==%s'
or:
  PIPX_HOME=%s PIPX_BIN_DIR=%s pipx install '%s==%s'
Do not install a second SDK. ai-evals-runner already depends on harness-evals.`,
		RunnerVersion, home, RunnerPackage, RunnerVersion, SchemaVersion,
		home, python, RunnerPackage, RunnerVersion,
		home, filepath.Join(home, runnerBinName()), RunnerPackage, RunnerVersion)
}

// PinMismatchRemediation is printed when a different runner version is already present.
func PinMismatchRemediation(home, found string) string {
	return fmt.Sprintf("found %s %s in %s; will not upgrade. Reinstall only %s==%s into a clean directory.\n%s",
		RunnerPackage, found, home, RunnerPackage, RunnerVersion, Remediation(home))
}

// EnsureRunner installs the pinned package once. A different installed version
// is reported and left in place.
func EnsureRunner(home string, look func(string) (string, error), run CommandFunc) (RunnerLayout, error) {
	if look == nil {
		look = lookupRunnerTool
	}
	if run == nil {
		run = runnerCommand(context.Background(), home)
	}
	if layout, ok := installedLayout(home); ok {
		if err := verifyInstalledRunner(home, layout, run); err != nil {
			return RunnerLayout{}, err
		}
		if err := recordHandshake(home); err != nil {
			return RunnerLayout{}, err
		}
		return layout, nil
	}
	if _, err := look("uv"); err == nil {
		if _, err := run("uv", []string{"venv", home}, nil, ""); err != nil {
			return RunnerLayout{}, err
		}
		python := pythonBin(home)
		if _, err := run("uv", []string{"pip", "install", "--python", python, RunnerPackage + "==" + RunnerVersion}, nil, ""); err != nil {
			return RunnerLayout{}, err
		}
	} else if _, err := look("pipx"); err == nil {
		env := []string{"PIPX_HOME=" + home, "PIPX_BIN_DIR=" + filepath.Join(home, runnerBinName())}
		if _, err := run("pipx", []string{"install", RunnerPackage + "==" + RunnerVersion}, env, ""); err != nil {
			return RunnerLayout{}, err
		}
	} else {
		msg := Remediation(home)
		if _, pyErr := look("python3"); pyErr != nil {
			if _, pyErr = look("python"); pyErr != nil {
				msg = "Python was not found on PATH.\n" + msg
			}
		}
		return RunnerLayout{}, fmt.Errorf("%s", msg)
	}
	layout, ok := installedLayout(home)
	if !ok {
		return RunnerLayout{}, fmt.Errorf("%s", Remediation(home))
	}
	if err := verifyInstalledRunner(home, layout, run); err != nil {
		return RunnerLayout{}, err
	}
	if err := recordHandshake(home); err != nil {
		return RunnerLayout{}, err
	}
	return layout, nil
}

func recordHandshake(home string) error {
	recorded, err := readHandshake(home)
	if err == nil && recorded == wantedHandshake() {
		return nil
	}
	return writeHandshake(home)
}

// VerifyRunner checks the recorded handshake and the installed package version
// before a run. It does not install or upgrade.
func VerifyRunner(home string, run CommandFunc) (RunnerLayout, error) {
	return verifyRunner(home, run, true)
}

func verifyRunner(home string, run CommandFunc, persistHandshake bool) (RunnerLayout, error) {
	if run == nil {
		run = runnerCommand(context.Background(), home)
	}
	layout, ok := installedLayout(home)
	if !ok {
		return RunnerLayout{}, fmt.Errorf("%s", Remediation(home))
	}
	recorded, err := readHandshake(home)
	missing := os.IsNotExist(err)
	if err != nil && !missing {
		return RunnerLayout{}, &runnerHandshakeReadError{path: handshakePath(home), cause: err}
	}
	if err := verifyInstalledRunner(home, layout, run); err != nil {
		return RunnerLayout{}, err
	}
	if persistHandshake && (missing || recorded != wantedHandshake()) {
		if err := writeHandshake(home); err != nil {
			return RunnerLayout{}, err
		}
	}
	return layout, nil
}

func verifyInstalledRunner(home string, layout RunnerLayout, run CommandFunc) error {
	if err := requirePinned(home, layout, run); err != nil {
		return err
	}
	help, err := run(layout.AIEvals, []string{OnboardCommand, "--help"}, nil, "")
	if err != nil {
		return err
	}
	if help.Code != 0 {
		return fmt.Errorf("pinned %s %s does not provide %s\n%s", RunnerPackage, RunnerVersion, OnboardCommand, Remediation(home))
	}
	capability, err := run(layout.Python, []string{"-I", "-c", runnerCapabilityProbe}, nil, "")
	if err != nil {
		return err
	}
	if capability.Code != 0 || strings.TrimSpace(capability.Stdout) != runnerCapabilityProbeSuccess {
		return fmt.Errorf("%s", RunnerV1Remediation())
	}
	return nil
}

func requirePinned(home string, layout RunnerLayout, run CommandFunc) error {
	probed, err := run(layout.Python, []string{"-I", "-c", runnerVersionProbe}, nil, "")
	if err != nil {
		return err
	}
	if probed.Code != 0 {
		return fmt.Errorf("%s", Remediation(home))
	}
	found := strings.TrimSpace(probed.Stdout)
	if found != RunnerVersion {
		return fmt.Errorf("%s", PinMismatchRemediation(home, found))
	}
	return nil
}

func runnerLayouts(home string) []RunnerLayout {
	return []RunnerLayout{
		{Home: home, Python: pythonBin(home), AIEvals: bin(home, "ai-evals")},
		{Home: home, Python: filepath.Join(home, "venvs", RunnerPackage, runnerBinName(), pythonName()), AIEvals: filepath.Join(home, "venvs", RunnerPackage, runnerBinName(), "ai-evals"+exeSuffix())},
	}
}

func installedLayout(home string) (RunnerLayout, bool) {
	for _, layout := range runnerLayouts(home) {
		if fileExists(layout.Python) && fileExists(layout.AIEvals) {
			return layout, true
		}
	}
	return RunnerLayout{}, false
}

func pythonBin(home string) string {
	return filepath.Join(home, runnerBinName(), pythonName())
}

func runnerBinName() string {
	if runtime.GOOS == "windows" {
		return "Scripts"
	}
	return "bin"
}

func pythonName() string {
	if runtime.GOOS == "windows" {
		return "python.exe"
	}
	return "python"
}

func exeSuffix() string {
	if runtime.GOOS == "windows" {
		return ".exe"
	}
	return ""
}

func bin(home, name string) string {
	return filepath.Join(home, runnerBinName(), name+exeSuffix())
}

func fileExists(path string) bool {
	info, err := os.Stat(path)
	return err == nil && !info.IsDir()
}

func handshakePath(home string) string {
	return filepath.Join(home, "handshake.json")
}

func writeHandshake(home string) error {
	data, err := json.Marshal(wantedHandshake())
	if err != nil {
		return err
	}
	data = append(data, '\n')
	return writeAtomic(handshakePath(home), data)
}

func readHandshake(home string) (handshake, error) {
	data, err := os.ReadFile(handshakePath(home))
	if err != nil {
		return handshake{}, err
	}
	var recorded handshake
	if err := json.Unmarshal(data, &recorded); err != nil {
		return handshake{}, err
	}
	return recorded, nil
}

// Keep the 0.7.13 pin usable without trusting older python-dotenv versions
// that silently ignore PYTHON_DOTENV_DISABLED. Test it without reading a file.
const onboardBootstrap = `from io import StringIO
from dotenv import load_dotenv
if load_dotenv(stream=StringIO('AIEVALS_DOTENV_PROBE=1'), override=True):
    raise SystemExit('The pinned runner does not honor PYTHON_DOTENV_DISABLED; use the approved runner environment.')
from ai_evals.runner.cli import app
app()`

var runnerEnvName = regexp.MustCompile(`^[A-Za-z_][A-Za-z0-9_]*$`)

func selectedRunnerEnv(names []string) ([]string, error) {
	var env []string
	for _, name := range names {
		if !runnerEnvName.MatchString(name) {
			return nil, fmt.Errorf("--env requires an exported variable name, not a value or assignment")
		}
		upper := strings.ToUpper(name)
		if strings.HasPrefix(upper, "HARNESS_") || strings.HasPrefix(upper, "PYTHON") ||
			strings.HasPrefix(upper, "LD_") || strings.HasPrefix(upper, "DYLD_") {
			return nil, fmt.Errorf("--env cannot pass Harness credentials or process configuration")
		}
		if value, ok := os.LookupEnv(name); ok {
			env = append(env, name+"="+value)
		} else {
			return nil, fmt.Errorf("--env variable %s is not exported", name)
		}
	}
	return env, nil
}

const runnerVersionProbe = "import importlib.metadata as m; print(m.version('" + RunnerPackage + "'))"

const runnerCapabilityProbeSuccess = "onboarding/v1-capability-ok"

const runnerCapabilityProbe = `import tempfile
from pathlib import Path
from ai_evals.onboarding import SCHEMA_VERSION_V1, load_onboarding_tree, translate

with tempfile.TemporaryDirectory(prefix="ai-evals-v1-probe-") as temporary:
    root = Path(temporary) / ".harness" / "evals"
    (root / "agents" / "probe").mkdir(parents=True)
    (root / "datasets").mkdir()
    (root / "metric-sets").mkdir()
    (root / "agents" / "probe" / "agent.yaml").write_text("""identifier: capability-probe
name: Capability Probe
schema_version: onboarding/v1
environments:
  local:
    endpoint: http://127.0.0.1:9/probe
    secrets: {}
suite:
  identifier: capability-probe-suite
  name: Capability Probe
  evals: [capability-probe-eval]
  pass_strategy: all_must_pass
evals:
  - identifier: capability-probe-eval
    name: Capability Probe Eval
    dataset: datasets/probe.jsonl
    metric_set: metric-sets/probe.yaml
target:
  method: POST
  query_params:
    region: {name: PROBE_REGION, source: env}
  auth_headers:
    Authorization: {name: PROBE_TOKEN, source: env}
  request_template:
    text: {selector: text, source: input}
  response_path: output.text
""", encoding="utf-8")
    (root / "datasets" / "probe.jsonl").write_text('{"id":"case-1","input":{"text":"hello"},"expected":{"text":"world"}}\n', encoding="utf-8")
    (root / "metric-sets" / "probe.yaml").write_text("""identifier: probe-metrics
name: Probe Metrics
entries:
  - metric:
      name: exact_match
      type: heuristic
      kind: exact_match
      dimension: correctness
    threshold: 1
""", encoding="utf-8")
    tree = load_onboarding_tree(root)
    translation = translate(tree, "capability-probe")
    plan = translation.request_plan.as_dict()
    if tree.agents["capability-probe"].schema_version != SCHEMA_VERSION_V1:
        raise SystemExit("installed onboarding API did not load v1 schema")
    if plan.get("query_params") != {"region": "{{env.PROBE_REGION}}"}:
        raise SystemExit("translated plan lost v1 query_params")
    if plan.get("auth_headers") != {"Authorization": "{{env.PROBE_TOKEN}}"}:
        raise SystemExit("translated plan lost v1 auth_headers")
    if plan["headers"].get("Authorization") != plan["auth_headers"]["Authorization"]:
        raise SystemExit("translated plan lost the auth header")
    if len(translation.suite.evals) != 1 or len(translation.items_by_eval["capability-probe-eval"]) != 1:
        raise SystemExit("installed onboarding API did not translate the valid eval case")
    if "exact_match" not in translation.managed_eval_yaml["capability-probe-eval"]:
        raise SystemExit("installed onboarding API did not translate the heuristic metric set")

print("onboarding/v1-capability-ok")`

// Only approveRunnerCommand may construct this type in production. It is not a
// general subprocess API: every executable and argument shape is runner-owned.
type approvedRunnerCommand struct {
	path string
	args []string
	env  []string
	dir  string
}

func runnerCommand(ctx context.Context, home string) CommandFunc {
	return func(name string, args []string, env []string, dir string) (CommandResult, error) {
		approved, err := approveRunnerCommand(home, name, args, env, dir)
		if err != nil {
			return CommandResult{}, err
		}
		return approved.execute(ctx)
	}
}

func absoluteRunnerPath(path string) bool {
	return filepath.IsAbs(path) && filepath.Clean(path) == path && !strings.ContainsRune(path, 0)
}

func lookupRunnerTool(name string) (string, error) {
	switch name {
	case "uv":
		return exec.LookPath("uv")
	case "pipx":
		return exec.LookPath("pipx")
	case "python3":
		return exec.LookPath("python3")
	case "python":
		return exec.LookPath("python")
	default:
		return "", fmt.Errorf("unsupported runner tool")
	}
}

func approveRunnerCommand(home, name string, args, env []string, dir string) (approvedRunnerCommand, error) {
	reject := func() (approvedRunnerCommand, error) {
		return approvedRunnerCommand{}, fmt.Errorf("command is outside the pinned runner policy")
	}
	if !absoluteRunnerPath(home) || (dir != "" && !absoluteRunnerPath(dir)) {
		return reject()
	}
	allowed := false
	for _, layout := range runnerLayouts(home) {
		switch name {
		case layout.Python:
			switch {
			case slices.Equal(args, []string{"-I", "-c", runnerVersionProbe}),
				slices.Equal(args, []string{"-I", "-c", runnerCapabilityProbe}),
				slices.Equal(args, []string{"-I", "-c", metricCatalogSnippet}):
				allowed = len(env) == 0 && dir == ""
			case len(args) == 4 && slices.Equal(args[:3], []string{"-I", "-c", ValidatorSnippet}):
				allowed = absoluteRunnerPath(args[3]) && len(env) == 0
			case len(args) == 10 && slices.Equal(args[:4], []string{"-I", "-c", onboardBootstrap, OnboardCommand}):
				allowed = args[4] == "--root" && absoluteRunnerPath(args[5]) &&
					args[6] == "--agent" && identifierPattern.MatchString(args[7]) &&
					args[8] == "--environment" && identifierPattern.MatchString(args[9]) &&
					dir == filepath.Dir(args[5]) && validRunnerApplicationEnv(env)
			}
		case layout.AIEvals:
			allowed = slices.Equal(args, []string{OnboardCommand, "--help"}) && len(env) == 0 && dir == ""
		}
	}
	installer := name == "uv" || name == "pipx"
	if installer {
		pin := RunnerPackage + "==" + RunnerVersion
		if name == "uv" {
			allowed = dir == "" && len(env) == 0 && (slices.Equal(args, []string{"venv", home}) ||
				slices.Equal(args, []string{"pip", "install", "--python", pythonBin(home), pin}))
		} else {
			allowed = dir == "" && slices.Equal(args, []string{"install", pin}) &&
				slices.Equal(env, []string{"PIPX_HOME=" + home, "PIPX_BIN_DIR=" + filepath.Join(home, runnerBinName())})
		}
		if !allowed {
			return reject()
		}
		resolved, err := lookupRunnerTool(name)
		// LookPath can find a relative PATH entry, including the current directory.
		if err != nil || !absoluteRunnerPath(resolved) {
			return reject()
		}
		name = resolved
	}
	if !allowed {
		return reject()
	}
	approvedEnv := sanitizedRunnerEnv(env)
	if installer {
		approvedEnv = sanitizedInstallerEnv(env)
	}
	return approvedRunnerCommand{path: name, args: slices.Clone(args), env: approvedEnv, dir: dir}, nil
}

func validRunnerApplicationEnv(env []string) bool {
	for _, entry := range env {
		name, _, ok := strings.Cut(entry, "=")
		upper := strings.ToUpper(name)
		if !ok || !runnerEnvName.MatchString(name) ||
			strings.HasPrefix(upper, "HARNESS_") || strings.HasPrefix(upper, "PYTHON") ||
			strings.HasPrefix(upper, "LD_") || strings.HasPrefix(upper, "DYLD_") {
			return false
		}
	}
	return true
}

const (
	runnerOutputCaptureLimit = 4 << 20
	runnerOutputTruncated    = "\n[runner output truncated; 4194304-byte capture limit reached]\n"
)

type boundedOutputCapture struct {
	buffer    bytes.Buffer
	truncated bool
}

// Write reports the full input length even after the cap so exec keeps draining child pipes.
func (capture *boundedOutputCapture) Write(data []byte) (int, error) {
	written := len(data)
	remaining := runnerOutputCaptureLimit - capture.buffer.Len()
	if len(data) > remaining {
		data = data[:remaining]
		capture.truncated = true
	}
	_, _ = capture.buffer.Write(data)
	return written, nil
}

func (capture *boundedOutputCapture) String() string {
	if capture.truncated {
		return capture.buffer.String() + runnerOutputTruncated
	}
	return capture.buffer.String()
}

func (approved approvedRunnerCommand) execute(ctx context.Context) (CommandResult, error) {
	if ctx == nil {
		ctx = context.Background()
	}
	if cause := context.Cause(ctx); cause != nil {
		return CommandResult{}, cause
	}
	var stdout, stderr boundedOutputCapture
	cmd := &exec.Cmd{
		Path: approved.path, Args: append([]string{approved.path}, approved.args...),
		Env: approved.env, Dir: approved.dir, Stdout: &stdout, Stderr: &stderr,
		WaitDelay: 500 * time.Millisecond,
	}
	if err := cmd.Start(); err != nil {
		if cause := context.Cause(ctx); cause != nil {
			return CommandResult{}, cause
		}
		return CommandResult{}, err
	}
	finished, supervised := make(chan struct{}), make(chan struct{})
	go func() {
		defer close(supervised)
		select {
		case <-ctx.Done():
			_ = cmd.Process.Kill()
		case <-finished:
		}
	}()
	err := cmd.Wait()
	close(finished)
	<-supervised
	result := CommandResult{Stdout: stdout.String(), Stderr: stderr.String()}
	if exit, ok := err.(*exec.ExitError); ok {
		result.Code = exit.ExitCode()
		err = nil
	}
	if cause := context.Cause(ctx); cause != nil {
		return result, cause
	}
	return result, err
}

func sanitizedRunnerEnv(extra []string) []string {
	// The pinned runner binaries use absolute paths, so they don't need the
	// caller's PATH, HOME, or provider environment to start.
	env := []string{"PYTHON_DOTENV_DISABLED=1"}
	for _, name := range []string{"SYSTEMROOT", "WINDIR", "TEMP", "TMP", "TMPDIR", "LANG", "LC_ALL", "LC_CTYPE"} {
		if value, ok := os.LookupEnv(name); ok {
			env = append(env, name+"="+value)
		}
	}
	return append(env, extra...)
}

func installerEnvironmentNames() []string {
	names := []string{
		"SYSTEMROOT", "WINDIR", "TEMP", "TMP", "TMPDIR", "LANG", "LC_ALL", "LC_CTYPE",
		"PATH", "HOME", "HTTP_PROXY", "HTTPS_PROXY", "NO_PROXY", "SSL_CERT_FILE",
		"http_proxy", "https_proxy", "no_proxy", "ssl_cert_file",
	}
	if runtime.GOOS == "windows" {
		names = append(names, "USERPROFILE")
	}
	return names
}

func sanitizedInstallerEnv(extra []string) []string {
	env := []string{"PYTHON_DOTENV_DISABLED=1"}
	seen := make(map[string]struct{})
	for _, name := range installerEnvironmentNames() {
		canonical := name
		if runtime.GOOS == "windows" {
			canonical = strings.ToUpper(name)
		}
		if _, ok := seen[canonical]; ok {
			continue
		}
		value, ok := os.LookupEnv(name)
		if !ok {
			continue
		}
		seen[canonical] = struct{}{}
		env = append(env, name+"="+value)
	}
	return append(env, extra...)
}
