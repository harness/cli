// Copyright © 2026 Harness Inc.
// SPDX-License-Identifier: Apache-2.0

package fme

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/harness/cli/v3/pkg/auth"
	"github.com/harness/cli/v3/pkg/cmdctx"
	"github.com/harness/cli/v3/pkg/hbase"
	"github.com/harness/cli/v3/pkg/registry"
	"github.com/harness/cli/v3/pkg/specloader"
)

type summaryRequest struct {
	method string
	path   string
	query  map[string][]string
}

// runExperimentSummary drives the real `get experiment:summary` spec against a stub of
// GET /fme/api/v4/experiments/{id}.
func runExperimentSummary(t *testing.T, status int, body, format string) (string, summaryRequest, error) {
	t.Helper()
	var got summaryRequest
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		got = summaryRequest{method: r.Method, path: r.URL.Path, query: r.URL.Query()}
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(status)
		fmt.Fprint(w, body)
	}))
	t.Cleanup(srv.Close)

	reg := registry.New()
	if err := specloader.LoadSpecs(reg); err != nil {
		t.Fatal(err)
	}
	cs := reg.GetSpec("get", "experiment:summary")
	if cs == nil || cs.Endpoint == nil {
		t.Fatal("get experiment:summary is not registered")
	}

	out := filepath.Join(t.TempDir(), "out")
	t.Cleanup(func() {
		if err := hbase.Cleanup(); err != nil {
			t.Error(err)
		}
	})
	ctx := &cmdctx.Ctx{
		Context: context.Background(),
		Auth: &auth.ResolvedAuth{
			APIUrl:    srv.URL,
			AccountID: "acct",
			OrgID:     "org",
			ProjectID: "proj",
			PATToken:  "pat.test",
			AuthType:  auth.AuthTypePAT,
		},
		Verb:        cs.Verb,
		VerbHandler: cs.Verb,
		Noun:        cs.FullNoun(),
		FieldsNoun:  cs.FieldsNoun,
		Id:          "exp-1",
		Resolver:    reg,
		FlagValues:  map[string]any{},
		FormatFlags: cmdctx.FormatFlags{Format: format, OutFile: out},
	}
	_, err := registry.RunEndpoint(ctx, cs.Endpoint)
	b, _ := os.ReadFile(out)
	return string(b), got, err
}

func TestExperimentSummaryRequest(t *testing.T) {
	_, req, err := runExperimentSummary(t, 200, `{"summary":{"sampleCounts":[],"calculatedAt":null}}`, "json")
	if err != nil {
		t.Fatal(err)
	}
	if req.method != "GET" || req.path != "/fme/api/v4/experiments/exp-1" {
		t.Fatalf("request = %s %s, want GET /fme/api/v4/experiments/exp-1", req.method, req.path)
	}
	for k, v := range map[string]string{
		"account_id":              "acct",
		"organization_identifier": "org",
		"project_identifier":      "proj",
	} {
		if got := req.query[k]; len(got) != 1 || got[0] != v {
			t.Fatalf("query %s = %v, want [%s] (full query %v)", k, got, v, req.query)
		}
	}
}

func TestExperimentSummaryExtractsSummaryOnly(t *testing.T) {
	body := `{"id":"exp-1","name":"checkout","status":"RUNNING","summary":{` +
		`"sampleCounts":[{"treatment":"off","count":1200,"srmState":"BALANCED"},` +
		`{"treatment":"on","count":1180,"srmState":"BALANCED"}],"calculatedAt":"2026-12-01T10:00:00Z"}}`
	out, _, err := runExperimentSummary(t, 200, body, "json")
	if err != nil {
		t.Fatal(err)
	}
	var got map[string]any
	if err := json.Unmarshal([]byte(out), &got); err != nil {
		t.Fatalf("output is not JSON: %v\n%s", err, out)
	}
	if _, leaked := got["name"]; leaked {
		t.Fatalf("experiment definition leaked into output: %s", out)
	}
	if got["calculatedAt"] != "2026-12-01T10:00:00Z" {
		t.Fatalf("calculatedAt = %v", got["calculatedAt"])
	}
	counts, _ := got["sampleCounts"].([]any)
	if len(counts) != 2 {
		t.Fatalf("sampleCounts = %v", got["sampleCounts"])
	}
	if !strings.Contains(out, `"count": 1200`) || strings.Contains(out, "e+") {
		t.Fatalf("count must print as an integer: %s", out)
	}

	text, _, err := runExperimentSummary(t, 200, body, "text")
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{"off=1200, on=1180", "off=BALANCED, on=BALANCED", "2026-12-01T10:00:00Z"} {
		if !strings.Contains(text, want) {
			t.Fatalf("text output missing %q:\n%s", want, text)
		}
	}
}

func TestExperimentSummaryNeverCalculated(t *testing.T) {
	body := `{"id":"exp-1","summary":{"sampleCounts":[` +
		`{"treatment":"off","count":0,"srmState":"INSUFFICIENT_DATA"},` +
		`{"treatment":"on","count":0,"srmState":"INSUFFICIENT_DATA"}],"calculatedAt":null}}`
	out, _, err := runExperimentSummary(t, 200, body, "json")
	if err != nil {
		t.Fatal(err)
	}
	var got struct {
		SampleCounts []struct {
			Treatment string `json:"treatment"`
			Count     int    `json:"count"`
			SrmState  string `json:"srmState"`
		} `json:"sampleCounts"`
		CalculatedAt *string `json:"calculatedAt"`
	}
	if err := json.Unmarshal([]byte(out), &got); err != nil {
		t.Fatalf("output is not JSON: %v\n%s", err, out)
	}
	if !strings.Contains(out, `"calculatedAt": null`) || got.CalculatedAt != nil {
		t.Fatalf("calculatedAt must be an explicit null: %s", out)
	}
	if len(got.SampleCounts) != 2 {
		t.Fatalf("sampleCounts = %+v", got.SampleCounts)
	}
	for _, c := range got.SampleCounts {
		if c.Count != 0 || c.SrmState != "INSUFFICIENT_DATA" {
			t.Fatalf("never-calculated treatment = %+v", c)
		}
	}

	text, _, err := runExperimentSummary(t, 200, body, "text")
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(text, "off=0, on=0") {
		t.Fatalf("text output must show zero counts:\n%s", text)
	}
}

func TestExperimentSummaryAPIErrors(t *testing.T) {
	for _, status := range []int{403, 404, 500} {
		t.Run(fmt.Sprint(status), func(t *testing.T) {
			out, _, err := runExperimentSummary(t, status, `{"code":"ERR","message":"nope"}`, "json")
			if err == nil || !strings.Contains(err.Error(), fmt.Sprint(status)) {
				t.Fatalf("err = %v, want it to mention %d", err, status)
			}
			if out != "" {
				t.Fatalf("no output expected on error, got %s", out)
			}
		})
	}
}
