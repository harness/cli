// Copyright © 2026 Harness Inc.
// SPDX-License-Identifier: Apache-2.0

package aievals

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"reflect"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/spf13/cobra"

	"github.com/harness/cli/v3/pkg/auth"
	"github.com/harness/cli/v3/pkg/cmdctx"
	"github.com/harness/cli/v3/pkg/config"
	"github.com/harness/cli/v3/pkg/hbase"
	"github.com/harness/cli/v3/pkg/registry"
	"github.com/harness/cli/v3/pkg/spec"
	"github.com/harness/cli/v3/pkg/specloader"
)

const agentPrivate = "private-sentinel-value"

func agentTestCtx(apiURL, format string) *cmdctx.Ctx {
	return &cmdctx.Ctx{
		Context: context.Background(),
		Auth: &auth.ResolvedAuth{
			APIUrl:    apiURL,
			AuthType:  auth.AuthTypePAT,
			PATToken:  strings.Join([]string{"pat", "account", "fixture", "fixture"}, "."),
			AccountID: "account",
			OrgID:     "profile-org",
			ProjectID: "profile-project",
			Source:    "profile:fixture",
		},
		Verb:        "execute",
		Noun:        "evaluation:sync",
		FormatFlags: cmdctx.FormatFlags{Format: format},
		FlagValues: map[string]any{
			"connector-ref": "account.connector",
			"repo":          "team/repo",
			"branch":        "feature/topic",
			"file":          "agents/agent.yaml",
		},
		ProvidedFlags: map[string]bool{},
	}
}

func TestAgentRegistrationResponseValidation(t *testing.T) {
	if _, _, _, ok := agentRegistrationCounts(map[string]any{
		"agent_name":          "agent",
		"registered_entities": []any{},
		"failed_entities":     []any{},
		"warnings":            []any{},
		"monitor_plan":        map[string]any{"status": "enrolled"},
	}); ok {
		t.Fatal("monitor_plan in response should be rejected")
	}
	registered := map[string]any{
		"entity_type": "target",
		"entity_id":   "id",
		"name":        "name",
		"file_path":   "agents/agent.yaml",
		"created":     true,
	}
	valid := map[string]any{
		"agent_name":          "agent",
		"registered_entities": []any{registered},
		"failed_entities":     []any{},
		"warnings":            []any{},
	}
	if reg, fail, warn, ok := agentRegistrationCounts(valid); !ok || reg != 1 || fail != 0 || warn != 0 {
		t.Fatalf("unexpected counts: %d %d %d %v", reg, fail, warn, ok)
	}
	for _, field := range []string{"entity_type", "entity_id", "name", "file_path"} {
		orig := registered[field]
		registered[field] = " \n"
		if _, _, _, ok := agentRegistrationCounts(valid); ok {
			t.Fatalf("invalid %s accepted", field)
		}
		registered[field] = orig
	}
}

func TestAgentRegistrationRequestAndScope(t *testing.T) {
	for _, tc := range []struct {
		org, project     string
		registerMonitors bool
	}{
		{"profile-org", "profile-project", false},
		{"override-org", "override-project", true},
	} {
		t.Run(tc.org, func(t *testing.T) {
			var calls atomic.Int32
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				calls.Add(1)
				wantPath := "/gateway/ai-evals/api/v1/orgs/" + tc.org + "/projects/" + tc.project + "/git/register-agent"
				if r.Method != http.MethodPost || r.URL.Path != wantPath || r.Header.Get("Harness-Account") != "account" {
					t.Errorf("unexpected request: %s %s", r.Method, r.URL.Path)
				}
				var body map[string]any
				if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
					t.Errorf("decode body: %v", err)
					return
				}
				source, ok := body["git_source"].(map[string]any)
				if !ok || len(body) != 2 || len(source) != 4 ||
					source["connector_ref"] != "account.connector" ||
					source["repo"] != "team/repo" ||
					source["branch"] != "feature/topic" ||
					source["file_path"] != "agents/agent.yaml" ||
					body["register_monitors"] != tc.registerMonitors {
					t.Errorf("unexpected body: %#v", body)
				}
				_, _ = io.WriteString(w, `{"agent_name":"agent","registered_entities":[{"entity_type":"target","entity_id":"id","name":"name","file_path":"file","created":true}],"failed_entities":[],"warnings":[]}`)
			}))
			defer server.Close()
			ctx := agentTestCtx(server.URL, "json")
			ctx.Auth.OrgID, ctx.Auth.ProjectID = tc.org, tc.project
			ctx.FlagValues["register-monitors"] = tc.registerMonitors
			var out bytes.Buffer
			if err := registerAgent(ctx, &out); err != nil || calls.Load() != 1 {
				t.Fatalf("registration failed: err=%v calls=%d", err, calls.Load())
			}
			var result map[string]any
			if err := json.Unmarshal(out.Bytes(), &result); err != nil || result["registered_count"] != float64(1) || result["warning_count"] != float64(0) || result["refresh_status"] != "not checked" {
				t.Fatalf("unexpected output: %v (%s)", err, out.String())
			}
			if result["scope"] != "registration and automatic monitor source tracking" {
				t.Fatalf("automatic monitor tracking not reported: %s", out.String())
			}
		})
	}
}

func TestAgentRegistrationRejectsBeforeNetwork(t *testing.T) {
	var calls atomic.Int32
	server := httptest.NewServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) { calls.Add(1) }))
	defer server.Close()
	for _, tc := range []struct {
		name string
		edit func(*cmdctx.Ctx)
		want string
	}{
		{"invalid monitor flag", func(c *cmdctx.Ctx) { c.Auth = nil; c.FlagValues["register-monitors"] = "invalid" }, "boolean"},
		{"invalid preview flag", func(c *cmdctx.Ctx) { c.Auth = nil; c.FlagValues["preview-request"] = 1 }, "boolean"},
		{"positional", func(c *cmdctx.Ctx) { c.Args = []string{agentPrivate} }, "positional"},
		{"missing account", func(c *cmdctx.Ctx) { c.Auth.AccountID = "" }, "scope"},
		{"empty explicit org", func(c *cmdctx.Ctx) { c.SetFlag("org", "") }, "scope"},
		{"empty explicit project", func(c *cmdctx.Ctx) { c.SetFlag("project", "") }, "scope"},
		{"empty explicit profile", func(c *cmdctx.Ctx) { c.SetFlag("profile", "") }, "scope"},
		{"unsafe org", func(c *cmdctx.Ctx) { c.Auth.OrgID = "../org" }, "scope"},
		{"empty connector", func(c *cmdctx.Ctx) { c.FlagValues["connector-ref"] = "" }, "valid Git"},
		{"unsafe repo", func(c *cmdctx.Ctx) { c.FlagValues["repo"] = "repo\n" + agentPrivate }, "valid Git"},
		{"unsafe branch", func(c *cmdctx.Ctx) { c.FlagValues["branch"] = "feature/../bad" }, "valid Git"},
		{"absolute path", func(c *cmdctx.Ctx) { c.FlagValues["file"] = "/" + agentPrivate }, "valid Git"},
		{"escaping path", func(c *cmdctx.Ctx) { c.FlagValues["file"] = "agents/../../" + agentPrivate }, "valid Git"},
		{"windows path", func(c *cmdctx.Ctx) { c.FlagValues["file"] = `C:\secret` }, "valid Git"},
		{"raw", func(c *cmdctx.Ctx) { c.FormatFlags.Raw = true }, "text or JSON"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ctx := agentTestCtx(server.URL, "text")
			tc.edit(ctx)
			var out bytes.Buffer
			err := registerAgent(ctx, &out)
			if err == nil || !strings.Contains(err.Error(), tc.want) || strings.Contains(err.Error(), agentPrivate) || out.Len() != 0 {
				t.Fatalf("unexpected validation result: %v", err)
			}
		})
	}
	ctx := agentTestCtx(server.URL, "text")
	ctx.FlagValues["preview-request"] = true
	ctx.FlagValues["file"] = agentPrivate
	var out bytes.Buffer
	if err := registerAgent(ctx, &out); err != nil || strings.Contains(out.String(), agentPrivate) || !strings.Contains(out.String(), "preview") {
		t.Fatalf("preview failed or leaked: err=%v out=%s", err, out.String())
	}
	if calls.Load() != 0 {
		t.Fatalf("expected 0 network calls, got %d", calls.Load())
	}
}

func TestAgentRegistrationMonitorEnrollmentOutcomes(t *testing.T) {
	var calls atomic.Int32
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls.Add(1)
		w.WriteHeader(http.StatusServiceUnavailable)
		_, _ = io.WriteString(w, agentPrivate)
	}))
	defer server.Close()
	for _, format := range []string{"text", "json"} {
		ctx := agentTestCtx(server.URL, format)
		ctx.FlagValues["register-monitors"] = true
		ctx.FlagValues["preview-request"] = true
		var out bytes.Buffer
		before := calls.Load()
		if err := registerAgent(ctx, &out); err != nil || !strings.Contains(out.String(), "tracking is automatic on registration") || calls.Load() != before {
			t.Fatalf("unexpected preview: %v %s", err, out.String())
		}
		ctx.FlagValues["preview-request"] = false
		out.Reset()
		err := registerAgent(ctx, &out)
		if err == nil || !strings.Contains(err.Error(), "outcome unknown") || !strings.Contains(err.Error(), "tracking is automatic on registration") || !strings.Contains(err.Error(), "refresh status was not checked") || strings.Contains(err.Error(), agentPrivate) || out.Len() != 0 {
			t.Fatalf("unexpected enrollment failure: %v", err)
		}
	}
	if calls.Load() != 2 {
		t.Fatalf("unexpected requests: %d", calls.Load())
	}
}

func TestAgentRegistrationCommandProfileAndScope(t *testing.T) {
	t.Setenv(hbase.EnvCLIHome, t.TempDir())
	t.Setenv(hbase.EnvProfile, "")
	t.Setenv("HARNESS_TELEMETRY_DISABLED", "1")
	var paths []string
	var enrollment []bool
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		paths = append(paths, r.URL.Path)
		var body struct {
			RegisterMonitors bool `json:"register_monitors"`
		}
		if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
			t.Errorf("decode request: %v", err)
		}
		enrollment = append(enrollment, body.RegisterMonitors)
		_, _ = io.WriteString(w, `{"agent_name":"agent","registered_entities":[{"entity_type":"target","entity_id":"id","name":"name","file_path":"file","created":true}],"failed_entities":[],"warnings":[]}`)
	}))
	defer server.Close()
	if err := config.SaveConfig(&config.Config{Profiles: map[string]*config.Profile{
		"selected": {APIUrl: server.URL, AccountID: "account", OrgID: "profile-org", ProjectID: "profile-project"},
	}}); err != nil {
		t.Fatal(err)
	}
	if err := auth.SetCredential("selected", strings.Join([]string{"pat", "account", "fixture", "fixture"}, ".")); err != nil {
		t.Fatal(err)
	}
	data, err := spec.Read("aievals.spec.yaml")
	if err != nil {
		t.Fatal(err)
	}
	makeRoot := func() *cobra.Command {
		reg := registry.New()
		if _, err := specloader.LoadSpecBytes(reg, "aievals.spec.yaml", data, true); err != nil {
			t.Fatal(err)
		}
		ModuleInit(reg.Module("aievals"))
		root := &cobra.Command{Use: "harness", SilenceErrors: true, SilenceUsage: true}
		root.PersistentFlags().Float64("timeout", 0, "")
		reg.AttachGlobalAuthFlags(root)
		root.AddCommand(reg.BuildCommands()...)
		return root
	}
	base := []string{"execute", "evaluation:sync", "--profile", "selected", "--connector-ref", "connector", "--repo", "repo", "--branch", "feature/topic", "--file", "remote-only/agent.yaml"}
	for _, extra := range [][]string{nil, {"--org", "override-org", "--project", "override-project"}} {
		root := makeRoot()
		root.SetArgs(append(append([]string{}, base...), extra...))
		if err := root.Execute(); err != nil {
			t.Fatalf("registration command failed: %v", err)
		}
	}
	if len(paths) != 2 || !strings.Contains(paths[0], "/orgs/profile-org/projects/profile-project/") || !strings.Contains(paths[1], "/orgs/override-org/projects/override-project/") {
		t.Fatalf("unexpected paths: %v", paths)
	}
	root := makeRoot()
	root.SetArgs(append(append([]string{}, base...), "--register-monitors=true"))
	if err := root.Execute(); err != nil || len(paths) != 3 || !reflect.DeepEqual(enrollment, []bool{false, false, true}) {
		t.Fatalf("monitor enrollment command failed: %v; enrollment=%v", err, enrollment)
	}
}

func TestAgentRegistrationExplicitOverrides(t *testing.T) {
	t.Setenv(hbase.EnvCLIHome, t.TempDir())
	t.Setenv(hbase.EnvProfile, "")
	var originalCalls, selectedCalls atomic.Int32
	original := httptest.NewServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) { originalCalls.Add(1) }))
	defer original.Close()
	selected := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		selectedCalls.Add(1)
		if r.URL.Path != "/gateway/ai-evals/api/v1/orgs/override-org/projects/override-project/git/register-agent" {
			t.Errorf("unexpected path: %s", r.URL.Path)
		}
		_, _ = io.WriteString(w, `{"agent_name":"agent","registered_entities":[{"entity_type":"target","entity_id":"id","name":"name","file_path":"file#agent","created":false}],"failed_entities":[],"warnings":[]}`)
	}))
	defer selected.Close()
	if err := config.SaveConfig(&config.Config{Profiles: map[string]*config.Profile{
		"selected": {APIUrl: selected.URL, AccountID: "account", OrgID: "profile-org", ProjectID: "profile-project"},
	}}); err != nil {
		t.Fatal(err)
	}
	if err := auth.SetCredential("selected", strings.Join([]string{"pat", "account", "fixture", "fixture"}, ".")); err != nil {
		t.Fatal(err)
	}
	for _, profile := range []string{"", "selected"} {
		ctx := agentTestCtx(selected.URL, "json")
		if profile != "" {
			ctx.Auth.APIUrl = original.URL
		}
		before := *ctx.Auth
		ctx.FlagValues["profile"], ctx.FlagValues["org"], ctx.FlagValues["project"] = profile, "override-org", "override-project"
		var out bytes.Buffer
		if err := registerAgent(ctx, &out); err != nil || !reflect.DeepEqual(*ctx.Auth, before) {
			t.Fatalf("override failed or mutated original auth: %v", err)
		}
	}
	if originalCalls.Load() != 0 || selectedCalls.Load() != 2 {
		t.Fatalf("unexpected call counts: original=%d selected=%d", originalCalls.Load(), selectedCalls.Load())
	}
}
