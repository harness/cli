// Copyright © 2026 Harness Inc.
// SPDX-License-Identifier: Apache-2.0

package gitops

import (
	"encoding/json"
	"fmt"
	"io"
	"maps"
	"math"
	"slices"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/jedib0t/go-pretty/v6/table"

	"github.com/harness/cli/v3/pkg/cmdctx"
	"github.com/harness/cli/v3/pkg/exprenv"
	"github.com/harness/cli/v3/pkg/format"
	"github.com/harness/cli/v3/pkg/registry"
	"github.com/harness/cli/v3/pkg/spec"
)

const (
	metricsReportWorkflowID = "gitops_agent_metrics_report"
	metricsReportPath       = "/gitops/api/v1/agents/{{ctx.id}}/metrics"
	metricsTrendSamples     = 24
	metricsStaleAfter       = 2 * time.Minute
)

type metricsReportOptions struct {
	start       time.Time
	end         time.Time
	source      string
	metricNames []string
	quantiles   []string
}

type metricDefinition struct {
	Name        string `json:"name"`
	DisplayName string `json:"displayName"`
	Type        string `json:"type"`
	Unit        string `json:"unit"`
	Source      string `json:"source"`
}

type metricsConfigResponse struct {
	Metrics []metricDefinition `json:"metrics"`
}

type metricsLatestResponse struct {
	Snapshots []metricLatestSnapshot `json:"snapshots"`
}

type metricLatestSnapshot struct {
	Source            string              `json:"source"`
	ReceivedAt        *time.Time          `json:"receivedAt"`
	ReporterStartedAt *time.Time          `json:"reporterStartedAt"`
	Values            []metricLatestValue `json:"values"`
}

type metricLatestValue struct {
	Name  string  `json:"name"`
	Value float64 `json:"value"`
	P50   float64 `json:"p50"`
	P95   float64 `json:"p95"`
	P99   float64 `json:"p99"`
}

type metricsHistoryResponse struct {
	Content []metricHistoryPoint `json:"content"`
}

type metricHistoryPoint struct {
	Source     string             `json:"source"`
	ReceivedAt time.Time          `json:"receivedAt"`
	Values     map[string]float64 `json:"values"`
}

type metricsReport struct {
	Agent       string             `json:"agent"`
	StartTime   time.Time          `json:"startTime"`
	EndTime     time.Time          `json:"endTime"`
	GeneratedAt time.Time          `json:"generatedAt"`
	Live        []metricLiveRow    `json:"live"`
	History     []metricHistoryRow `json:"history"`
}

type metricLiveRow struct {
	Source            string     `json:"source"`
	Metric            string     `json:"metric"`
	DisplayName       string     `json:"displayName"`
	Unit              string     `json:"unit"`
	Value             *float64   `json:"value,omitempty"`
	P50               *float64   `json:"p50,omitempty"`
	P95               *float64   `json:"p95,omitempty"`
	P99               *float64   `json:"p99,omitempty"`
	ReceivedAt        *time.Time `json:"receivedAt,omitempty"`
	ReporterStartedAt *time.Time `json:"reporterStartedAt,omitempty"`
	Stale             bool       `json:"stale"`
}

type metricHistoryRow struct {
	Source      string    `json:"source"`
	Metric      string    `json:"metric"`
	DisplayName string    `json:"displayName"`
	Unit        string    `json:"unit"`
	Quantile    string    `json:"quantile,omitempty"`
	Last        float64   `json:"last"`
	Min         float64   `json:"min"`
	Average     float64   `json:"average"`
	Max         float64   `json:"max"`
	Samples     int       `json:"samples"`
	LastTime    time.Time `json:"lastTime"`
	Trend       []float64 `json:"trend"`
}

func getGitopsMetricsReport(ctx *cmdctx.Ctx) error {
	now := time.Now().UTC()
	opts, err := parseMetricsReportOptions(ctx, now)
	if err != nil {
		return err
	}

	var config metricsConfigResponse
	if err := fetchMetricsResponse(ctx, metricsReportEndpoint("/config", nil), &config); err != nil {
		return fmt.Errorf("get agent metrics config: %w", err)
	}
	definitions, err := selectMetricDefinitions(config.Metrics, opts)
	if err != nil {
		return err
	}

	var latest metricsLatestResponse
	if len(definitions) > 0 {
		query := map[string]string{"names": "multiparam(flags.metric)"}
		if err := fetchMetricsResponse(ctx, metricsReportEndpoint("/latest/values", query), &latest); err != nil {
			return fmt.Errorf("get latest agent metrics: %w", err)
		}
	}

	var history metricsHistoryResponse
	if len(definitions) > 0 {
		query := map[string]string{
			"source":    "flags.source",
			"startTime": strconv.Quote(opts.start.UTC().Format(time.RFC3339)),
			"endTime":   strconv.Quote(opts.end.UTC().Format(time.RFC3339)),
		}
		if err := fetchMetricsResponse(ctx, metricsReportEndpoint("", query), &history); err != nil {
			return fmt.Errorf("get agent metrics history: %w", err)
		}
	}

	report := buildMetricsReport(ctx.Id, definitions, latest, history, opts, now)
	textFormatter := func(w io.Writer, _ cmdctx.DataAccessor) error {
		return renderMetricsReport(w, report, ctx.FormatFlags.NoHeaders)
	}
	return format.FormatSingleOutput(ctx.FormatFlags, ctx.IsPty, report, "it", "it", nil, textFormatter, exprenv.Make(ctx))
}

func parseMetricsReportOptions(ctx *cmdctx.Ctx, now time.Time) (metricsReportOptions, error) {
	start, end, err := metricsReportRange(ctx, now)
	if err != nil {
		return metricsReportOptions{}, err
	}
	quantiles := []string{cmdctx.GetString(ctx.FlagValues, "quantile")}
	if quantiles[0] == "" {
		quantiles[0] = "p99"
	}
	if quantiles[0] == "all" {
		quantiles = []string{"p50", "p95", "p99"}
	} else if quantiles[0] != "p50" && quantiles[0] != "p95" && quantiles[0] != "p99" {
		return metricsReportOptions{}, fmt.Errorf("--quantile %q must be one of p50, p95, p99, all", quantiles[0])
	}
	return metricsReportOptions{
		start:       start,
		end:         end,
		source:      cmdctx.GetString(ctx.FlagValues, "source"),
		metricNames: cmdctx.GetStringSlice(ctx.FlagValues, "metric"),
		quantiles:   quantiles,
	}, nil
}

func metricsReportEndpoint(suffix string, query map[string]string) *spec.EndpointSpec {
	params := map[string]string{"drIdentifier": `flags["dr-id"]`}
	maps.Copy(params, query)
	return &spec.EndpointSpec{Path: metricsReportPath + suffix, QueryParams: params}
}

func fetchMetricsResponse(ctx *cmdctx.Ctx, endpoint *spec.EndpointSpec, target any) error {
	raw, err := registry.CallEndpoint(ctx, endpoint)
	if err != nil {
		return err
	}
	encoded, err := json.Marshal(raw)
	if err != nil {
		return fmt.Errorf("encode response for decoding: %w", err)
	}
	if err := json.Unmarshal(encoded, target); err != nil {
		return fmt.Errorf("decode response: %w", err)
	}
	return nil
}

func selectMetricDefinitions(configured []metricDefinition, opts metricsReportOptions) ([]metricDefinition, error) {
	selectedNames := make(map[string]bool, len(opts.metricNames))
	for _, name := range opts.metricNames {
		selectedNames[name] = true
	}
	definitions := make([]metricDefinition, 0, len(configured))
	seen := make(map[string]bool)
	foundNames := make(map[string]bool)
	for _, definition := range configured {
		definition.Source = normalizeMetricSource(definition.Source)
		if definition.Name == "" || (opts.source != "" && definition.Source != opts.source) {
			continue
		}
		key := definition.Source + "\x00" + definition.Name
		if seen[key] {
			continue
		}
		seen[key] = true
		foundNames[definition.Name] = true
		if len(selectedNames) == 0 || selectedNames[definition.Name] {
			definitions = append(definitions, definition)
		}
	}
	if len(configured) > 0 {
		for _, name := range opts.metricNames {
			if !foundNames[name] {
				return nil, fmt.Errorf("metric %q is not configured for the selected source", name)
			}
		}
	}
	if opts.source != "" && len(configured) > 0 && len(seen) == 0 {
		return nil, fmt.Errorf("source %q has no configured metrics", opts.source)
	}
	sort.Slice(definitions, func(i, j int) bool {
		if definitions[i].Source != definitions[j].Source {
			return definitions[i].Source < definitions[j].Source
		}
		return definitions[i].Name < definitions[j].Name
	})
	return definitions, nil
}

func buildMetricsReport(agent string, definitions []metricDefinition, latest metricsLatestResponse, history metricsHistoryResponse, opts metricsReportOptions, now time.Time) metricsReport {
	report := metricsReport{Agent: agent, StartTime: opts.start, EndTime: opts.end, GeneratedAt: now, Live: []metricLiveRow{}, History: []metricHistoryRow{}}
	definitionByKey := make(map[string]metricDefinition, len(definitions))
	for _, definition := range definitions {
		definitionByKey[definition.Source+"\x00"+definition.Name] = definition
	}
	for _, snapshot := range latest.Snapshots {
		source := normalizeMetricSource(snapshot.Source)
		for _, value := range snapshot.Values {
			definition, ok := definitionByKey[source+"\x00"+value.Name]
			if !ok {
				continue
			}
			row := metricLiveRow{
				Source: source, Metric: value.Name, DisplayName: definition.DisplayName, Unit: definition.Unit,
				ReceivedAt: snapshot.ReceivedAt, ReporterStartedAt: snapshot.ReporterStartedAt,
				Stale: snapshot.ReceivedAt == nil || now.Sub(*snapshot.ReceivedAt) > metricsStaleAfter,
			}
			if definition.Type == "histogram" {
				row.P50, row.P95, row.P99 = &value.P50, &value.P95, &value.P99
			} else {
				row.Value = &value.Value
			}
			report.Live = append(report.Live, row)
		}
	}
	sort.Slice(report.Live, func(i, j int) bool {
		if report.Live[i].Source != report.Live[j].Source {
			return report.Live[i].Source < report.Live[j].Source
		}
		return report.Live[i].Metric < report.Live[j].Metric
	})

	sort.SliceStable(history.Content, func(i, j int) bool {
		return history.Content[i].ReceivedAt.Before(history.Content[j].ReceivedAt)
	})
	var noSamples []metricHistoryRow
	for _, definition := range definitions {
		quantiles := []string{""}
		if definition.Type == "histogram" {
			quantiles = opts.quantiles
		}
		for _, quantile := range quantiles {
			if row, ok := buildMetricHistoryRow(definition, quantile, history.Content); ok {
				report.History = append(report.History, row)
			} else {
				noSamples = append(noSamples, metricHistoryRow{
					Source: definition.Source, Metric: definition.Name, DisplayName: definition.DisplayName,
					Unit: definition.Unit, Quantile: quantile, Trend: []float64{},
				})
			}
		}
	}
	if len(report.History) > 0 {
		report.History = append(report.History, noSamples...)
	}
	return report
}

func buildMetricHistoryRow(definition metricDefinition, quantile string, points []metricHistoryPoint) (metricHistoryRow, bool) {
	key := definition.Name
	if quantile != "" {
		key += "_" + quantile
	}
	row := metricHistoryRow{
		Source: definition.Source, Metric: definition.Name, DisplayName: definition.DisplayName,
		Unit: definition.Unit, Quantile: quantile,
	}
	values := make([]float64, 0, len(points))
	for _, point := range points {
		if normalizeMetricSource(point.Source) != definition.Source {
			continue
		}
		value, ok := point.Values[key]
		if !ok || math.IsNaN(value) || math.IsInf(value, 0) {
			continue
		}
		if len(values) == 0 || value < row.Min {
			row.Min = value
		}
		if len(values) == 0 || value > row.Max {
			row.Max = value
		}
		values = append(values, value)
		row.Average += value
		row.Last = value
		row.LastTime = point.ReceivedAt
	}
	if len(values) == 0 {
		return metricHistoryRow{}, false
	}
	row.Samples = len(values)
	row.Average /= float64(len(values))
	row.Trend = downsampleMetricValues(values, metricsTrendSamples)
	return row, true
}

func downsampleMetricValues(values []float64, limit int) []float64 {
	if len(values) <= limit {
		return append([]float64(nil), values...)
	}
	sampled := make([]float64, limit)
	for i := range limit {
		bucket := values[i*len(values)/limit : (i+1)*len(values)/limit]
		sampled[i] = slices.Max(bucket)
	}
	return sampled
}

func normalizeMetricSource(source string) string {
	if source == "" {
		return "gitops-agent"
	}
	return source
}

func renderMetricsReport(w io.Writer, report metricsReport, noHeaders bool) error {
	fmt.Fprintf(w, "Agent: %s\nRange: %s to %s\n", report.Agent, report.StartTime.UTC().Format(time.RFC3339), report.EndTime.UTC().Format(time.RFC3339))
	if len(report.Live) > 0 {
		fmt.Fprintln(w, "\nLIVE")
		rows := make([]table.Row, 0, len(report.Live))
		for _, row := range report.Live {
			status := "-"
			if row.Stale {
				status = "STALE"
			}
			rows = append(rows, table.Row{
				row.Source, row.Metric, formatOptionalMetricValue(row.Value, row.Unit),
				formatOptionalMetricValue(row.P50, row.Unit), formatOptionalMetricValue(row.P95, row.Unit),
				formatOptionalMetricValue(row.P99, row.Unit), formatMetricAge(row.ReceivedAt, report.GeneratedAt),
				formatMetricAge(row.ReporterStartedAt, report.GeneratedAt), status,
			})
		}
		renderMetricTable(w, noHeaders, table.Row{"SOURCE", "METRIC", "VALUE", "P50", "P95", "P99", "REPORTED", "STARTED", "STATUS"}, rows)
	} else if len(report.History) > 0 {
		fmt.Fprintln(w, "\nLIVE\nNo live values: the agent has not reported any.")
	}
	if len(report.History) > 0 {
		fmt.Fprintln(w, "\nHISTORY")
		rows := make([]table.Row, 0, len(report.History))
		for _, row := range report.History {
			quantile := row.Quantile
			if quantile == "" {
				quantile = "-"
			}
			if row.Samples == 0 {
				rows = append(rows, table.Row{row.Source, row.Metric, quantile, "", "-", "-", "-", "-", 0})
				continue
			}
			rows = append(rows, table.Row{
				row.Source, row.Metric, quantile, metricSparkline(row.Trend),
				formatMetricValue(row.Last, row.Unit), formatMetricValue(row.Min, row.Unit),
				formatMetricValue(row.Average, row.Unit), formatMetricValue(row.Max, row.Unit), row.Samples,
			})
		}
		renderMetricTable(w, noHeaders, table.Row{"SOURCE", "METRIC", "QUANTILE", "TREND", "LAST", "MIN", "AVG", "MAX", "SAMPLES"}, rows)
	} else if len(report.Live) > 0 {
		fmt.Fprintln(w, "\nHISTORY\nNo stored samples in this range.")
	}
	if len(report.Live) == 0 && len(report.History) == 0 {
		fmt.Fprintln(w, "\nNo metric data is available for this agent and range.")
	}
	return nil
}

func renderMetricTable(w io.Writer, noHeaders bool, header table.Row, rows []table.Row) {
	t := format.NewTable()
	t.SetOutputMirror(w)
	if !noHeaders {
		t.AppendHeader(header)
	}
	t.AppendRows(rows)
	t.Render()
}

func metricSparkline(values []float64) string {
	if len(values) == 0 {
		return ""
	}
	minValue, maxValue := values[0], values[0]
	for _, value := range values[1:] {
		minValue = min(minValue, value)
		maxValue = max(maxValue, value)
	}
	if minValue == maxValue {
		return strings.Repeat("▁", len(values))
	}
	blocks := []rune("▁▂▃▄▅▆▇█")
	var out strings.Builder
	for _, value := range values {
		index := int((value - minValue) / (maxValue - minValue) * float64(len(blocks)-1))
		out.WriteRune(blocks[index])
	}
	return out.String()
}

func formatOptionalMetricValue(value *float64, unit string) string {
	if value == nil {
		return "-"
	}
	return formatMetricValue(*value, unit)
}

func formatMetricValue(value float64, unit string) string {
	switch unit {
	case "percent":
		return fmt.Sprintf("%.1f%%", value)
	case "bytes":
		units := []string{"B", "KiB", "MiB", "GiB", "TiB"}
		unitIndex := 0
		for math.Abs(value) >= 1024 && unitIndex < len(units)-1 {
			value /= 1024
			unitIndex++
		}
		if unitIndex == 0 {
			return fmt.Sprintf("%.0f B", value)
		}
		return fmt.Sprintf("%.1f %s", value, units[unitIndex])
	case "milliseconds":
		if math.Abs(value) >= 1000 {
			return fmt.Sprintf("%.2f s", value/1000)
		}
		return fmt.Sprintf("%.1f ms", value)
	default:
		return strconv.FormatFloat(math.Round(value*100)/100, 'f', -1, 64)
	}
}

func formatMetricAge(timestamp *time.Time, now time.Time) string {
	if timestamp == nil {
		return "-"
	}
	age := now.Sub(*timestamp).Round(time.Second)
	if age < 0 {
		age = 0
	}
	if age >= 24*time.Hour {
		return fmt.Sprintf("%dd ago", int(age/(24*time.Hour)))
	}
	return age.String() + " ago"
}
