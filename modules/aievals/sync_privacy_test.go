// Copyright © 2026 Harness Inc.
// SPDX-License-Identifier: Apache-2.0

package aievals

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/harness/cli/v3/pkg/auth"
	"github.com/harness/cli/v3/pkg/hbase"
	"github.com/harness/cli/v3/pkg/hlog"
	"github.com/harness/cli/v3/pkg/registry"
	"github.com/harness/cli/v3/pkg/spec"
	"github.com/harness/cli/v3/pkg/specloader"
	"github.com/harness/cli/v3/pkg/telemetry"
	"github.com/spf13/cobra"
)

func TestAgentRegistrationSensitiveTransport(t *testing.T) {
	for _, status := range []int{http.StatusTemporaryRedirect, http.StatusPermanentRedirect} {
		t.Run(fmt.Sprint(status), func(t *testing.T) {
			var redirected atomic.Int32
			target := httptest.NewServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) { redirected.Add(1) }))
			defer target.Close()
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				w.Header().Set("Location", target.URL+"/"+agentPrivate)
				w.WriteHeader(status)
				_, _ = io.WriteString(w, agentPrivate)
			}))
			defer server.Close()
			var out bytes.Buffer
			err := registerAgent(agentTestCtx(server.URL, "json"), &out)
			if err == nil || err.Error() != agentOutcomeUnknown || redirected.Load() != 0 || out.Len() != 0 {
				t.Fatalf("redirect was not rejected safely: %v, redirects=%d", err, redirected.Load())
			}
		})
	}
	var calls atomic.Int32
	server := httptest.NewServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) { calls.Add(1) }))
	defer server.Close()
	for _, tc := range []struct {
		registerMonitors bool
		monitorStatus    string
	}{
		{false, "Monitor source tracking is automatic on registration"},
		{true, "Monitor source tracking is automatic on registration"},
	} {
		t.Run(fmt.Sprintf("register-monitors=%t", tc.registerMonitors), func(t *testing.T) {
			ctx := agentTestCtx(server.URL, "text")
			ctx.Auth.Source, ctx.Auth.AuthType, ctx.Auth.SSOToken = "profile:fixture", auth.AuthTypeSSO, agentPrivate
			ctx.FlagValues["register-monitors"] = tc.registerMonitors
			var out bytes.Buffer
			err := registerAgent(ctx, &out)
			want := "Registration was not sent; refresh credentials first. " + tc.monitorStatus + "; refresh status was not checked."
			if err == nil || err.Error() != want || out.Len() != 0 || calls.Load() != 0 {
				t.Fatalf("SSO refresh error = %v, output=%q, calls=%d; want %q", err, out.String(), calls.Load(), want)
			}
		})
	}
}

func TestAgentRegistrationPrivateResults(t *testing.T) {
	registered := `{"entity_type":"target","entity_id":"` + agentPrivate + `","name":"` + agentPrivate + `","file_path":"` + agentPrivate + `","created":true}`
	failed := `{"entity_type":"eval","file_path":"` + agentPrivate + `","reason":"` + agentPrivate + `"}`
	for _, tc := range []struct {
		name, response, want string
		status               int
		wantError            bool
	}{
		{"success", `{"agent_name":"agent","registered_entities":[` + registered + `],"failed_entities":[],"warnings":["` + agentPrivate + `"]}`, "registered", 200, false},
		{"partial", `{"agent_name":"agent","registered_entities":[` + registered + `],"failed_entities":[` + failed + `],"warnings":[]}`, "partial_failure", 200, true},
		{"total", `{"agent_name":"agent","registered_entities":[],"failed_entities":[` + failed + `],"warnings":[]}`, "total_failure", 200, true},
		{"malformed", `{"agent_name":"` + agentPrivate, "unknown", 200, true},
		{"empty", `{"agent_name":"agent","registered_entities":[],"failed_entities":[],"warnings":[]}`, "unknown", 200, true},
		{"monitor plan", `{"agent_name":"agent","registered_entities":[` + registered + `],"failed_entities":[],"warnings":[],"monitor_plan":{}}`, "unknown", 200, true},
		{"rejected", agentPrivate, "failed", 403, true},
		{"server error", agentPrivate, "unknown", 500, true},
		{"timeout", agentPrivate, "unknown", 408, true},
	} {
		for _, format := range []string{"text", "json"} {
			t.Run(tc.name+"/"+format, func(t *testing.T) {
				server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
					w.WriteHeader(tc.status)
					_, _ = io.WriteString(w, tc.response)
				}))
				defer server.Close()
				var out bytes.Buffer
				err := registerAgent(agentTestCtx(server.URL, format), &out)
				visible := out.String()
				if err != nil {
					visible += err.Error()
				}
				if (err != nil) != tc.wantError || strings.Contains(visible, agentPrivate) || !strings.Contains(strings.ToLower(visible), tc.want) {
					t.Fatalf("unexpected or unsafe result: %s", visible)
				}
				if out.Len() > 0 && format == "json" && !json.Valid(out.Bytes()) {
					t.Fatal("invalid JSON")
				}
			})
		}
	}
}

type agentTelemetryBackend struct{ intents, errors int }

func (b *agentTelemetryBackend) RecordIntent(telemetry.CommandIntent) { b.intents++ }
func (b *agentTelemetryBackend) RecordError(telemetry.CommandError)   { b.errors++ }
func (*agentTelemetryBackend) RecordInstall(telemetry.InstallEvent)   {}

func TestAgentRegistrationCommandTelemetryAndDebugPrivacy(t *testing.T) {
	logPath := os.Getenv("AGENT_PRIVACY_LOG")
	if logPath == "" {
		logPath = filepath.Join(t.TempDir(), "debug.log")
		cmd := exec.Command(os.Args[0], "-test.run=^TestAgentRegistrationCommandTelemetryAndDebugPrivacy$")
		cmd.Env = append(os.Environ(), "AGENT_PRIVACY_LOG="+logPath)
		output, err := cmd.CombinedOutput()
		if err != nil || strings.Contains(string(output), agentPrivate) {
			t.Fatalf("privacy subprocess failed: %s", output)
		}
		data, err := os.ReadFile(logPath)
		if err != nil || strings.Contains(string(data), agentPrivate) || strings.Contains(string(data), "telemetry:") {
			t.Fatal("debug log exposed private content or telemetry")
		}
		return
	}
	t.Setenv(hbase.EnvCLIHome, t.TempDir())
	t.Setenv(hbase.EnvNoTelemetry, "")
	t.Setenv(hbase.EnvProfile, "env")
	t.Setenv(hbase.EnvAPIKey, strings.Join([]string{"pat", "account", "fixture", "fixture"}, "."))
	t.Setenv(hbase.EnvAccount, "account")
	t.Setenv(hbase.EnvOrg, "org")
	t.Setenv(hbase.EnvProject, "project")
	hlog.SetDebugFile(logPath)
	backend := &agentTelemetryBackend{}
	telemetry.SetDisabled(false)
	telemetry.SetBackend(backend)
	defer telemetry.SetBackend(nil)
	var calls atomic.Int32
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls.Add(1)
		w.Header().Set("X-Harness-Trace-Id", agentPrivate)
		_, _ = io.WriteString(w, `{"agent_name":"`+agentPrivate+`","registered_entities":[{"entity_type":"target","entity_id":"id","name":"name","file_path":"file","created":true}],"failed_entities":[],"warnings":[]}`)
	}))
	defer server.Close()
	t.Setenv(hbase.EnvAPIURL, server.URL+"/"+agentPrivate)
	data, err := spec.Read("aievals.spec.yaml")
	if err != nil {
		t.Fatal(err)
	}
	for _, extra := range [][]string{nil, {"--preview-request"}, {"--register-monitors=true"}} {
		reg := registry.New()
		if _, err := specloader.LoadSpecBytes(reg, "aievals.spec.yaml", data, true); err != nil {
			t.Fatal(err)
		}
		ModuleInit(reg.Module("aievals"))
		root := &cobra.Command{Use: "harness", SilenceErrors: true, SilenceUsage: true}
		root.PersistentFlags().Float64("timeout", 0, "")
		reg.AttachGlobalAuthFlags(root)
		root.AddCommand(reg.BuildCommands()...)
		root.SetArgs(append([]string{"execute", "evaluation:sync", "--connector-ref", agentPrivate, "--repo", agentPrivate, "--branch", "feature", "--file", agentPrivate}, extra...))
		err := root.Execute()
		if err != nil || backend.intents != 0 || backend.errors != 0 {
			t.Fatal("command failed or emitted telemetry")
		}
	}
	if calls.Load() != 2 {
		t.Fatalf("unexpected requests: %d", calls.Load())
	}
}

func TestAgentRegistrationPackagedBinaryPrivacy(t *testing.T) {
	if testing.Short() {
		t.Skip("packaged binary test requires a build")
	}
	if _, err := exec.LookPath("go"); err != nil {
		t.Skip("Go toolchain unavailable")
	}
	binary := filepath.Join(t.TempDir(), "harness")
	build := exec.Command("go", "build", "-o", binary, "./cmd/harness")
	build.Dir = "../.."
	if output, err := build.CombinedOutput(); err != nil {
		t.Fatalf("build failed: %s", output)
	}
	var calls atomic.Int32
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls.Add(1)
		var body struct {
			GitSource struct {
				FilePath string `json:"file_path"`
			} `json:"git_source"`
			RegisterMonitors bool `json:"register_monitors"`
		}
		if json.NewDecoder(r.Body).Decode(&body) != nil || body.GitSource.FilePath != agentPrivate || body.RegisterMonitors {
			t.Error("unexpected registration body")
		}
		w.Header().Set("X-Harness-Trace-Id", agentPrivate)
		_, _ = io.WriteString(w, `{"agent_name":"`+agentPrivate+`","registered_entities":[{"entity_type":"target","entity_id":"id","name":"name","file_path":"file","created":true}],"failed_entities":[],"warnings":["`+agentPrivate+`"]}`)
	}))
	defer server.Close()
	home := t.TempDir()
	for _, preview := range []bool{false, true} {
		args := []string{"--debug", "execute", "evaluation:sync", "--connector-ref", agentPrivate, "--repo", agentPrivate, "--branch", "feature", "--file", agentPrivate, "--format", "json"}
		if preview {
			args = append(args, "--preview-request")
		}
		cmd := exec.Command(binary, args...)
		cmd.Env = append(os.Environ(), hbase.EnvCLIHome+"="+home, hbase.EnvEnabledModules+"=aievals", hbase.EnvNoUpdateCheck+"=1", hbase.EnvNoTelemetry+"=", hbase.EnvProfile+"=env", hbase.EnvAPIKey+"="+strings.Join([]string{"pat", "account", "fixture", "fixture"}, "."), hbase.EnvAccount+"=account", hbase.EnvOrg+"=org", hbase.EnvProject+"=project", hbase.EnvAPIURL+"="+server.URL+"/"+agentPrivate)
		output, err := cmd.CombinedOutput()
		if err != nil || strings.Contains(string(output), agentPrivate) || strings.Contains(string(output), "telemetry:") || !strings.Contains(string(output), `"status":`) {
			t.Fatalf("packaged command failed or leaked: preview=%t error=%v output=%s", preview, err, output)
		}
	}
	if calls.Load() != 1 {
		t.Fatalf("unexpected requests: %d", calls.Load())
	}
}
