// Copyright © 2026 Harness Inc.
// SPDX-License-Identifier: Apache-2.0

package aievals

import (
	"encoding/json"
	"math"
	"strings"
	"testing"

	"go.yaml.in/yaml/v3"
)

func TestDecodeJSONValueRejectsTrailingJSON(t *testing.T) {
	if _, err := decodeJSONValue([]byte(`{"ok":true}]`)); err == nil {
		t.Fatal("decodeJSONValue accepted a trailing delimiter")
	}
}

func TestDecodeJSONValuePreservesLargeInteger(t *testing.T) {
	value, err := decodeJSONValue([]byte(`{"id":12345678901234567890}`))
	if err != nil {
		t.Fatalf("decodeJSONValue() error = %v", err)
	}
	encoded, err := marshalJSON(value)
	if err != nil {
		t.Fatalf("marshalJSON() error = %v", err)
	}
	if !strings.Contains(string(encoded), "12345678901234567890") {
		t.Fatalf("large integer was changed: %s", encoded)
	}
}

func TestV1TargetPreservesUnsignedIntegerInYAML(t *testing.T) {
	const want = uint64(12345678901234567890)
	decoded, err := decodeJSONValue([]byte(`{"method":"POST","response_path":"output.text",
		"request_template":{"item_id":12345678901234567890},"query_params":{"item_id":12345678901234567890}}`))
	if err != nil {
		t.Fatal(err)
	}
	if err := validateV1Target(decoded.(map[string]any)); err != nil {
		t.Fatal(err)
	}
	encoded, err := yaml.Marshal(decoded)
	if err != nil {
		t.Fatal(err)
	}
	var reloaded map[string]any
	if err := yaml.Unmarshal(encoded, &reloaded); err != nil {
		t.Fatal(err)
	}
	if err := validateV1Target(reloaded); err != nil {
		t.Fatal(err)
	}
	for _, field := range []string{"request_template", "query_params"} {
		if got := reloaded[field].(map[string]any)["item_id"]; got != want {
			t.Errorf("%s.item_id = %v (%T), want exact unsigned integer", field, got, got)
		}
	}
}

func TestValidateV1TargetRejectsNonStringMethod(t *testing.T) {
	err := validateV1Target(map[string]any{
		"method":           true,
		"request_template": map[string]any{"input": "hello"},
		"response_path":    "output.text",
	})
	if err == nil || !strings.Contains(err.Error(), "target.method") {
		t.Fatalf("validateV1Target() error = %v, want a method type error", err)
	}
}

func TestInputSourceRejectsBothKeysEvenWithNull(t *testing.T) {
	input := map[string]any{"source": "input", "template": nil, "selector": "text"}
	if err := validateSource(input, "input", false); err == nil || !strings.Contains(err.Error(), "not both") {
		t.Fatalf("input source accepted both keys: %v", err)
	}
}

func TestValidateEndpointRejectsSecretQueryValue(t *testing.T) {
	err := validateEndpoint("https://example.test/chat?note=Bearer%20secret", "environment.endpoint")
	if err == nil || strings.Contains(err.Error(), "Bearer secret") {
		t.Fatalf("validateEndpoint() error = %v, want a redacted credential-value error", err)
	}
}

func TestValidateEndpointRejectsMalformedQuery(t *testing.T) {
	for _, query := range []string{"count=1&part=%ZZ", "count=1;part=2"} {
		err := validateEndpoint("https://example.test/chat?"+query, "environment.endpoint")
		if err == nil || !strings.Contains(err.Error(), "invalid query string") || strings.Contains(err.Error(), query) {
			t.Fatalf("validateEndpoint() error = %v, want a sanitized invalid-query error", err)
		}
	}
	if err := validateEndpoint("https://example.test/chat?count=1&part=two", "environment.endpoint"); err != nil {
		t.Fatal(err)
	}
}

func TestCredentialErrorsRedactKeysAndValues(t *testing.T) {
	err := validateLiteralValue(
		map[string]any{"password": "super-secret-value"},
		"target.request_template",
	)
	if err == nil {
		t.Fatal("validateLiteralValue() accepted a credential field")
	}
	if strings.Contains(err.Error(), "password") || strings.Contains(err.Error(), "super-secret-value") {
		t.Fatalf("credential error leaked input: %v", err)
	}
}

func TestValidateV1SeparatesAgentAndStageDocuments(t *testing.T) {
	agent := CanonicalOnboardingV1Candidate()
	stage := cloneValue(agent).(map[string]any)
	stage["cases"] = []any{map[string]any{"id": "smoke", "input": "hello"}}
	if err := validateV1Document(stage); err != nil {
		t.Fatalf("stage document with cases: %v", err)
	}
	if err := validateV1AgentDocument(agent); err != nil {
		t.Fatalf("agent document without cases: %v", err)
	}
	if err := validateV1Document(agent); err == nil || !strings.Contains(err.Error(), "cases") {
		t.Fatalf("stage accepted the agent document without cases: %v", err)
	}
	stage["evals"].([]any)[0].(map[string]any)["dataset"] = "../answers.jsonl"
	if err := validateV1Document(stage); err == nil || !strings.Contains(err.Error(), "dataset") {
		t.Fatalf("stage accepted a dataset outside the tree: %v", err)
	}
}

func TestValidateV1DocumentForStageTreatsCaseSourceObjectsAsLiteralData(t *testing.T) {
	for _, test := range []struct {
		name    string
		field   string
		value   any
		private []string
	}{
		{
			name:    "env-shaped object with opaque value in input",
			field:   "input",
			value:   map[string]any{"password": map[string]any{"source": "env", "name": "APP_PASSWORD", "value": "opaque-fixture"}},
			private: []string{"password", "APP_PASSWORD", "opaque-fixture"},
		},
		{
			name:    "harness-secret-shaped object in expected",
			field:   "expected",
			value:   map[string]any{"password": map[string]any{"source": "harness_secret", "ref": "account.fixture", "value": "q7"}},
			private: []string{"password", "account.fixture", "q7"},
		},
		{
			name:    "valid-looking env reference in context",
			field:   "context",
			value:   map[string]any{"password": map[string]any{"source": "env", "name": "APP_PASSWORD"}},
			private: []string{"password", "APP_PASSWORD"},
		},
		{
			name:    "short unshaped literal in metadata",
			field:   "metadata",
			value:   map[string]any{"password": "q7"},
			private: []string{"password", "q7"},
		},
	} {
		t.Run(test.name, func(t *testing.T) {
			stage := cloneValue(CanonicalOnboardingV1Candidate()).(map[string]any)
			stage["cases"] = []any{map[string]any{
				"id": "smoke", "input": map[string]any{"text": "hello"},
			}}
			stage["cases"].([]any)[0].(map[string]any)[test.field] = test.value
			err := validateV1DocumentForStage(stage, true)
			if err == nil || !strings.Contains(err.Error(), "credential_field") {
				t.Fatalf("validateV1DocumentForStage() error = %v, want a credential-field rejection", err)
			}
			for _, value := range test.private {
				if strings.Contains(err.Error(), value) {
					t.Fatalf("validateV1DocumentForStage() leaked private input %q: %v", value, err)
				}
			}
		})
	}
}

func TestValidateV1DocumentForStageAllowsValidatedTargetReferencesAndCaseAliases(t *testing.T) {
	stage := cloneValue(CanonicalOnboardingV1Candidate()).(map[string]any)
	target := stage["target"].(map[string]any)
	target["request_template"].(map[string]any)["password"] = map[string]any{"source": "env", "name": "APP_PASSWORD"}
	target["headers"].(map[string]any)["X-Api-Key"] = map[string]any{"source": "harness_secret", "ref": "account.fixture"}
	stage["cases"] = []any{map[string]any{
		"id": "smoke", "input": map[string]any{"text": "hello"},
		"metadata": map[string]any{"external_key": "external-smoke", "item_identifier": "item-smoke"},
	}}
	if err := validateV1DocumentForStage(stage, true); err != nil {
		t.Fatalf("validateV1DocumentForStage() rejected validated target references or case aliases: %v", err)
	}
}

func TestValidateStagingCases(t *testing.T) {
	caseEntry := func(id, input, externalKey, itemIdentifier string) map[string]any {
		body := map[string]any{"id": id, "input": input}
		metadata := map[string]any{}
		if externalKey != "" {
			metadata["external_key"] = externalKey
		}
		if itemIdentifier != "" {
			metadata["item_identifier"] = itemIdentifier
		}
		if len(metadata) > 0 {
			body["metadata"] = metadata
		}
		return body
	}
	for _, test := range []struct {
		name      string
		raw       any
		present   bool
		want      string
		wantError string
		private   []string
	}{
		{name: "missing", want: "missing_cases"},
		{name: "not present", raw: []any{map[string]any{"id": "first", "input": "hello"}}, want: "missing_cases"},
		{name: "null", present: true, want: "missing_cases"},
		{name: "empty", raw: []any{}, present: true, want: "empty_cases"},
		{name: "duplicate case id", raw: []any{
			map[string]any{"id": "first", "input": "hello"},
			map[string]any{"id": "first", "input": "goodbye"},
		}, present: true, want: "duplicate_case_id"},
		{
			name: "duplicate external key", raw: []any{
				caseEntry("first", "hello", "fixture-external-shared", ""),
				caseEntry("second", "goodbye", "fixture-external-shared", ""),
			}, present: true, want: "duplicate_external_key",
			wantError: "cases[1].metadata.external_key: duplicate_external_key: duplicate external key (first seen at cases[0].metadata.external_key)",
			private:   []string{"fixture-external-shared"},
		},
		{
			name: "duplicate item identifier", raw: []any{
				caseEntry("first", "hello", "", "fixture-item-shared"),
				caseEntry("second", "goodbye", "", "fixture-item-shared"),
			}, present: true, want: "duplicate_external_key",
			wantError: "cases[1].metadata.item_identifier: duplicate_external_key: duplicate external key (first seen at cases[0].metadata.item_identifier)",
			private:   []string{"fixture-item-shared"},
		},
		{
			name: "shared secondary alias with distinct external keys", raw: []any{
				caseEntry("first", "hello", "fixture-external-first", "fixture-item-shared"),
				caseEntry("second", "goodbye", "fixture-external-second", "fixture-item-shared"),
			}, present: true, want: "duplicate_external_key",
			wantError: "cases[1].metadata.item_identifier: duplicate_external_key: duplicate external key (first seen at cases[0].metadata.item_identifier)",
			private:   []string{"fixture-external-first", "fixture-external-second", "fixture-item-shared"},
		},
		{
			name: "external key collides with prior item identifier", raw: []any{
				caseEntry("first", "hello", "", "fixture-cross-alias"),
				caseEntry("second", "goodbye", "fixture-cross-alias", ""),
			}, present: true, want: "duplicate_external_key",
			wantError: "cases[1].metadata.external_key: duplicate_external_key: duplicate external key (first seen at cases[0].metadata.item_identifier)",
			private:   []string{"fixture-cross-alias"},
		},
		{
			name: "item identifier collides with prior external key", raw: []any{
				caseEntry("first", "hello", "fixture-cross-alias", ""),
				caseEntry("second", "goodbye", "", "fixture-cross-alias"),
			}, present: true, want: "duplicate_external_key",
			wantError: "cases[1].metadata.item_identifier: duplicate_external_key: duplicate external key (first seen at cases[0].metadata.external_key)",
			private:   []string{"fixture-cross-alias"},
		},
		{name: "same case aliases equal", raw: []any{caseEntry("first", "hello", "fixture-same-alias", "fixture-same-alias")}, present: true},
		{name: "same case aliases distinct", raw: []any{caseEntry("first", "hello", "fixture-external", "fixture-item")}, present: true},
		{name: "duplicate semantic identity", raw: []any{
			map[string]any{"id": "first", "input": map[string]any{"text": "hello"}, "metadata": map[string]any{"external_key": "external-first"}},
			map[string]any{"id": "second", "input": map[string]any{"text": "hello"}, "metadata": map[string]any{"item_identifier": "external-second"}},
		}, present: true, want: "duplicate_semantic_identity"},
		{name: "external alias on one otherwise-equivalent case", raw: []any{
			map[string]any{"id": "first", "input": "hello", "metadata": map[string]any{"external_key": "external-first"}},
			map[string]any{"id": "second", "input": "hello"},
		}, present: true, want: "duplicate_semantic_identity"},
		{name: "item alias on one otherwise-equivalent case", raw: []any{
			map[string]any{"id": "first", "input": "hello", "metadata": map[string]any{"item_identifier": "item-first"}},
			map[string]any{"id": "second", "input": "hello"},
		}, present: true, want: "duplicate_semantic_identity"},
		{name: "absent and empty metadata", raw: []any{
			map[string]any{"id": "first", "input": "hello"},
			map[string]any{"id": "second", "input": "hello", "metadata": map[string]any{}},
		}, present: true, want: "duplicate_semantic_identity"},
		{name: "meaningful metadata stays distinct", raw: []any{
			map[string]any{"id": "first", "input": "hello", "metadata": map[string]any{"cohort": "control"}},
			map[string]any{"id": "second", "input": "hello", "metadata": map[string]any{"cohort": "treatment"}},
		}, present: true},
		{name: "valid distinct cases", raw: []any{
			caseEntry("first", "hello", "fixture-external-first", ""),
			caseEntry("second", "goodbye", "fixture-external-second", ""),
		}, present: true},
	} {
		t.Run(test.name, func(t *testing.T) {
			err := validateStagingCases(test.raw, test.present)
			if test.want == "" {
				if err != nil {
					t.Fatalf("validateStagingCases() error = %v", err)
				}
				return
			}
			if err == nil {
				t.Fatalf("validateStagingCases() accepted invalid cases, want %q", test.want)
			}
			parts := strings.SplitN(err.Error(), ": ", 3)
			if len(parts) != 3 || parts[1] != test.want {
				t.Fatalf("validateStagingCases() error = %v, want code %q", err, test.want)
			}
			if test.wantError != "" && err.Error() != test.wantError {
				t.Fatalf("validateStagingCases() diagnostic = %q, want %q", err.Error(), test.wantError)
			}
			for _, value := range test.private {
				if strings.Contains(err.Error(), value) {
					t.Fatal("validateStagingCases() exposed an external key")
				}
			}
		})
	}
}

func TestSemanticCaseIDDoesNotMutateInput(t *testing.T) {
	input := map[string]any{
		"id":    "case-one",
		"input": map[string]any{"text": "hello"},
		"metadata": map[string]any{
			"external_key":    "external-one",
			"item_identifier": "item-one",
			"cohort":          "control",
		},
	}
	before, err := json.Marshal(input)
	if err != nil {
		t.Fatalf("json.Marshal(input) error = %v", err)
	}
	if _, err := semanticCaseID(input); err != nil {
		t.Fatalf("semanticCaseID() error = %v", err)
	}
	after, err := json.Marshal(input)
	if err != nil {
		t.Fatalf("json.Marshal(input) after semanticCaseID() error = %v", err)
	}
	if string(after) != string(before) {
		t.Fatalf("semanticCaseID() mutated input: before %s, after %s", before, after)
	}
}

func TestValidateV1Evals(t *testing.T) {
	entry := func(identifier, dataset, metricSet string, extra map[string]any) map[string]any {
		body := map[string]any{
			"identifier": identifier,
			"dataset":    dataset,
			"metric_set": metricSet,
		}
		for key, value := range extra {
			body[key] = value
		}
		return body
	}
	valid := entry("answer-quality", "datasets/release.notes.JSONL", "metric-sets/quality.v2.YML", map[string]any{
		"dataset_identifier": "support-dataset",
		"required":           false,
	})
	for _, test := range []struct {
		name  string
		evals []any
		want  string
	}{
		{name: "valid nested paths", evals: []any{valid}},
		{name: "valid relative literal percent", evals: []any{entry("answer-quality", "datasets/answers%.jsonl", "quality.yaml", nil)}},
		{name: "valid true required", evals: []any{entry("answer-quality", "answers.jsonl", "quality.yaml", map[string]any{"required": true})}},
		{name: "duplicate eval identifiers", evals: []any{
			entry("answer-quality", "answers.jsonl", "quality.yaml", nil),
			entry("answer-quality", "other.jsonl", "other.yaml", nil),
		}, want: "duplicate eval identifier answer-quality"},
		{name: "invalid dataset extension", evals: []any{entry("answer-quality", "answers.json", "quality.yaml", nil)}, want: "evals[0].dataset must be a relative path inside .harness/evals"},
		{name: "invalid metric set extension", evals: []any{entry("answer-quality", "answers.jsonl", "quality.json", nil)}, want: "evals[0].metric_set must be a relative path inside .harness/evals"},
		{name: "absolute dataset path", evals: []any{entry("answer-quality", "/tmp/answers.jsonl", "quality.yaml", nil)}, want: "evals[0].dataset must be a relative path inside .harness/evals"},
		{name: "absolute metric set URI", evals: []any{entry("answer-quality", "answers.jsonl", "https://example.test/quality.yaml", nil)}, want: "evals[0].metric_set must be a relative path inside .harness/evals"},
		{name: "absolute drive path", evals: []any{entry("answer-quality", "C:/answers.jsonl", "quality.yaml", nil)}, want: "evals[0].dataset must be a relative path inside .harness/evals"},
		{name: "absolute drive with literal percent", evals: []any{entry("answer-quality", "C:/answers%.jsonl", "quality.yaml", nil)}, want: "evals[0].dataset must be a relative path inside .harness/evals"},
		{name: "drive relative with literal percent", evals: []any{entry("answer-quality", "C:answers%.jsonl", "quality.yaml", nil)}, want: "evals[0].dataset must be a relative path inside .harness/evals"},
		{name: "absolute URI with literal percent", evals: []any{entry("answer-quality", "answers.jsonl", "https://example.test/quality%.yaml", nil)}, want: "evals[0].metric_set must be a relative path inside .harness/evals"},
		{name: "dataset traversal", evals: []any{entry("answer-quality", "datasets/../answers.jsonl", "quality.yaml", nil)}, want: "evals[0].dataset must be a relative path inside .harness/evals"},
		{name: "metric set traversal", evals: []any{entry("answer-quality", "answers.jsonl", "metric-sets/../../quality.yaml", nil)}, want: "evals[0].metric_set must be a relative path inside .harness/evals"},
		{name: "backslash path", evals: []any{entry("answer-quality", `datasets\answers.jsonl`, "quality.yaml", nil)}, want: "evals[0].dataset must be a relative path inside .harness/evals"},
		{name: "nonboolean required", evals: []any{entry("answer-quality", "answers.jsonl", "quality.yaml", map[string]any{"required": "yes"})}, want: "evals[0].required must be a boolean"},
		{name: "invalid dataset identifier", evals: []any{entry("answer-quality", "answers.jsonl", "quality.yaml", map[string]any{"dataset_identifier": "bad identifier"})}, want: "evals[0].dataset_identifier must be a stable identifier"},
	} {
		t.Run(test.name, func(t *testing.T) {
			_, err := validateV1Evals(test.evals)
			if test.want == "" {
				if err != nil {
					t.Fatalf("validateV1Evals() error = %v", err)
				}
				return
			}
			if err == nil || !strings.Contains(err.Error(), test.want) {
				t.Fatalf("validateV1Evals() error = %v, want %q", err, test.want)
			}
		})
	}
}

func TestValidateV1Environments(t *testing.T) {
	for _, test := range []struct {
		name    string
		envs    map[string]any
		want    string
		private []string
	}{
		{
			name: "valid local and live",
			envs: map[string]any{
				"local":   map[string]any{"endpoint": "https://example.test/chat"},
				"staging": map[string]any{"kind": "live", "endpoint": "https://staging.example.test/chat"},
			},
		},
		{
			name:    "endpoint userinfo",
			envs:    map[string]any{"local": map[string]any{"endpoint": "https://fixture-user:fixture-password@example.test/chat"}},
			want:    "environments.local.endpoint must not embed credentials",
			private: []string{"fixture-user", "fixture-password"},
		},
		{
			name: "invalid kind",
			envs: map[string]any{
				"local":   map[string]any{"endpoint": "https://example.test/chat"},
				"staging": map[string]any{"kind": "preview", "endpoint": "https://staging.example.test/chat"},
			},
			want: "environments.staging.kind must be live",
		},
		{
			name: "secret mapping with literal value",
			envs: map[string]any{"local": map[string]any{
				"endpoint": "https://example.test/chat",
				"secrets":  map[string]any{"account.fixture-key": map[string]any{"env": "FIXTURE_SECRET", "value": "fixture-secret-value"}},
			}},
			want:    "environments.local.secrets.account.fixture-key cannot contain a value. Map the Harness secret to an environment variable name",
			private: []string{"fixture-secret-value"},
		},
	} {
		t.Run(test.name, func(t *testing.T) {
			assertCredentialValidation(t, validateV1Environments(test.envs), test.want, test.private...)
		})
	}
}

func TestValidateCandidate(t *testing.T) {
	for _, test := range []struct {
		name      string
		candidate any
		want      string
		private   []string
	}{
		{
			name: "valid candidate",
			candidate: map[string]any{
				"id": "candidate-one", "confidence": "high",
				"evidence": []any{map[string]any{"source": "src/main.go", "summary": "Request handler returns JSON"}},
			},
		},
		{
			name: "invalid confidence",
			candidate: map[string]any{
				"id": "candidate-one", "confidence": "Bearer fixture-private",
				"evidence": []any{map[string]any{"source": "src/main.go", "summary": "Request handler returns JSON"}},
			},
			want:    "candidate.confidence must be high, medium, low, or a number from 0 to 1",
			private: []string{"fixture-private"},
		},
		{
			name: "secret unknown field is redacted",
			candidate: map[string]any{
				"id": "candidate-one", "confidence": 0.8,
				"evidence": []any{map[string]any{"source": "src/main.go", "summary": "Request handler returns JSON"}},
				"api_key":  "fixture-private",
			},
			want:    "candidate.[redacted]: unknown_field: field is not accepted",
			private: []string{"fixture-private", "api_key"},
		},
	} {
		t.Run(test.name, func(t *testing.T) {
			assertCredentialValidation(t, validateCandidate(test.candidate, "candidate"), test.want, test.private...)
		})
	}
}

func TestValidateConfidence(t *testing.T) {
	const invalid = "must be high, medium, low, or a number from 0 to 1"
	for _, test := range []struct {
		name    string
		value   any
		want    string
		private []string
	}{
		{name: "high", value: "high"},
		{name: "medium", value: "medium"},
		{name: "low", value: "low"},
		{name: "zero", value: 0},
		{name: "one", value: int64(1)},
		{name: "fraction", value: 0.75},
		{name: "boolean", value: true, want: invalid},
		{name: "negative", value: -0.1, want: invalid},
		{name: "above one", value: 1.1, want: invalid},
		{name: "not finite", value: math.NaN(), want: invalid},
		{name: "secret-like string is redacted", value: "Bearer fixture-private", want: invalid, private: []string{"fixture-private"}},
	} {
		t.Run(test.name, func(t *testing.T) {
			want := test.want
			if want != "" {
				want = "confidence " + want
			}
			assertCredentialValidation(t, validateConfidence(test.value, "confidence"), want, test.private...)
		})
	}
}

func TestRejectExecutableFields(t *testing.T) {
	for _, test := range []struct {
		name    string
		node    any
		want    string
		private []string
	}{
		{name: "ordinary nested values", node: map[string]any{"evidence": []any{map[string]any{"summary": "safe text"}}}},
		{
			name:    "nested executable field",
			node:    map[string]any{"evidence": []any{map[string]any{"script": "fixture-script-content"}}},
			want:    "candidate.script: unknown_field: field is not accepted",
			private: []string{"fixture-script-content"},
		},
	} {
		t.Run(test.name, func(t *testing.T) {
			assertCredentialValidation(t, rejectExecutableFields(test.node, "candidate"), test.want, test.private...)
		})
	}
}

func TestSanitizeSourcePathPreservesNeighbors(t *testing.T) {
	if got := sanitizeSourcePath("src/auth/chat.py"); got != "src/[redacted]/chat.py" {
		t.Fatalf("sanitizeSourcePath() = %q", got)
	}
}

func TestScanStagedValueAllowsSchemaSecretReferences(t *testing.T) {
	if err := scanStagedValue(CanonicalOnboardingV1Candidate(), "candidate"); err != nil {
		t.Fatalf("scanStagedValue() rejected valid secret references: %v", err)
	}
}

func TestScanStagedValueRejectsNestedCaseCredentialFields(t *testing.T) {
	err := scanStagedValue(
		map[string]any{
			"metadata": map[string]any{
				"secrets": map[string]any{"ordinary_name": "ordinary-value"},
			},
		},
		"cases[0]",
	)
	if err == nil {
		t.Fatal("scanStagedValue() accepted a nested case credential container")
	}
	if strings.Contains(err.Error(), "ordinary_name") || strings.Contains(err.Error(), "ordinary-value") {
		t.Fatalf("nested credential error leaked input: %v", err)
	}
}

func TestScanStagedCasePreservesCaseMetadataAliasesAndRejectsReferences(t *testing.T) {
	t.Run("metadata aliases", func(t *testing.T) {
		caseValue := map[string]any{
			"id":       "smoke",
			"metadata": map[string]any{"external_key": "external-smoke", "item_identifier": "item-smoke"},
		}
		if err := scanStagedCase(caseValue, 0); err != nil {
			t.Fatalf("scanStagedCase() rejected valid case metadata aliases: %v", err)
		}
	})

	t.Run("reference-shaped case data", func(t *testing.T) {
		caseValue := map[string]any{
			"id":    "smoke",
			"input": map[string]any{"password": map[string]any{"source": "env", "name": "APP_PASSWORD"}},
		}
		err := scanStagedCase(caseValue, 0)
		if err == nil || !strings.Contains(err.Error(), "credential_field") {
			t.Fatalf("scanStagedCase() error = %v, want a credential-field rejection", err)
		}
		if strings.Contains(err.Error(), "password") || strings.Contains(err.Error(), "APP_PASSWORD") {
			t.Fatalf("scanStagedCase() leaked case input: %v", err)
		}
	})
}

func TestCredentialSchemeValues(t *testing.T) {
	for _, test := range []struct {
		name  string
		value string
		want  string
	}{
		{"basic agent prose", "Basic Support Agent", ""},
		{"basic question prose", "Basic math question", ""},
		{"bearer prose", "The bearer of this message", ""},
		{"short bearer token", "Bearer x", "credential_value"},
		{"short basic token", "Basic eDp5", "credential_value"},
		{"minimal basic token", "Basic x", "credential_value"},
		{"case insensitive", "bEaReR x", "credential_value"},
		{"surrounding whitespace", " \tBasic eDp5\n", "credential_value"},
		{"token68 punctuation", "Bearer a._~+/-=", "credential_value"},
		{"embedded authorization", "Use Authorization: Bearer x", "credential_value"},
		{"embedded assignment", "Use api_key=x", "credential_value"},
		{"provider prefix", "sk-fixture", "credential_value"},
	} {
		t.Run(test.name, func(t *testing.T) {
			assertCredentialValidation(t, validateLiteralValue(test.value, "value"), test.want, test.value)
		})
	}
}

func TestValidateV1HeadersCredentials(t *testing.T) {
	for _, test := range []struct {
		name    string
		headers map[string]any
		want    string
	}{
		{"ordinary header", map[string]any{"Content-Type": "application/json"}, ""},
		{"ordinary prose", map[string]any{"X-Role": "Basic Support Agent"}, ""},
		{"env credential", map[string]any{"Authorization": map[string]any{"source": "env", "name": "TEST_TOKEN"}}, ""},
		{"harness secret credential", map[string]any{"X-Api-Key": map[string]any{"source": "harness_secret", "ref": "account.test-key", "env": "TEST_KEY"}}, ""},
		{"input header", map[string]any{"X-Request": map[string]any{"source": "input", "template": "{{input.id}}"}}, ""},
		{"literal header", map[string]any{"X-Role": map[string]any{"source": "literal", "value": "Basic math question"}}, ""},
		{"literal credential", map[string]any{"Authorization": "fixture-private"}, "cannot carry a literal credential"},
		{"wrapped credential", map[string]any{"X-Api-Key": map[string]any{"source": "literal", "value": "fixture-private"}}, "cannot carry a literal credential"},
		{"input credential", map[string]any{"Authorization": map[string]any{"source": "input", "selector": "token"}}, "cannot carry a literal credential"},
		{"invalid env", map[string]any{"Authorization": map[string]any{"source": "env", "name": "fixture-private!"}}, "environment variable name"},
		{"invalid secret", map[string]any{"Authorization": map[string]any{"source": "harness_secret", "ref": "account.test-key", "value": "fixture-private"}}, "cannot contain a value"},
		{"wrapped secret value", map[string]any{"X-Note": map[string]any{"source": "literal", "value": "Bearer x"}}, "credential_value"},
		{"secret value", map[string]any{"X-Note": "Bearer x"}, "credential_value"},
		{"non string header", map[string]any{"X-Note": true}, "must be a string"},
		{"invalid header name", map[string]any{"Bearer x": "fixture-private"}, "<redacted> must be an HTTP header name"},
	} {
		t.Run(test.name, func(t *testing.T) {
			assertCredentialValidation(t, validateV1Headers(test.headers, "target.headers"), test.want, "fixture-private", "Bearer x")
		})
	}
}

func TestValidateQueryParamsCredentials(t *testing.T) {
	for _, test := range []struct {
		name  string
		value any
		want  string
	}{
		{"absent", nil, ""},
		{"scalars", map[string]any{"count": 1, "enabled": true, "empty": nil, "role": "Basic Support Agent"}, ""},
		{"env", map[string]any{"region": map[string]any{"source": "env", "name": "TEST_REGION"}}, ""},
		{"literal", map[string]any{"q": map[string]any{"source": "literal", "value": "Basic math question"}}, ""},
		{"credential name", map[string]any{"api_key": "fixture-private"}, "target.query_params.[redacted] is a credential query parameter"},
		{"credential env", map[string]any{"api_key": map[string]any{"source": "env", "name": "TEST_KEY"}}, "credential query parameter"},
		{"secret value", map[string]any{"note": "Bearer x"}, "credential_value"},
		{"literal secret", map[string]any{"note": map[string]any{"source": "literal", "value": "Basic eDp5"}}, "credential_value"},
		{"harness secret", map[string]any{"note": map[string]any{"source": "harness_secret", "ref": "account.test-key"}}, "cannot reference a Harness secret"},
		{"input source", map[string]any{"q": map[string]any{"source": "input", "selector": "text"}}, "cannot use an input or metadata template"},
		{"metadata source", map[string]any{"q": map[string]any{"source": "metadata", "selector": "id"}}, "cannot use an input or metadata template"},
		{"input template", map[string]any{"q": "{{input.text}}"}, "cannot use an input or metadata template"},
		{"literal template", map[string]any{"q": map[string]any{"source": "literal", "value": "{{env.TEST_REGION}}"}}, "literal_template"},
		{"invalid env", map[string]any{"q": map[string]any{"source": "env", "name": "fixture-private!"}}, "environment variable name"},
		{"nested credential", map[string]any{"note": map[string]any{"password": "fixture-private"}}, "target.query_params.note.[redacted]: credential_field"},
		{"list", map[string]any{"q": []any{"hello"}}, "Objects and lists are not query parameters"},
	} {
		t.Run(test.name, func(t *testing.T) {
			assertCredentialValidation(t, validateQueryParams(test.value, "target.query_params"), test.want, "api_key", "password", "fixture-private", "Bearer x", "Basic eDp5")
		})
	}
}

func TestValidateAuthHeadersCredentials(t *testing.T) {
	for _, test := range []struct {
		name     string
		value    any
		existing map[string]any
		want     string
	}{
		{name: "absent"},
		{name: "env", value: map[string]any{"Authorization": map[string]any{"source": "env", "name": "TEST_TOKEN"}}},
		{name: "harness secret", value: map[string]any{"X-Api-Key": map[string]any{"source": "harness_secret", "ref": "account.test-key"}}},
		{name: "literal", value: map[string]any{"Authorization": "Bearer x"}, want: "not a literal value"},
		{name: "wrapped literal", value: map[string]any{"Authorization": map[string]any{"source": "literal", "value": "fixture-private"}}, want: "not a literal value"},
		{name: "input source", value: map[string]any{"Authorization": map[string]any{"source": "input", "template": "{{env.TEST_TOKEN}}"}}, want: "not a literal value"},
		{name: "invalid env", value: map[string]any{"Authorization": map[string]any{"source": "env", "name": "fixture-private!"}}, want: "environment variable name"},
		{name: "secret literal value", value: map[string]any{"Authorization": map[string]any{"source": "harness_secret", "ref": "account.test-key", "value": "fixture-private"}}, want: "cannot contain a value"},
		{name: "case insensitive duplicate", value: map[string]any{"authorization": map[string]any{"source": "env", "name": "TEST_TOKEN"}}, existing: map[string]any{"Authorization": "unused"}, want: "duplicates header"},
		{name: "auth duplicate", value: map[string]any{"X-Key": map[string]any{"source": "env", "name": "TEST_TOKEN"}, "x-key": map[string]any{"source": "env", "name": "TEST_TOKEN"}}, want: "duplicates header"},
		{name: "redacted invalid name", value: map[string]any{"Bearer x": "fixture-private"}, want: "<redacted> must be an HTTP header name"},
		{name: "redacted duplicate name", value: map[string]any{"sk-fixture": map[string]any{"source": "env", "name": "TEST_TOKEN"}}, existing: map[string]any{"SK-fixture": "unused"}, want: "<redacted> duplicates header \"<redacted>\""},
	} {
		t.Run(test.name, func(t *testing.T) {
			assertCredentialValidation(t, validateAuthHeaders(test.value, "target.auth_headers", test.existing), test.want, "fixture-private", "Bearer x", "sk-fixture", "SK-fixture")
		})
	}
}

func TestValidateStagingMetricsCredentials(t *testing.T) {
	for _, test := range []struct {
		name   string
		metric map[string]any
		want   string
	}{
		{"ordinary config", map[string]any{"kind": "exact_match", "config": map[string]any{"role_description": "Basic Support Agent", "criteria": "Basic math question"}}, ""},
		{"ordinary options", map[string]any{"kind": "exact_match", "options": map[string]any{"case_sensitive": true}}, ""},
		{"secret config key", map[string]any{"kind": "exact_match", "config": map[string]any{"password": "fixture-private"}}, "metrics[0].config.[redacted]: credential_field"},
		{"secret shaped config key", map[string]any{"kind": "exact_match", "config": map[string]any{"Bearer x": "fixture-private"}}, "metrics[0].config.[redacted]: credential_field"},
		{"secret config value", map[string]any{"kind": "exact_match", "config": map[string]any{"criteria": "Basic eDp5"}}, "credential_value"},
		{"nested config credential", map[string]any{"kind": "exact_match", "config": map[string]any{"metadata": map[string]any{"api_key": "fixture-private"}}}, "metrics[0].config.metadata.[redacted]: credential_field"},
		{"nested options credential", map[string]any{"kind": "exact_match", "options": map[string]any{"nested": []any{map[string]any{"api_key": "fixture-private"}}}}, "metrics[0].options.nested[0].[redacted]: credential_field"},
		{"secret option value", map[string]any{"kind": "exact_match", "options": map[string]any{"expected": "Bearer x"}}, "credential_value"},
		{"literal option secret", map[string]any{"kind": "exact_match", "options": map[string]any{"expected": map[string]any{"source": "literal", "value": "Bearer x"}}}, "credential_value"},
		{"literal option template", map[string]any{"kind": "exact_match", "options": map[string]any{"expected": map[string]any{"source": "literal", "value": "{{env.TEST_TOKEN}}"}}}, "literal_template"},
		{"unknown config field", map[string]any{"kind": "exact_match", "config": map[string]any{"unrecognized": true}}, "config.unrecognized: unknown_field"},
		{"secret shaped unknown field", map[string]any{"kind": "exact_match", "sk-fixture": "fixture-private"}, "metrics[0].[redacted]: unknown_field"},
	} {
		t.Run(test.name, func(t *testing.T) {
			assertCredentialValidation(t, validateStagingMetrics([]any{test.metric}), test.want, "password", "api_key", "fixture-private", "Bearer x", "Basic eDp5", "sk-fixture")
		})
	}
}

func TestValidateV1SuiteCredentials(t *testing.T) {
	for _, test := range []struct {
		name   string
		fields map[string]any
		want   string
	}{
		{"ordinary name", map[string]any{"name": "Basic Support Agent"}, ""},
		{"object reference", map[string]any{"evals": []any{map[string]any{"identifier": "accuracy", "required": false}}}, ""},
		{"absent strategy defaults", map[string]any{}, ""},
		{"all must pass", map[string]any{"pass_strategy": "all_must_pass"}, ""},
		{"threshold", map[string]any{"pass_strategy": "threshold", "pass_threshold": 0.8}, ""},
		{"numeric strategy", map[string]any{"pass_strategy": 5}, "suite.pass_strategy is not supported"},
		{"boolean strategy", map[string]any{"pass_strategy": true}, "suite.pass_strategy is not supported"},
		{"null strategy", map[string]any{"pass_strategy": nil}, "suite.pass_strategy is not supported"},
		{"empty strategy", map[string]any{"pass_strategy": ""}, "suite.pass_strategy is not supported"},
		{"whitespace strategy", map[string]any{"pass_strategy": " \t\n"}, "suite.pass_strategy is not supported"},
		{"padded strategy", map[string]any{"pass_strategy": " all_must_pass "}, "suite.pass_strategy is not supported"},
		{"unknown strategy", map[string]any{"pass_strategy": "any_must_pass"}, "suite.pass_strategy is not supported"},
		{"threshold requires threshold", map[string]any{"pass_strategy": "threshold"}, "suite.pass_threshold is required for threshold"},
		{"secret suite field", map[string]any{"password": "fixture-private"}, "suite.[redacted]: unknown_field"},
		{"secret shaped suite field", map[string]any{"Bearer x": "fixture-private"}, "suite.[redacted]: unknown_field"},
		{"invalid identifier", map[string]any{"identifier": "Bearer x"}, "suite.identifier must be a stable identifier"},
		{"invalid reference", map[string]any{"evals": []any{"Bearer x"}}, "suite.evals entry must be a stable identifier"},
		{"secret entry field", map[string]any{"evals": []any{map[string]any{"identifier": "accuracy", "api_key": "fixture-private"}}}, "suite.evals.[redacted]: unknown_field"},
		{"secret unresolved reference", map[string]any{"evals": []any{"sk-fixture"}}, "unresolved suite eval reference <redacted>"},
		{"duplicate reference", map[string]any{"evals": []any{"accuracy", map[string]any{"identifier": "accuracy"}}}, "duplicate suite eval reference accuracy"},
		{"invalid required", map[string]any{"evals": []any{map[string]any{"identifier": "accuracy", "required": "fixture-private"}}}, "suite.evals.required must be a boolean"},
	} {
		t.Run(test.name, func(t *testing.T) {
			suite := map[string]any{"identifier": "smoke", "evals": []any{"accuracy"}}
			for key, value := range test.fields {
				suite[key] = value
			}
			assertCredentialValidation(t, validateV1Suite(suite, map[string]bool{"accuracy": true}), test.want, "password", "api_key", "fixture-private", "Bearer x", "sk-fixture")
		})
	}
}

func TestValidateSourceCredentials(t *testing.T) {
	for _, test := range []struct {
		name   string
		source map[string]any
		header bool
		want   string
	}{
		{name: "literal scalar", source: map[string]any{"source": "literal", "value": 42}},
		{name: "literal prose", source: map[string]any{"source": "literal", "value": "Basic math question"}, header: true},
		{name: "env", source: map[string]any{"source": "env", "name": "TEST_TOKEN"}, header: true},
		{name: "harness secret", source: map[string]any{"source": "harness_secret", "ref": "account.test-key"}, header: true},
		{name: "harness secret env", source: map[string]any{"source": "harness_secret", "ref": "org.test-key", "env": "TEST_TOKEN"}},
		{name: "input selector", source: map[string]any{"source": "input", "selector": "items.0.text"}},
		{name: "input template", source: map[string]any{"source": "input", "template": "{{input.text}} {{metadata.id}} {{env.TEST_REGION}}"}, header: true},
		{name: "whole input", source: map[string]any{"source": "input"}},
		{name: "literal secret", source: map[string]any{"source": "literal", "value": "Bearer x"}, want: "credential_value"},
		{name: "nested literal credential", source: map[string]any{"source": "literal", "value": []any{map[string]any{"password": "fixture-private"}}}, want: "value[0].[redacted]: credential_field"},
		{name: "literal template", source: map[string]any{"source": "literal", "value": "{{env.TEST_TOKEN}}"}, want: "literal_template"},
		{name: "literal non string header", source: map[string]any{"source": "literal", "value": 42}, header: true, want: "literal value must be a string"},
		{name: "env value", source: map[string]any{"source": "env", "name": "TEST_TOKEN", "value": "fixture-private"}, want: "env source requires only source and name"},
		{name: "env malformed name", source: map[string]any{"source": "env", "name": "fixture-private!"}, want: "environment variable name"},
		{name: "secret value", source: map[string]any{"source": "harness_secret", "ref": "account.test-key", "value": "fixture-private"}, want: "cannot contain a value"},
		{name: "secret malformed ref", source: map[string]any{"source": "harness_secret", "ref": "Bearer x"}, want: "Harness secret reference"},
		{name: "secret malformed env", source: map[string]any{"source": "harness_secret", "ref": "account.test-key", "env": "fixture-private!"}, want: "environment variable name"},
		{name: "legacy env", source: map[string]any{"source": "env", "env_name": "TEST_TOKEN"}, want: "legacy source field"},
		{name: "legacy secret", source: map[string]any{"source": "harness_secret", "secret_ref": "account.test-key"}, want: "legacy source field"},
		{name: "input both keys", source: map[string]any{"source": "input", "selector": "text", "template": "{{input}}"}, want: "not both"},
		{name: "input invalid selector", source: map[string]any{"source": "input", "selector": "Bearer x"}, want: "dotted or indexed input path"},
		{name: "input unsupported template", source: map[string]any{"source": "input", "template": "{{api_key=fixture-private}}"}, want: "placeholder \"<redacted>\" is not supported"},
		{name: "unknown source", source: map[string]any{"source": "Bearer x"}, want: "source must be literal, input, env, or harness_secret"},
	} {
		t.Run(test.name, func(t *testing.T) {
			assertCredentialValidation(t, validateSource(test.source, "source", test.header), test.want, "password", "api_key=fixture-private", "fixture-private", "Bearer x")
		})
	}
}

func assertCredentialValidation(t *testing.T, err error, want string, private ...string) {
	t.Helper()
	if want == "" {
		if err != nil {
			t.Fatal("valid fixture was rejected")
		}
		return
	}
	if err == nil {
		t.Fatal("invalid fixture was accepted")
	}
	for _, value := range private {
		if strings.Contains(err.Error(), value) {
			t.Fatal("validation error exposed a private fixture")
		}
	}
	if !strings.Contains(err.Error(), want) {
		t.Fatal("validation error did not contain the expected safe diagnostic")
	}
}

// Keep JSON-number encoding in one test helper so the test never converts the
// value through float64 while checking the preservation contract.
func marshalJSON(value any) ([]byte, error) {
	return json.Marshal(value)
}
