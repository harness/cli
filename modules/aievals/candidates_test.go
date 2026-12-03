// Copyright © 2026 Harness Inc.
// SPDX-License-Identifier: Apache-2.0

package aievals

import (
	"encoding/json"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
)

func TestSampleCasePreservesExplicitNullContext(t *testing.T) {
	for _, tc := range []struct {
		name string
		json string
		want bool
	}{
		{name: "explicit null", json: `{"id":"case-1","input":"hello","context":null}`, want: true},
		{name: "omitted", json: `{"id":"case-1","input":"hello"}`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var item SampleCase
			if err := json.Unmarshal([]byte(tc.json), &item); err != nil {
				t.Fatal(err)
			}
			encoded, err := json.Marshal(item)
			if err != nil {
				t.Fatal(err)
			}
			var row map[string]any
			if err := json.Unmarshal(encoded, &row); err != nil {
				t.Fatal(err)
			}
			value, got := row["context"]
			if got != tc.want || (got && value != nil) {
				t.Fatalf("round-tripped context = (%v, %v), want presence %v with null", value, got, tc.want)
			}
		})
	}
}

func TestLegacyCandidateRetainsSampleFieldPresenceUntilWrite(t *testing.T) {
	for _, tc := range []struct {
		name                string
		body                string
		wantInput           string
		wantExpected        string
		wantExpectedPresent bool
	}{
		{
			name:                "input and expected",
			body:                `{"agent_id":"support","input_text":"question","expected":"answer"}`,
			wantInput:           "question",
			wantExpected:        "answer",
			wantExpectedPresent: true,
		},
		{
			name:                "explicit empty values",
			body:                `{"agent_id":"support","input_text":"","expected":""}`,
			wantExpectedPresent: true,
		},
		{
			name:      "input without expected",
			body:      `{"agent_id":"support","input_text":"question"}`,
			wantInput: "question",
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			candidate := loadCandidateTestFile(t, tc.body)
			if len(candidate.Cases) != 0 || !candidate.legacyInputTextPresent || candidate.InputText != tc.wantInput {
				t.Fatalf("loaded candidate = %+v, want deferred input_text %q", candidate, tc.wantInput)
			}
			if candidate.legacyExpectedPresent != tc.wantExpectedPresent || candidate.Expected != tc.wantExpected {
				t.Fatalf("loaded expected = (%q, present %v), want (%q, present %v)", candidate.Expected, candidate.legacyExpectedPresent, tc.wantExpected, tc.wantExpectedPresent)
			}
		})
	}
}

func TestRequestFieldOverridesTakePrecedenceOverFileDefaults(t *testing.T) {
	file := Candidate{RequestField: "text", RequestFields: "text,region"}
	for _, tc := range []struct {
		name     string
		override Candidate
		want     []string
	}{
		{name: "single override clears inherited list", override: Candidate{RequestField: "prompt"}, want: []string{"prompt"}},
		{name: "no override retains file list", want: []string{"text", "region"}},
		{name: "listed override replaces file list", override: Candidate{RequestFields: "question,locale"}, want: []string{"question", "locale"}},
		{name: "explicit list retains precedence when both are supplied", override: Candidate{RequestField: "prompt", RequestFields: "question,locale"}, want: []string{"question", "locale"}},
		{name: "unrelated override retains file list", override: Candidate{Method: "PUT"}, want: []string{"text", "region"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			candidate := file.WithOverrides(tc.override)
			if got := requestFieldList(candidate.RequestField, candidate.RequestFields); !reflect.DeepEqual(got, tc.want) {
				t.Fatalf("effective request fields = %v, want %v", got, tc.want)
			}
		})
	}
}

func TestLegacyFileOverridesApplyBeforeSampleConversion(t *testing.T) {
	body := `{"agent_id":"support","endpoint_url":"https://example.test/chat","method":"POST","request_fields":"text,region","response_path":"output.text","input_text":"file question","expected":"file answer","metrics":[{"kind":"contains","threshold":0.8}]}`
	candidate := loadCandidateTestFile(t, body).WithOverrides(Candidate{
		RequestField: "prompt",
		InputText:    "override question",
		Expected:     "override answer",
	})
	repo := t.TempDir()
	if code, err := WriteCandidate(confirmedStageOptions(t, repo, candidate)); code != 0 || err != nil {
		t.Fatalf("WriteCandidate() = (%d, %v), want legacy overrides applied", code, err)
	}
	dataset, err := os.ReadFile(filepath.Join(repo, ".harness", "evals", "datasets", "support.jsonl"))
	if err != nil {
		t.Fatal(err)
	}
	var row map[string]any
	if err := json.Unmarshal(dataset, &row); err != nil {
		t.Fatal(err)
	}
	input, ok := row["input"].(map[string]any)
	if !ok || len(input) != 1 || input["prompt"] != "override question" || row["expected"] != "override answer" {
		t.Fatalf("written case = %v, want overridden input under the selected request field and overridden expected", row)
	}
}

func TestLegacyInputTextRejectsAmbiguousRequestFields(t *testing.T) {
	for _, fields := range []string{"text,region", "payload.text", "0"} {
		t.Run(fields, func(t *testing.T) {
			repo := t.TempDir()
			candidate := Candidate{
				AgentID: "support", EndpointURL: "https://example.test/chat", Method: "POST",
				RequestFields: fields, ResponsePath: "output.text", InputText: "question",
				Metrics: []any{map[string]any{"kind": "contains", "threshold": 0.8}},
			}
			code, err := WriteCandidate(confirmedStageOptions(t, repo, candidate))
			if code != 2 || err == nil || !strings.Contains(err.Error(), "use explicit cases") {
				t.Fatalf("WriteCandidate() = (%d, %v), want unmappable legacy input rejection", code, err)
			}
			if _, err := os.Stat(filepath.Join(repo, ".harness")); !os.IsNotExist(err) {
				t.Fatalf("ambiguous legacy input left staged files: %v", err)
			}
		})
	}
}

func TestLegacyCandidateWritesExplicitEmptySampleValues(t *testing.T) {
	body := `{"agent_id":"support","endpoint_url":"https://example.test/chat","method":"POST","request_field":"text","response_path":"output.text","input_text":"","expected":"","metrics":[{"kind":"contains","threshold":0.8}]}`
	candidate := loadCandidateTestFile(t, body)
	repo := t.TempDir()
	if code, err := WriteCandidate(confirmedStageOptions(t, repo, candidate)); code != 0 || err != nil {
		t.Fatalf("WriteCandidate() = (%d, %v), want explicit empty values preserved", code, err)
	}
	dataset, err := os.ReadFile(filepath.Join(repo, ".harness", "evals", "datasets", "support.jsonl"))
	if err != nil {
		t.Fatal(err)
	}
	var row map[string]any
	if err := json.Unmarshal(dataset, &row); err != nil {
		t.Fatal(err)
	}
	input, hasInput := row["input"].(map[string]any)
	expected, hasExpected := row["expected"]
	if !hasInput || len(input) != 1 || input["text"] != "" || !hasExpected || expected != "" {
		t.Fatalf("written case = %v, want explicit empty input text and expected", row)
	}
}

func TestLegacyCandidateRejectsAmbiguousCasesAndOrphanExpected(t *testing.T) {
	for _, body := range []string{
		`{"agent_id":"support","input_text":"question","cases":[{"id":"explicit","input":"provided"}]}`,
		`{"agent_id":"support","expected":"answer"}`,
	} {
		t.Run(body, func(t *testing.T) {
			path := writeCandidateTestFile(t, body)
			if _, err := LoadCandidateFile(path); err == nil {
				t.Fatal("LoadCandidateFile() accepted ambiguous or unmappable legacy sample fields")
			}
		})
	}
}

func TestLegacyCandidateAuthEnvironmentRequiresHeaderPair(t *testing.T) {
	body := `{"agent_id":"support","endpoint_url":"https://example.test/chat","method":"POST","request_field":"text","response_path":"output.text","auth_env":"TEST_TOKEN","input_text":"question","metrics":[{"kind":"contains","threshold":0.8}]}`
	candidate := loadCandidateTestFile(t, body)
	repo := t.TempDir()
	if _, err := WriteCandidate(WriteOptions{Repo: repo, Candidate: candidate}); err == nil || !strings.Contains(err.Error(), "auth_env without auth_header") {
		t.Fatalf("WriteCandidate() error = %v, want orphan auth_env rejection", err)
	}
	if _, err := os.Stat(filepath.Join(repo, ".harness")); !os.IsNotExist(err) {
		t.Fatalf("rejected auth_env created staged files: %v", err)
	}
}

func TestLegacyCandidatePreservesValidAuthPair(t *testing.T) {
	body := `{"agent_id":"support","endpoint_url":"https://example.test/chat","method":"POST","request_field":"text","response_path":"output.text","auth_header":"Authorization","auth_env":"TEST_TOKEN","input_text":"question","expected":"answer","metrics":[{"kind":"contains","threshold":0.8}]}`
	candidate := loadCandidateTestFile(t, body)
	repo := t.TempDir()
	if code, err := WriteCandidate(confirmedStageOptions(t, repo, candidate)); code != 0 || err != nil {
		t.Fatalf("WriteCandidate() = (%d, %v), want valid auth pair", code, err)
	}
	agent, err := os.ReadFile(filepath.Join(repo, ".harness", "evals", "agents", "support", "agent.yaml"))
	if err != nil {
		t.Fatal(err)
	}
	for _, fragment := range []string{"auth_headers:", "Authorization:", "source: env", "name: TEST_TOKEN"} {
		if !strings.Contains(string(agent), fragment) {
			t.Errorf("agent YAML missing %q:\n%s", fragment, agent)
		}
	}
}

func TestLoadCandidateFileContinuesRejectingUnknownFields(t *testing.T) {
	for _, body := range []string{
		`{"agent_id":"support","unexpected":"value"}`,
		`{"agent_id":"support","cases":[{"id":"case-1","input":"hello","unexpected":"value"}]}`,
		`{"schema_version":"onboarding/v1","identifier":"support","unexpected":"value"}`,
	} {
		t.Run(body, func(t *testing.T) {
			if _, err := LoadCandidateFile(writeCandidateTestFile(t, body)); err == nil {
				t.Fatal("LoadCandidateFile() accepted an unknown field")
			}
		})
	}
}

func loadCandidateTestFile(t *testing.T, body string) Candidate {
	t.Helper()
	candidate, err := LoadCandidateFile(writeCandidateTestFile(t, body))
	if err != nil {
		t.Fatalf("LoadCandidateFile() error = %v", err)
	}
	return candidate
}

func writeCandidateTestFile(t *testing.T, body string) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), "candidate.json")
	if err := os.WriteFile(path, []byte(body), 0o600); err != nil {
		t.Fatal(err)
	}
	return path
}

func TestSampleCasePreservesLargeExpectedToolCallInteger(t *testing.T) {
	var item SampleCase
	if err := json.Unmarshal([]byte(`{
		"id":"case-1",
		"input":{"text":"hello"},
		"expected_tool_calls":[{"arguments":{"id":12345678901234567890}}]
	}`), &item); err != nil {
		t.Fatalf("json.Unmarshal() error = %v", err)
	}
	encoded, err := json.Marshal(item)
	if err != nil {
		t.Fatalf("json.Marshal() error = %v", err)
	}
	if !strings.Contains(string(encoded), "12345678901234567890") {
		t.Fatalf("large tool-call integer was changed: %s", encoded)
	}
}

func TestV1TreeFilesWritesConfirmedMetrics(t *testing.T) {
	wire := map[string]any{
		"identifier": "support",
		"evals": []any{map[string]any{
			"dataset":    "datasets/support.jsonl",
			"metric_set": "metric-sets/support.yaml",
		}},
		"metrics": []any{map[string]any{
			"kind":      "contains",
			"threshold": 0.8,
			"options":   map[string]any{"case_sensitive": true},
			"config":    map[string]any{"options": map[string]any{"case_sensitive": false}},
		}},
	}
	files, err := v1TreeFiles(Candidate{
		Wire: wire,
		Cases: []SampleCase{{
			ID:    "case-1",
			Input: json.RawMessage(`{"text":"hello"}`),
		}},
	}, map[string]MetricDefinition{"contains": {Type: "heuristic", Dimension: "correctness", Supported: true}})
	if err != nil {
		t.Fatalf("v1TreeFiles() error = %v", err)
	}
	metricSet, ok := files["metric-sets/support.yaml"]
	if !ok {
		t.Fatalf("metric-set file missing: %v", files)
	}
	for _, fragment := range []string{"kind: contains", "type: heuristic", "dimension: correctness", "- config:\n        options:\n            case_sensitive: true"} {
		if !strings.Contains(metricSet, fragment) {
			t.Errorf("missing %q from generated metric set:\n%s", fragment, metricSet)
		}
	}
}

func TestLegacyOverridesDistinguishFlagsFromDocumentData(t *testing.T) {
	for _, flags := range []Candidate{
		{AgentID: "agent"}, {EndpointURL: "https://example.test"}, {Method: "POST"},
		{RequestField: "text"}, {RequestFields: "text,region"}, {ResponsePath: "answer"},
		{AuthHeader: "Authorization"}, {AuthEnv: "TEST_AUTH_ENV"}, {InputText: "question"}, {Expected: "answer"},
	} {
		if !legacyOverrideSet(flags) {
			t.Errorf("legacy flag must be rejected with a v1 document: %+v", flags)
		}
	}
	if legacyOverrideSet(Candidate{Wire: CanonicalOnboardingV1Candidate()}) {
		t.Fatal("a v1 document without legacy flags was treated as an override")
	}
}

func TestLegacyCandidateDocumentIncludesMetricSetReference(t *testing.T) {
	document, err := legacyCandidateDocument("/tmp/support", Candidate{
		AgentID:      "support",
		EndpointURL:  "https://example.test/chat",
		Method:       "POST",
		RequestField: "text",
		ResponsePath: "output.text",
		Metrics:      []any{map[string]any{"kind": "contains", "threshold": 0.8}},
	})
	if err != nil {
		t.Fatalf("legacyCandidateDocument() error = %v", err)
	}
	evals := document["evals"].([]any)
	eval := evals[0].(map[string]any)
	if eval["metric_set"] != "metric-sets/support.yaml" {
		t.Fatalf("metric_set = %v", eval["metric_set"])
	}
}

func TestStageLegacyJSONPreservesNumericThreshold(t *testing.T) {
	repo, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(repo, "candidate.json")
	body := `{"agent_id":"support","endpoint_url":"https://example.test/chat","method":"POST",
		"request_field":"text","response_path":"output.text",
		"cases":[{"id":"case-1","input":{"text":"hello"}}],
		"metrics":[{"kind":"contains","threshold":0.8}]}`
	if err := os.WriteFile(path, []byte(body), 0o600); err != nil {
		t.Fatal(err)
	}
	candidate, err := LoadCandidateFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if code, err := WriteCandidate(confirmedStageOptions(t, repo, candidate)); code != 0 || err != nil {
		t.Fatalf("WriteCandidate() = (%d, %v), want success", code, err)
	}
	staged, err := os.ReadFile(filepath.Join(repo, ".harness", "evals", "metric-sets", "support.yaml"))
	if err != nil || !strings.Contains(string(staged), "threshold: 0.8") {
		t.Fatalf("expected a numeric threshold in the staged metric set: %v", err)
	}
}

func TestWriteV1CandidateRejectsConflictingGeneratedPaths(t *testing.T) {
	for _, tc := range []struct{ ref, reason string }{
		{"agents/support-agent/agent.yaml", "metric_set path conflicts"},
		{"./agents/support-agent/agent.yaml", "metric_set path conflicts"},
		{"agents/support-agent/agent.yaml/metrics.yaml", "file as its parent"},
	} {
		t.Run(tc.ref, func(t *testing.T) {
			repo := t.TempDir()
			wire := CanonicalOnboardingV1Candidate()
			wire["evals"].([]any)[0].(map[string]any)["metric_set"] = tc.ref
			wire["cases"] = []any{map[string]any{"id": "case-1", "input": "hello"}}
			wire["metrics"] = []any{map[string]any{"kind": "contains", "threshold": 0.8}}
			code, err := WriteCandidate(confirmedStageOptions(t, repo, Candidate{Wire: wire}))
			if code != 2 || err == nil || !strings.Contains(err.Error(), tc.reason) {
				t.Fatalf("WriteCandidate() = (%d, %v), want a path collision", code, err)
			}
			if _, err := os.Stat(filepath.Join(repo, ".harness")); !os.IsNotExist(err) {
				t.Fatalf("path collision left staged files: %v", err)
			}
		})
	}
}

func TestWriteV1CandidateAllowsNormalizedSharedRefs(t *testing.T) {
	repo, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	wire := CanonicalOnboardingV1Candidate()
	wire["evals"] = append(wire["evals"].([]any), map[string]any{
		"identifier": "other", "name": "Other", "dataset": "./datasets/answers.jsonl", "metric_set": "./metric-sets/quality.yaml",
	})
	wire["cases"] = []any{map[string]any{"id": "case-1", "input": "hello"}}
	wire["metrics"] = []any{map[string]any{"kind": "contains", "threshold": 0.8}}
	if code, err := WriteCandidate(confirmedStageOptions(t, repo, Candidate{Wire: wire})); code != 0 || err != nil {
		t.Fatalf("WriteCandidate() = (%d, %v), want a shared dataset and metric set", code, err)
	}
}

func TestWriteV1CandidateRequiresConfirmationBeforeWriting(t *testing.T) {
	repo := t.TempDir()
	wire := CanonicalOnboardingV1Candidate()
	wire["cases"] = []any{map[string]any{
		"id":    "case-1",
		"input": map[string]any{"text": "hello"},
	}}
	wire["metrics"] = []any{map[string]any{"kind": "contains", "threshold": 0.8}}
	code, err := writeV1Candidate(WriteOptions{Repo: repo, Candidate: Candidate{Wire: wire}})
	if code != 2 || err == nil {
		t.Fatalf("writeV1Candidate() = (%d, %v), want confirmation error", code, err)
	}
	if _, statErr := os.Stat(filepath.Join(repo, ".harness", "evals")); !os.IsNotExist(statErr) {
		t.Fatalf("confirmation failure created staging tree: %v", statErr)
	}
}

func confirmedStageOptions(t *testing.T, repo string, candidate Candidate) WriteOptions {
	t.Helper()
	return WriteOptions{
		Repo: repo, Candidate: candidate, Confirm: true,
		VerifyRunner: func(string, CommandFunc) (RunnerLayout, error) {
			return RunnerLayout{Python: "test-python"}, nil
		},
		Run: func(name string, args, _ []string, _ string) (CommandResult, error) {
			if name != "test-python" || len(args) != 4 || args[0] != "-I" || args[2] != ValidatorSnippet {
				t.Fatal("staging did not use the expected validator")
			}
			return CommandResult{}, nil
		},
	}
}

func TestScanCandidateFromMapsSyntheticInference(t *testing.T) {
	candidate := RouteCandidate{
		Method: "POST", Path: "/fallback", Agent: "fallback-agent",
		ServiceRoot: "services/support", Source: "src/agent.py",
	}
	inference := Inference{Evidence: []FieldEvidence{
		{Field: "method", Value: "GET"},
		{Field: "endpoint_path", Value: "/v1/chat"},
		{Field: "port", Value: "8080"},
		{Field: "request_field", Value: "text"},
		{Field: "request_fields", Value: "text, metadata.trace_id, invalid field, text"},
		{Field: "response_path", Value: "output.answer"},
		{Field: "auth_header", Value: "x-api-key"},
		{Field: "auth_env", Value: "EVALS_API_KEY"},
		{Field: "agent_id", Value: "support-bot"},
		{Field: "test_input_text", Value: "question"},
		{Field: "test_expected", Value: "answer", Source: "fixture"},
		{Field: "required_query_params", Value: "version,region"},
	}}

	got := scanCandidateFrom(candidate, inference)
	if got.ID != candidate.Identity() || got.agentID != "support-bot" || got.method != "GET" || got.endpoint != "http://127.0.0.1:8080/v1/chat" {
		t.Fatalf("scanCandidateFrom() identity/endpoint = (%q, %q, %q, %q)", got.ID, got.agentID, got.method, got.endpoint)
	}
	if got.requestField != "text" || got.requestFields != "text, metadata.trace_id, invalid field, text" || got.responsePath != "output.answer" || got.inputText != "question" || got.expected != "answer" {
		t.Fatalf("scanCandidateFrom() omitted inferred candidate fields: %+v", got)
	}
	if len(got.Target.RequestTemplate) != 2 || got.Target.RequestTemplate["text"] == nil || got.Target.RequestTemplate["metadata.trace_id"] == nil {
		t.Fatalf("request template = %v, want only valid selectors", got.Target.RequestTemplate)
	}
	if _, ok := got.Target.RequestTemplate["invalid field"]; ok {
		t.Fatalf("request template retained an invalid selector: %v", got.Target.RequestTemplate)
	}
	if auth := got.Target.AuthHeaders["x-api-key"]; !reflect.DeepEqual(auth, map[string]any{"source": "env", "name": "EVALS_API_KEY"}) {
		t.Fatalf("auth header mapping = %v, want environment-backed x-api-key", auth)
	}
	if got.Evidence[0].Summary != "GET /v1/chat; required query parameters version,region" {
		t.Fatalf("evidence summary = %q", got.Evidence[0].Summary)
	}
}

func TestScanCandidateFromRejectsInvalidAuthEnvironmentMapping(t *testing.T) {
	got := scanCandidateFrom(RouteCandidate{Method: "POST", Path: "/chat"}, Inference{Evidence: []FieldEvidence{
		{Field: "auth_header", Value: "Authorization"},
		{Field: "auth_env", Value: "INVALID-NAME"},
	}})
	if len(got.Target.AuthHeaders) != 0 {
		t.Fatalf("invalid environment name produced an auth mapping: %v", got.Target.AuthHeaders)
	}
	if got.AsCandidate().AuthEnv != "INVALID-NAME" {
		t.Fatalf("legacy candidate lost invalid auth env needed for staging validation: %+v", got.AsCandidate())
	}
}

func TestScanCandidateFromUsesRouteFallbackWithoutEndpointEvidence(t *testing.T) {
	candidate := RouteCandidate{Method: "POST", Path: "/v1/chat", Agent: "support"}
	got := scanCandidateFrom(candidate, Inference{})
	if got.method != "POST" || got.agentID != "support" || got.endpoint != "" {
		t.Fatalf("scanCandidateFrom() fallback = method %q, agent %q, endpoint %q", got.method, got.agentID, got.endpoint)
	}
	if got.Evidence[0].Summary != "POST /v1/chat" {
		t.Fatalf("fallback route summary = %q", got.Evidence[0].Summary)
	}
}

func TestRequestFieldListNormalizesListedFieldsAndFallsBack(t *testing.T) {
	for _, tc := range []struct {
		name, primary, listed string
		want                  []string
	}{
		{name: "listed fields win and deduplicate", primary: "fallback", listed: " text, metadata.trace_id,,text ", want: []string{"text", "metadata.trace_id"}},
		{name: "empty list falls back to primary", primary: " text ", listed: ", ,", want: []string{"text"}},
		{name: "no fields", want: nil},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if got := requestFieldList(tc.primary, tc.listed); !reflect.DeepEqual(got, tc.want) {
				t.Fatalf("requestFieldList(%q, %q) = %v, want %v", tc.primary, tc.listed, got, tc.want)
			}
		})
	}
}

func TestRouteSelectionErrorListsSupportedCandidates(t *testing.T) {
	route := "DELETE /not-supported"
	candidate := RouteCandidate{Method: "POST", Path: "/v1/chat", ServiceRoot: "services/support", Source: "src/agent.py"}
	message := routeSelectionError(route, []RouteCandidate{candidate})
	for _, fragment := range []string{route, "cannot be selected with --route", candidate.Identity()} {
		if !strings.Contains(message, fragment) {
			t.Errorf("route selection error %q does not include %q", message, fragment)
		}
	}
	if message := routeSelectionError(route, nil); strings.Contains(message, "supported candidates are") {
		t.Fatalf("route selection error without candidates listed an empty candidate set: %q", message)
	}
}

func TestScanCandidateAsCandidateMapsLegacyFields(t *testing.T) {
	scan := ScanCandidate{
		agentID: "support", endpoint: "https://example.test/chat", method: "POST",
		requestField: "text", requestFields: "text,region", responsePath: "output.answer",
		authHeader: "Authorization", authEnv: "EVALS_TOKEN", inputText: "question", expected: "answer",
	}
	want := Candidate{
		AgentID: "support", EndpointURL: "https://example.test/chat", Method: "POST",
		RequestField: "text", RequestFields: "text,region", ResponsePath: "output.answer",
		AuthHeader: "Authorization", AuthEnv: "EVALS_TOKEN", InputText: "question", Expected: "answer",
	}
	if got := scan.AsCandidate(); !reflect.DeepEqual(got, want) {
		t.Fatalf("AsCandidate() = %+v, want %+v", got, want)
	}
}

func TestWriteCandidateAllowsCaseMetadataAliases(t *testing.T) {
	repo := t.TempDir()
	wire := CanonicalOnboardingV1Candidate()
	wire["cases"] = []any{map[string]any{
		"id": "case-1", "input": "hello",
		"metadata": map[string]any{"external_key": "source-case-1", "item_identifier": "dataset-case-1"},
	}}
	wire["metrics"] = []any{map[string]any{"kind": "contains", "threshold": 0.8}}
	if code, err := WriteCandidate(confirmedStageOptions(t, repo, Candidate{Wire: wire})); code != 0 || err != nil {
		t.Fatalf("WriteCandidate() = (%d, %v), want valid case metadata aliases", code, err)
	}
	dataset, err := os.ReadFile(filepath.Join(repo, ".harness", "evals", "datasets", "answers.jsonl"))
	if err != nil {
		t.Fatal(err)
	}
	for _, alias := range []string{`"external_key":"source-case-1"`, `"item_identifier":"dataset-case-1"`} {
		if !strings.Contains(string(dataset), alias) {
			t.Errorf("dataset JSONL missing %s: %s", alias, dataset)
		}
	}
}

func TestWriteV1CandidateRequiresPinnedExecutor(t *testing.T) {
	for _, missing := range []string{"both", "python", "executor", "empty verified layout"} {
		t.Run(missing, func(t *testing.T) {
			repo := t.TempDir()
			wire := CanonicalOnboardingV1Candidate()
			wire["cases"] = []any{map[string]any{"id": "case-1", "input": "hello"}}
			wire["metrics"] = []any{map[string]any{"kind": "contains"}}
			opts := WriteOptions{Repo: repo, Candidate: Candidate{Wire: wire}, Confirm: true}
			if missing != "both" && missing != "executor" {
				opts.Run = func(string, []string, []string, string) (CommandResult, error) {
					t.Fatal("missing pinned runner must not launch a process")
					return CommandResult{}, nil
				}
			}
			if missing == "executor" {
				opts.Python = "test-python"
			}
			if missing == "empty verified layout" {
				opts.VerifyRunner = func(string, CommandFunc) (RunnerLayout, error) { return RunnerLayout{}, nil }
			}
			code, err := WriteCandidate(opts)
			if code != 1 || err == nil || !strings.Contains(err.Error(), "pinned runner executor") {
				t.Fatalf("WriteCandidate() = %d, %v; want pinned executor rejection", code, err)
			}
			entries, err := os.ReadDir(repo)
			if err != nil || len(entries) != 0 {
				t.Fatalf("unvalidated staging changed the repository: %v, %v", entries, err)
			}
		})
	}
}

func TestWriteV1CandidateDoesNotCommitBytesRejectedByRunner(t *testing.T) {
	repo := t.TempDir()
	wire := CanonicalOnboardingV1Candidate()
	wire["cases"] = []any{map[string]any{"id": "case-1", "input": map[string]any{"text": "hello"}}}
	wire["metrics"] = []any{map[string]any{"kind": "contains", "threshold": 0.8}}
	code, err := WriteCandidate(WriteOptions{
		Repo: repo, Candidate: Candidate{Wire: wire}, Confirm: true,
		VerifyRunner: func(_ string, _ CommandFunc) (RunnerLayout, error) {
			return RunnerLayout{Python: "test-python"}, nil
		},
		Run: func(name string, args []string, _ []string, _ string) (CommandResult, error) {
			if name != "test-python" || len(args) != 4 || args[0] != "-I" {
				t.Fatalf("unexpected metric validation invocation %q with %d arguments", name, len(args))
			}
			content, err := os.ReadFile(filepath.Join(args[3], "metric-sets", "quality.yaml"))
			if err != nil || !strings.Contains(string(content), "kind: contains") {
				t.Fatalf("validator did not receive the confirmed metric set: %v", err)
			}
			return CommandResult{Code: 1, Stderr: "invalid metric options"}, nil
		},
	})
	if code != 1 || err == nil || !strings.Contains(err.Error(), "invalid metric options") {
		t.Fatalf("WriteCandidate() = (%d, %v), want validator failure", code, err)
	}
	if _, err := os.Stat(filepath.Join(repo, ".harness", "evals")); !os.IsNotExist(err) {
		t.Fatalf("validation failure left a staged tree: %v", err)
	}
}
