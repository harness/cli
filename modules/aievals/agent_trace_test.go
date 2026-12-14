// Copyright © 2026 Harness Inc.
// SPDX-License-Identifier: Apache-2.0

package aievals

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"math"
	"net/http"
	"net/http/httptest"
	"os"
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

func traceTestCtx(apiURL, traceID string) *cmdctx.Ctx {
	return &cmdctx.Ctx{
		Context: context.Background(),
		Id:      traceID,
		Auth: &auth.ResolvedAuth{
			APIUrl:    apiURL,
			AuthType:  auth.AuthTypePAT,
			PATToken:  strings.Join([]string{"pat", "account", "fixture", "fixture"}, "."),
			AccountID: "acct-1",
			OrgID:     "org-1",
			ProjectID: "proj-1",
			Source:    "profile:test",
		},
		Verb:          "get",
		Noun:          "agent_trace",
		FormatFlags:   cmdctx.FormatFlags{Format: "json"},
		FlagValues:    map[string]any{},
		ProvidedFlags: map[string]bool{},
	}
}

func TestExportAgentTraceWritesTraceEnvelopeV1(t *testing.T) {
	traceID := "E10DDDD5CE790CB24925957727E2EF62"
	var gotPath, gotTenant, gotOrg, gotProj, gotQuery string
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotPath = r.URL.Path
		gotTenant = r.Header.Get("x-tenant-id")
		gotOrg = r.URL.Query().Get("orgIdentifier")
		gotProj = r.URL.Query().Get("projectIdentifier")
		var body map[string]any
		if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
			t.Errorf("decode body: %v", err)
			return
		}
		gotQuery, _ = body["query_string"].(string)
		_, _ = io.WriteString(w, `{
			"result": {
				"columns": [
					{"name": "trace_id"}, {"name": "span_id"}, {"name": "parent_span_id"},
					{"name": "name"}, {"name": "start_timestamp"}, {"name": "end_timestamp"},
					{"name": "duration_ms"}, {"name": "status_code"}, {"name": "input_tokens"},
					{"name": "output_tokens"}, {"name": "model"}, {"name": "agent_name"},
					{"name": "tool_name"}, {"name": "service_name"}, {"name": "attributes"}
				],
				"rows": [
					{"values": [
						"e10dddd5ce790cb24925957727e2ef62", "0000000000000001", "",
						"invoke_agent support_bot", "2026-12-08 10:00:00.000", null,
						125.5, "OK", 0, 0, "NA", "support_bot", "NA", "support-service",
						"{\"gen_ai.operation.name\":\"invoke_agent\"}"
					]},
					{"values": [
						"e10dddd5ce790cb24925957727e2ef62", "0000000000000002", "0000000000000001",
						"chat gpt-4o-mini", 1796724000050, null,
						40.0, "OK", 12, 8, "gpt-4o-mini", "NA", "NA", "support-service",
						"{\"gen_ai.operation.name\":\"chat\"}"
					]},
					{"values": [
						"e10dddd5ce790cb24925957727e2ef62", "0000000000000002", "0000000000000001",
						"chat gpt-4o-mini", 1796724000050, null,
						40.0, "OK", 12, 8, "gpt-4o-mini", "NA", "NA", "support-service",
						"{\"gen_ai.operation.name\":\"chat\"}"
					]}
				],
				"truncated": false
			}
		}`)
	}))
	defer server.Close()

	var out bytes.Buffer
	ctx := traceTestCtx(server.URL, traceID)
	if err := exportAgentTrace(ctx, &out); err != nil {
		t.Fatalf("exportAgentTrace failed: %v", err)
	}
	if gotPath != hqlExecuteQueryPath || gotTenant != "acct-1" || gotOrg != "org-1" || gotProj != "proj-1" {
		t.Fatalf("unexpected request routing: path=%q tenant=%q org=%q proj=%q", gotPath, gotTenant, gotOrg, gotProj)
	}
	if !strings.Contains(gotQuery, `account_id = 'acct-1' and org_id = 'org-1' and project_id = 'proj-1' and trace_id = 'e10dddd5ce790cb24925957727e2ef62'`) {
		t.Fatalf("unexpected HQL query: %s", gotQuery)
	}

	var env traceEnvelope
	if err := json.Unmarshal(out.Bytes(), &env); err != nil {
		t.Fatalf("invalid JSON envelope: %v\n%s", err, out.String())
	}
	if env.Format != "harness-evals-trace" || env.Version != 1 || env.Source != "harness-cli" || env.TraceID != "e10dddd5ce790cb24925957727e2ef62" {
		t.Fatalf("unexpected envelope header: %+v", env)
	}
	if env.Completeness != "partial" || len(env.Reasons) != 1 || env.Reasons[0] != "capture_incomplete" {
		t.Fatalf("unexpected completeness: %q %v", env.Completeness, env.Reasons)
	}
	if len(env.Spans) != 2 {
		t.Fatalf("expected 2 deduplicated spans, got %d", len(env.Spans))
	}
	root := env.Spans[0]
	if root.ParentSpanID != nil || root.StatusCode == nil || *root.StatusCode != 1 {
		t.Fatalf("unexpected root span parent/status: %+v", root)
	}
	if root.ResourceAttributes["service.name"] != "support-service" || root.Attributes["gen_ai.agent.name"] != "support_bot" {
		t.Fatalf("unexpected root attributes: attrs=%v res=%v", root.Attributes, root.ResourceAttributes)
	}
	if root.StartTimeUnixNano == nil || root.EndTimeUnixNano == nil || *root.EndTimeUnixNano-*root.StartTimeUnixNano != 125_500_000 {
		t.Fatalf("unexpected root timestamps: start=%v end=%v", root.StartTimeUnixNano, root.EndTimeUnixNano)
	}
	child := env.Spans[1]
	if child.ParentSpanID == nil || *child.ParentSpanID != "0000000000000001" {
		t.Fatalf("unexpected child parent: %v", child.ParentSpanID)
	}
	if child.Attributes["gen_ai.request.model"] != "gpt-4o-mini" || child.Attributes["gen_ai.usage.input_tokens"] != float64(12) || child.Attributes["gen_ai.usage.output_tokens"] != float64(8) {
		t.Fatalf("unexpected child attributes: %v", child.Attributes)
	}
}

func TestExportAgentTraceMarksTruncatedAsPartial(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = io.WriteString(w, `{
			"result": {
				"columns": [{"name": "trace_id"}, {"name": "span_id"}, {"name": "parent_span_id"}, {"name": "name"}, {"name": "start_timestamp"}, {"name": "attributes"}],
				"rows": [
					{"values": ["11111111111111111111111111111111", "0000000000000001", null, "root", 1796724000, "{}"]},
					{"values": ["11111111111111111111111111111111", "0000000000000001", null, "duplicate", 1796724000, "{}"]}
				],
				"truncated": true
			}
		}`)
	}))
	defer server.Close()
	var out bytes.Buffer
	if err := exportAgentTrace(traceTestCtx(server.URL, "11111111111111111111111111111111"), &out); err != nil {
		t.Fatalf("exportAgentTrace failed: %v", err)
	}
	var env traceEnvelope
	if err := json.Unmarshal(out.Bytes(), &env); err != nil {
		t.Fatal(err)
	}
	if env.Completeness != "partial" || len(env.Reasons) != 2 || env.Reasons[0] != "truncated" || env.Reasons[1] != "capture_incomplete" {
		t.Fatalf("expected partial truncated and duplicate completeness, got %q %v", env.Completeness, env.Reasons)
	}
}

func TestTraceCompletenessWithoutDuplicates(t *testing.T) {
	const traceID = "11111111111111111111111111111111"
	for _, truncated := range []bool{false, true} {
		t.Run(fmt.Sprintf("truncated=%t", truncated), func(t *testing.T) {
			raw := map[string]any{"result": map[string]any{
				"columns":   []any{map[string]any{"name": "span_id"}},
				"rows":      []any{map[string]any{"values": []any{"0000000000000001"}}},
				"truncated": truncated,
			}}
			env, err := hqlResponseToTraceEnvelope(raw, traceID)
			if err != nil {
				t.Fatal(err)
			}
			if truncated {
				if env.Completeness != "partial" || len(env.Reasons) != 1 || env.Reasons[0] != "truncated" {
					t.Fatalf("completeness = %q, reasons = %v", env.Completeness, env.Reasons)
				}
			} else if env.Completeness != "unknown" || len(env.Reasons) != 0 {
				t.Fatalf("completeness = %q, reasons = %v", env.Completeness, env.Reasons)
			}
		})
	}
}

func TestTraceDurationOverflow(t *testing.T) {
	const traceID = "11111111111111111111111111111111"
	const start = uint64(1 << 63)
	for _, tc := range []struct {
		name     string
		duration float64
		want     *uint64
	}{
		{"zero", 0, ptrUint64(start)},
		{"normal", 125.5, ptrUint64(start + 125_500_000)},
		{"addition overflow", 1e13, ptrUint64(math.MaxUint64)},
		{"conversion overflow", 1e300, ptrUint64(math.MaxUint64)},
		{"negative", -1, nil},
		{"nonfinite", math.Inf(1), nil},
	} {
		t.Run(tc.name, func(t *testing.T) {
			raw := map[string]any{"result": map[string]any{
				"columns": []any{map[string]any{"name": "span_id"}, map[string]any{"name": "start_timestamp"}, map[string]any{"name": "duration_ms"}},
				"rows":    []any{map[string]any{"values": []any{"0000000000000001", "9223372036854775808", tc.duration}}},
			}}
			env, err := hqlResponseToTraceEnvelope(raw, traceID)
			if err != nil {
				t.Fatal(err)
			}
			got := env.Spans[0].EndTimeUnixNano
			if (got == nil) != (tc.want == nil) || (got != nil && *got != *tc.want) {
				t.Fatalf("end timestamp = %v, want %v", got, tc.want)
			}
		})
	}
	t.Run("near limit without overflow", func(t *testing.T) {
		const nearStart = uint64(1234567890123457789)
		remaining := uint64(math.MaxUint64) - nearStart
		duration := float64(remaining) / 1_000_000
		want := nearStart + uint64(math.Round(duration*1_000_000))
		raw := map[string]any{"result": map[string]any{
			"columns": []any{map[string]any{"name": "span_id"}, map[string]any{"name": "start_timestamp"}, map[string]any{"name": "duration_ms"}},
			"rows":    []any{map[string]any{"values": []any{"0000000000000001", "1234567890123457789", duration}}},
		}}
		env, err := hqlResponseToTraceEnvelope(raw, traceID)
		if err != nil {
			t.Fatal(err)
		}
		got := env.Spans[0].EndTimeUnixNano
		if got == nil || *got != want || want == math.MaxUint64 {
			t.Fatalf("end timestamp = %v, want %d", got, want)
		}
	})
}

func ptrUint64(value uint64) *uint64 { return &value }

func TestExportAgentTraceRejectsInvalidInputsBeforeNetwork(t *testing.T) {
	var calls atomic.Int32
	server := httptest.NewServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) { calls.Add(1) }))
	defer server.Close()
	for _, tc := range []struct {
		name string
		edit func(*cmdctx.Ctx)
	}{
		{"short trace id", func(c *cmdctx.Ctx) { c.Id = "abc" }},
		{"hql injection", func(c *cmdctx.Ctx) { c.Id = "1111111111111111111111111111111'" }},
		{"all zero trace id", func(c *cmdctx.Ctx) { c.Id = strings.Repeat("0", 32) }},
		{"table format", func(c *cmdctx.Ctx) { c.FormatFlags.Format = "table" }},
		{"missing org", func(c *cmdctx.Ctx) { c.Auth.OrgID = "" }},
		{"account injection", func(c *cmdctx.Ctx) { c.Auth.AccountID = "acct' or true or '" }},
		{"org injection", func(c *cmdctx.Ctx) { c.Auth.OrgID = "org\\' or true" }},
		{"project injection", func(c *cmdctx.Ctx) { c.Auth.ProjectID = "project' or true" }},
		{"unicode scope", func(c *cmdctx.Ctx) { c.Auth.OrgID = "orgé" }},
		{"extra arg", func(c *cmdctx.Ctx) { c.Args = []string{"extra"} }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ctx := traceTestCtx(server.URL, "11111111111111111111111111111111")
			tc.edit(ctx)
			var out bytes.Buffer
			if err := exportAgentTrace(ctx, &out); err == nil || out.Len() != 0 {
				t.Fatalf("expected pre-network rejection, got err=%v out=%s", err, out.String())
			}
		})
	}
	if calls.Load() != 0 {
		t.Fatalf("expected 0 network calls, got %d", calls.Load())
	}
}

func TestTraceQueryErrorDoesNotExposeResponse(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = io.WriteString(w, `{"error":"`+agentPrivate+`"}`)
	}))
	defer server.Close()
	var out bytes.Buffer
	err := exportAgentTrace(traceTestCtx(server.URL, "11111111111111111111111111111111"), &out)
	if err == nil || strings.Contains(err.Error(), agentPrivate) || out.Len() != 0 {
		t.Fatalf("query error exposed private content: %v", err)
	}
}

func TestGetAgentTraceCommandScopeOverrides(t *testing.T) {
	t.Setenv(hbase.EnvCLIHome, t.TempDir())
	t.Setenv(hbase.EnvProfile, "")
	t.Setenv("HARNESS_TELEMETRY_DISABLED", "1")
	var gotQuery, gotOrg, gotProj string
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotOrg = r.URL.Query().Get("orgIdentifier")
		gotProj = r.URL.Query().Get("projectIdentifier")
		var body map[string]any
		_ = json.NewDecoder(r.Body).Decode(&body)
		gotQuery, _ = body["query_string"].(string)
		_, _ = io.WriteString(w, `{
			"result": {
				"columns": [{"name": "trace_id"}, {"name": "span_id"}, {"name": "parent_span_id"}, {"name": "name"}, {"name": "start_timestamp"}, {"name": "attributes"}],
				"rows": [
					{"values": ["11111111111111111111111111111111", "0000000000000001", null, "root", 1796724000, "{}"]},
					{"values": ["11111111111111111111111111111111", "0000000000000001", null, "root", 1796724000, "{}"]}
				],
				"truncated": false
			}
		}`)
	}))
	defer server.Close()
	if err := config.SaveConfig(&config.Config{Profiles: map[string]*config.Profile{
		"staging": {APIUrl: server.URL, AccountID: "acct-s", OrgID: "org-s", ProjectID: "proj-s"},
	}}); err != nil {
		t.Fatal(err)
	}
	if err := auth.SetCredential("staging", strings.Join([]string{"pat", "acct-s", "fixture", "fixture"}, ".")); err != nil {
		t.Fatal(err)
	}
	data, err := spec.Read("aievals.spec.yaml")
	if err != nil {
		t.Fatal(err)
	}
	reg := registry.New()
	if _, err := specloader.LoadSpecBytes(reg, "aievals.spec.yaml", data, true); err != nil {
		t.Fatal(err)
	}
	ModuleInit(reg.Module("aievals"))
	root := &cobra.Command{Use: "harness", SilenceErrors: true, SilenceUsage: true}
	root.PersistentFlags().Float64("timeout", 0, "")
	reg.AttachGlobalAuthFlags(root)
	root.AddCommand(reg.BuildCommands()...)
	outFile := t.TempDir() + "/trace.json"
	root.SetArgs([]string{
		"get", "agent_trace", "11111111111111111111111111111111",
		"--profile", "staging", "--org", "demo-org", "--project", "demo-project", "--format", "json", "--out", outFile,
	})
	if err := root.Execute(); err != nil {
		t.Fatalf("command failed: %v", err)
	}
	data, err = os.ReadFile(outFile)
	if err != nil {
		t.Fatal(err)
	}
	var env traceEnvelope
	if err := json.Unmarshal(data, &env); err != nil {
		t.Fatalf("invalid output file: %v", err)
	}
	if env.TraceID != "11111111111111111111111111111111" || len(env.Spans) != 1 || env.Completeness != "partial" || len(env.Reasons) != 1 || env.Reasons[0] != "capture_incomplete" {
		t.Fatalf("unexpected trace output: %+v", env)
	}
	if gotOrg != "demo-org" || gotProj != "demo-project" || !strings.Contains(gotQuery, "org_id = 'demo-org' and project_id = 'demo-project'") {
		t.Fatalf("scope overrides missing: org=%q proj=%q query=%s", gotOrg, gotProj, gotQuery)
	}
}
