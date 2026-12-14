// Copyright © 2026 Harness Inc.
// SPDX-License-Identifier: Apache-2.0

package aievals

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/harness/cli/v3/pkg/client"
	"github.com/harness/cli/v3/pkg/cmdctx"
	"github.com/harness/cli/v3/pkg/format"
)

const (
	hqlExecuteQueryPath = "/query-service/grpc/io.harness.platform.query.service.api.v1.QueryServiceGrpc/executeQuery"
	traceEnvelopeFormat = "harness-evals-trace"
	traceEnvelopeSource = "harness-cli"
)

type traceEnvelope struct {
	Format       string              `json:"format"`
	Version      int                 `json:"version"`
	Source       string              `json:"source"`
	TraceID      string              `json:"trace_id"`
	Completeness string              `json:"completeness"`
	Reasons      []string            `json:"reasons"`
	Spans        []traceEnvelopeSpan `json:"spans"`
}

type traceEnvelopeSpan struct {
	TraceID            string         `json:"trace_id"`
	SpanID             string         `json:"span_id"`
	ParentSpanID       *string        `json:"parent_span_id"`
	SpanName           string         `json:"span_name"`
	StartTimeUnixNano  *uint64        `json:"start_time_unix_nano"`
	EndTimeUnixNano    *uint64        `json:"end_time_unix_nano"`
	StatusCode         *int           `json:"status_code,omitempty"`
	Attributes         map[string]any `json:"attributes"`
	ResourceAttributes map[string]any `json:"resource_attributes"`
}

func getAgentTraceWorkflow(ctx *cmdctx.Ctx) error {
	out, err := format.OpenWriter(ctx.FormatFlags.OutFile)
	if err != nil {
		return err
	}
	return exportAgentTrace(ctx, out)
}

func exportAgentTrace(ctx *cmdctx.Ctx, out io.Writer) error {
	if ctx.ParentId != "" || len(ctx.Args) != 0 {
		return errors.New("get agent_trace accepts only a single trace ID argument")
	}
	if ctx.FormatFlags.Format != "" && ctx.FormatFlags.Format != "json" {
		return fmt.Errorf("get agent_trace only outputs Trace Envelope v1 JSON (got format %q); use --format json or omit --format", ctx.FormatFlags.Format)
	}
	traceID, ok := normalizeHexID(ctx.Id, 32)
	if !ok {
		return errors.New("trace ID must be 32 non-zero hex digits")
	}
	if ctx.Auth == nil {
		return errors.New("get agent_trace requires authentication")
	}
	scope := ctx.ScopedAuth()
	if !safeHQLIdentifier(scope.AccountID) || !safeHQLIdentifier(scope.OrgID) || !safeHQLIdentifier(scope.ProjectID) {
		return errors.New("get agent_trace requires valid account, organization, and project scope")
	}

	hql := buildAgentTraceHQL(scope.AccountID, scope.OrgID, scope.ProjectID, traceID)
	scoped := *ctx
	if scoped.Context == nil {
		scoped.Context = context.Background()
	}
	scoped.Auth = scope
	scoped.SensitiveHTTP = true
	raw, _, err := client.New(&scoped).DoRequest(client.Request{
		Method: http.MethodPost,
		Path:   hqlExecuteQueryPath,
		Headers: map[string]string{
			"x-tenant-id":     scope.AccountID,
			"Harness-Account": scope.AccountID,
		},
		QueryParams: map[string]string{
			"routingId":         scope.AccountID,
			"orgIdentifier":     scope.OrgID,
			"projectIdentifier": scope.ProjectID,
		},
		Body: map[string]any{
			"query_string": hql,
		},
	})
	if err != nil {
		return err
	}

	envelope, err := hqlResponseToTraceEnvelope(raw, traceID)
	if err != nil {
		return err
	}

	enc := json.NewEncoder(out)
	enc.SetIndent("", "  ")
	enc.SetEscapeHTML(false)
	return enc.Encode(envelope)
}

func buildAgentTraceHQL(accountID, orgID, projectID, traceID string) string {
	return fmt.Sprintf(
		`find event "genai:agent_trace" | filter account_id = '%s' and org_id = '%s' and project_id = '%s' and trace_id = '%s' and service_name != 'ai-evals' | select { trace_id, span_id, parent_span_id, name, start_timestamp, end_timestamp, duration_ms, status_code, input_tokens, output_tokens, model, agent_name, tool_name, service_name, attributes } | order_by start_timestamp asc`,
		accountID,
		orgID,
		projectID,
		traceID,
	)
}

func hqlResponseToTraceEnvelope(raw any, traceID string) (*traceEnvelope, error) {
	root, ok := raw.(map[string]any)
	if !ok {
		return nil, fmt.Errorf("unexpected query response type %T", raw)
	}
	if errMsg, _ := root["error"].(string); errMsg != "" {
		return nil, errors.New("trace query failed")
	}
	result, ok := root["result"].(map[string]any)
	if !ok {
		return nil, errors.New("trace query response missing result")
	}

	colsRaw, ok1 := result["columns"].([]any)
	rowsRaw, ok2 := result["rows"].([]any)
	if !ok1 || !ok2 {
		return nil, errors.New("trace query response missing columns or rows")
	}
	if len(rowsRaw) == 0 {
		return nil, fmt.Errorf("trace %q not found", traceID)
	}

	colIndex := make(map[string]int, len(colsRaw))
	for i, c := range colsRaw {
		if cm, ok := c.(map[string]any); ok {
			if name, ok := cm["name"].(string); ok && name != "" {
				colIndex[name] = i
			}
		}
	}

	spans := make([]traceEnvelopeSpan, 0, len(rowsRaw))
	seenSpans := make(map[string]struct{}, len(rowsRaw))
	duplicates := false
	for idx, r := range rowsRaw {
		rm, ok := r.(map[string]any)
		if !ok {
			return nil, fmt.Errorf("unexpected row shape at index %d", idx)
		}
		values, ok := rm["values"].([]any)
		if !ok {
			return nil, fmt.Errorf("row %d missing values", idx)
		}
		get := func(name string) any {
			pos, exists := colIndex[name]
			if !exists || pos >= len(values) {
				return nil
			}
			return values[pos]
		}

		if rowTrace := asNullableText(get("trace_id")); rowTrace != "" {
			normRowTrace, ok := normalizeHexID(rowTrace, 32)
			if !ok || normRowTrace != traceID {
				return nil, fmt.Errorf("row %d returned mismatched trace_id", idx)
			}
		}

		spanID, ok := normalizeHexID(asNullableText(get("span_id")), 16)
		if !ok {
			return nil, fmt.Errorf("row %d has invalid span_id", idx)
		}
		if _, dup := seenSpans[spanID]; dup {
			duplicates = true
			continue
		}
		seenSpans[spanID] = struct{}{}

		var parentSpanID *string
		if rawParent := asNullableText(get("parent_span_id")); rawParent != "" && !isZeroHex(rawParent) {
			normParent, ok := normalizeHexID(rawParent, 16)
			if !ok {
				return nil, fmt.Errorf("row %d has invalid parent_span_id", idx)
			}
			if normParent != spanID {
				parentSpanID = &normParent
			}
		}

		startNano := parseTimestampNano(get("start_timestamp"))
		endNano := parseTimestampNano(get("end_timestamp"))
		if endNano == nil && startNano != nil {
			if durMS, ok := asFiniteFloat(get("duration_ms")); ok && durMS >= 0 {
				delta := math.Round(durMS * 1_000_000)
				maxDelta := uint64(math.MaxUint64) - *startNano
				end := uint64(math.MaxUint64)
				if delta < float64(math.MaxUint64) && delta <= float64(maxDelta) {
					deltaNano := uint64(delta)
					if deltaNano <= maxDelta {
						end = *startNano + deltaNano
					}
				}
				endNano = &end
			}
		}
		if startNano != nil && endNano != nil && *endNano < *startNano {
			end := *startNano
			endNano = &end
		}

		attrs := parseSpanAttributes(get("attributes"))
		mergeMissingAttribute(attrs, "gen_ai.request.model", asNullableText(get("model")), hasAnyKey(attrs, "gen_ai.request.model", "gen_ai.response.model"))
		mergeMissingAttribute(attrs, "gen_ai.tool.name", asNullableText(get("tool_name")), hasAnyKey(attrs, "gen_ai.tool.name"))
		mergeMissingAttribute(attrs, "gen_ai.agent.name", asNullableText(get("agent_name")), hasAnyKey(attrs, "gen_ai.agent.name"))
		if inTok, ok := asPositiveInt(get("input_tokens")); ok && !hasAnyKey(attrs, "gen_ai.usage.input_tokens") {
			attrs["gen_ai.usage.input_tokens"] = inTok
		}
		if outTok, ok := asPositiveInt(get("output_tokens")); ok && !hasAnyKey(attrs, "gen_ai.usage.output_tokens") {
			attrs["gen_ai.usage.output_tokens"] = outTok
		}

		resourceAttrs := map[string]any{}
		if svc := asNullableText(get("service_name")); svc != "" {
			resourceAttrs["service.name"] = svc
		}

		spans = append(spans, traceEnvelopeSpan{
			TraceID:            traceID,
			SpanID:             spanID,
			ParentSpanID:       parentSpanID,
			SpanName:           asNullableText(get("name")),
			StartTimeUnixNano:  startNano,
			EndTimeUnixNano:    endNano,
			StatusCode:         parseOTelStatusCode(get("status_code")),
			Attributes:         attrs,
			ResourceAttributes: resourceAttrs,
		})
	}

	completeness := "unknown"
	reasons := []string{}
	if truncated, _ := result["truncated"].(bool); truncated {
		completeness = "partial"
		reasons = append(reasons, "truncated")
	}
	if duplicates {
		completeness = "partial"
		reasons = append(reasons, "capture_incomplete")
	}

	return &traceEnvelope{
		Format:       traceEnvelopeFormat,
		Version:      1,
		Source:       traceEnvelopeSource,
		TraceID:      traceID,
		Completeness: completeness,
		Reasons:      reasons,
		Spans:        spans,
	}, nil
}

func safeHQLIdentifier(value string) bool {
	if value == "" {
		return false
	}
	for _, r := range value {
		if !(r >= 'a' && r <= 'z' || r >= 'A' && r <= 'Z' || r >= '0' && r <= '9' || r == '_' || r == '-') {
			return false
		}
	}
	return true
}

func normalizeHexID(raw string, expectedLen int) (string, bool) {
	trimmed := strings.TrimSpace(raw)
	if len(trimmed) != expectedLen {
		return "", false
	}
	nonZero := false
	var b strings.Builder
	b.Grow(expectedLen)
	for i := 0; i < len(trimmed); i++ {
		c := trimmed[i]
		switch {
		case c >= '0' && c <= '9':
			if c != '0' {
				nonZero = true
			}
			b.WriteByte(c)
		case c >= 'a' && c <= 'f':
			nonZero = true
			b.WriteByte(c)
		case c >= 'A' && c <= 'F':
			nonZero = true
			b.WriteByte(c + ('a' - 'A'))
		default:
			return "", false
		}
	}
	if !nonZero {
		return "", false
	}
	return b.String(), true
}

func isZeroHex(raw string) bool {
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" {
		return true
	}
	for i := 0; i < len(trimmed); i++ {
		if trimmed[i] != '0' {
			return false
		}
	}
	return true
}

func asNullableText(v any) string {
	if v == nil {
		return ""
	}
	s, ok := v.(string)
	if !ok {
		s = fmt.Sprint(v)
	}
	trimmed := strings.TrimSpace(s)
	if trimmed == "" || trimmed == "NA" || trimmed == "null" || trimmed == "<nil>" {
		return ""
	}
	return s
}

func asFiniteFloat(v any) (float64, bool) {
	switch n := v.(type) {
	case float64:
		return n, !math.IsNaN(n) && !math.IsInf(n, 0)
	case int64:
		return float64(n), true
	case int:
		return float64(n), true
	case string:
		f, err := strconv.ParseFloat(strings.TrimSpace(n), 64)
		return f, err == nil && !math.IsNaN(f) && !math.IsInf(f, 0)
	}
	return 0, false
}

func asPositiveInt(v any) (int64, bool) {
	switch n := v.(type) {
	case float64:
		if math.IsNaN(n) || math.IsInf(n, 0) || n <= 0 || math.Trunc(n) != n {
			return 0, false
		}
		return int64(n), true
	case int64:
		return n, n > 0
	case int:
		return int64(n), n > 0
	case string:
		parsed, err := strconv.ParseInt(strings.TrimSpace(n), 10, 64)
		return parsed, err == nil && parsed > 0
	}
	return 0, false
}

func parseTimestampNano(v any) *uint64 {
	if v == nil {
		return nil
	}
	switch val := v.(type) {
	case float64:
		return epochFloatToNano(val)
	case int64:
		if val <= 0 {
			return nil
		}
		return epochIntToNano(val)
	case string:
		s := strings.TrimSpace(val)
		if s == "" || s == "NA" || s == "null" {
			return nil
		}
		if iv, err := strconv.ParseInt(s, 10, 64); err == nil {
			return epochIntToNano(iv)
		}
		if fv, err := strconv.ParseFloat(s, 64); err == nil {
			return epochFloatToNano(fv)
		}
		for _, layout := range []string{
			time.RFC3339Nano,
			time.RFC3339,
			"2006-01-02 15:04:05.999999999",
			"2006-01-02 15:04:05",
			"2006-01-02T15:04:05.999999999",
			"2006-01-02T15:04:05",
		} {
			if t, err := time.Parse(layout, s); err == nil {
				ns := t.UTC().UnixNano()
				if ns < 0 {
					return nil
				}
				u := uint64(ns)
				return &u
			}
		}
	}
	return nil
}

func epochIntToNano(val int64) *uint64 {
	if val <= 0 {
		return nil
	}
	var ns uint64
	switch {
	case val < 100_000_000_000: // seconds
		ns = uint64(val) * 1_000_000_000
	case val < 100_000_000_000_000: // milliseconds
		ns = uint64(val) * 1_000_000
	case val < 100_000_000_000_000_000: // microseconds
		ns = uint64(val) * 1_000
	default: // nanoseconds
		ns = uint64(val)
	}
	return &ns
}

func epochFloatToNano(val float64) *uint64 {
	if math.IsNaN(val) || math.IsInf(val, 0) || val <= 0 {
		return nil
	}
	var ns float64
	switch {
	case val < 100_000_000_000: // seconds
		ns = val * 1_000_000_000
	case val < 100_000_000_000_000: // milliseconds
		ns = val * 1_000_000
	case val < 100_000_000_000_000_000: // microseconds
		ns = val * 1_000
	default: // nanoseconds
		ns = val
	}
	if ns > float64(math.MaxUint64) {
		return nil
	}
	u := uint64(math.Round(ns))
	return &u
}

func parseOTelStatusCode(v any) *int {
	s := strings.ToUpper(asNullableText(v))
	if s == "" {
		return nil
	}
	var code int
	switch s {
	case "0", "UNSET", "STATUS_CODE_UNSET":
		code = 0
	case "1", "OK", "STATUS_CODE_OK":
		code = 1
	case "2", "ERROR", "STATUS_CODE_ERROR":
		code = 2
	default:
		return nil
	}
	return &code
}

func parseSpanAttributes(v any) map[string]any {
	if v == nil {
		return map[string]any{}
	}
	if m, ok := v.(map[string]any); ok {
		out := make(map[string]any, len(m))
		for k, val := range m {
			out[k] = val
		}
		return out
	}
	if s, ok := v.(string); ok {
		trimmed := strings.TrimSpace(s)
		if trimmed == "" || trimmed == "NA" || trimmed == "null" {
			return map[string]any{}
		}
		var parsed map[string]any
		if json.Unmarshal([]byte(trimmed), &parsed) == nil && parsed != nil {
			return parsed
		}
	}
	return map[string]any{}
}

func hasAnyKey(m map[string]any, keys ...string) bool {
	for _, k := range keys {
		if _, ok := m[k]; ok {
			return true
		}
	}
	return false
}

func mergeMissingAttribute(m map[string]any, key, value string, alreadySet bool) {
	if value == "" || alreadySet {
		return
	}
	m[key] = value
}
