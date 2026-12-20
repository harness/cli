// Copyright © 2026 Harness Inc.
// SPDX-License-Identifier: Apache-2.0

package gitops

import (
	"bytes"
	"encoding/json"
	"strings"
	"testing"
	"time"

	"github.com/harness/cli/v3/pkg/cmdctx"
)

func TestParseMetricsReportOptions(t *testing.T) {
	now := time.Date(2026, 12, 17, 12, 0, 0, 0, time.UTC)
	ctx := &cmdctx.Ctx{FlagValues: map[string]any{
		"last": "1h", "quantile": "all", "source": "gitops-agent",
		"metric": []string{"cpu_percent"},
	}}
	opts, err := parseMetricsReportOptions(ctx, now)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Join(opts.quantiles, ",") != "p50,p95,p99" {
		t.Fatalf("unexpected options: %#v", opts)
	}
	ctx.FlagValues["quantile"] = "p90"
	if _, err := parseMetricsReportOptions(ctx, now); err == nil {
		t.Fatal("expected invalid quantile error")
	}
}

func TestSelectMetricDefinitions(t *testing.T) {
	configured := []metricDefinition{
		{Name: "cpu_percent", Source: ""},
		{Name: "cpu_percent", Source: "gitops-agent"},
		{Name: "process_memory_bytes", Source: "gitops-agent"},
		{Name: "cpu_percent", Source: "argocd-repo-server"},
	}
	got, err := selectMetricDefinitions(configured, metricsReportOptions{source: "gitops-agent"})
	if err != nil || len(got) != 2 {
		t.Fatalf("got %#v, %v; want two deduplicated definitions", got, err)
	}
	if _, err := selectMetricDefinitions(configured, metricsReportOptions{metricNames: []string{"missing"}}); err == nil {
		t.Fatal("expected unknown metric error")
	}
	if _, err := selectMetricDefinitions(configured, metricsReportOptions{source: "missing"}); err == nil {
		t.Fatal("expected unknown source error")
	}
	got, err = selectMetricDefinitions(nil, metricsReportOptions{metricNames: []string{"cpu_percent"}})
	if err != nil || len(got) != 0 {
		t.Fatalf("empty config: got %#v, %v", got, err)
	}
}

func TestBuildMetricsReport(t *testing.T) {
	now := time.Date(2026, 12, 17, 12, 0, 0, 0, time.UTC)
	received := now.Add(-3 * time.Minute)
	started := now.Add(-time.Hour)
	definitions := []metricDefinition{
		{Name: "cpu_percent", Type: "counter", Unit: "percent", Source: "gitops-agent"},
		{Name: "reconciler_duration", Type: "histogram", Unit: "milliseconds", Source: "gitops-agent"},
	}
	latest := metricsLatestResponse{Snapshots: []metricLatestSnapshot{{
		Source: "gitops-agent", ReceivedAt: &received, ReporterStartedAt: &started,
		Values: []metricLatestValue{
			{Name: "cpu_percent"},
			{Name: "reconciler_duration", P50: 1, P95: 2, P99: 3},
			{Name: "not_configured", Value: 100},
		},
	}}}
	history := metricsHistoryResponse{Content: []metricHistoryPoint{
		{Source: "gitops-agent", ReceivedAt: now.Add(-time.Minute), Values: map[string]float64{
			"cpu_percent": 2, "reconciler_duration_p50": 40, "reconciler_duration_p95": 50, "reconciler_duration_p99": 60,
		}},
		{Source: "argocd-repo-server", ReceivedAt: now, Values: map[string]float64{"cpu_percent": 100}},
		{Source: "gitops-agent", ReceivedAt: now.Add(-2 * time.Minute), Values: map[string]float64{}},
		{Source: "gitops-agent", ReceivedAt: now.Add(-3 * time.Minute), Values: map[string]float64{
			"cpu_percent": 0, "reconciler_duration_p50": 10, "reconciler_duration_p95": 20, "reconciler_duration_p99": 30,
		}},
	}}
	opts := metricsReportOptions{start: now.Add(-time.Hour), end: now, quantiles: []string{"p50", "p95", "p99"}}
	report := buildMetricsReport("agent-a", definitions, latest, history, opts, now)
	if len(report.Live) != 2 || len(report.History) != 4 {
		t.Fatalf("got %d live and %d history rows", len(report.Live), len(report.History))
	}

	live := map[string]metricLiveRow{}
	for _, row := range report.Live {
		live[row.Metric] = row
	}
	if live["cpu_percent"].Value == nil || *live["cpu_percent"].Value != 0 || !live["cpu_percent"].Stale {
		t.Errorf("zero gauge or stale status was lost: %#v", live["cpu_percent"])
	}
	if row := live["reconciler_duration"]; row.Value != nil || row.P50 == nil || *row.P50 != 1 || *row.P95 != 2 || *row.P99 != 3 {
		t.Errorf("unexpected histogram live row: %#v", row)
	}

	historyRows := map[string]metricHistoryRow{}
	for _, row := range report.History {
		historyRows[row.Metric+row.Quantile] = row
	}
	cpu := historyRows["cpu_percent"]
	if cpu.Last != 2 || cpu.Min != 0 || cpu.Average != 1 || cpu.Max != 2 || cpu.Samples != 2 {
		t.Errorf("wrong gauge statistics: %#v", cpu)
	}
	if !cpu.LastTime.Equal(now.Add(-time.Minute)) {
		t.Errorf("last sample time = %s", cpu.LastTime)
	}
	p99 := historyRows["reconciler_durationp99"]
	if p99.Last != 60 || p99.Min != 30 || p99.Average != 45 || p99.Max != 60 || p99.Samples != 2 {
		t.Errorf("wrong p99 statistics: %#v", p99)
	}

	encoded, err := json.Marshal(live["cpu_percent"])
	if err != nil || !strings.Contains(string(encoded), `"value":0`) {
		t.Errorf("zero value missing from JSON: %s, %v", encoded, err)
	}
	var out bytes.Buffer
	if err := renderMetricsReport(&out, report, false); err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{"LIVE", "HISTORY", "STALE", "0.0%", "▁█"} {
		if !strings.Contains(out.String(), want) {
			t.Errorf("output missing %q:\n%s", want, out.String())
		}
	}
}

func TestBuildMetricsReportEmptyArrays(t *testing.T) {
	report := buildMetricsReport("agent-a", nil, metricsLatestResponse{}, metricsHistoryResponse{}, metricsReportOptions{}, time.Time{})
	encoded, err := json.Marshal(report)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(encoded), `"live":[]`) || !strings.Contains(string(encoded), `"history":[]`) {
		t.Fatalf("empty collections must be arrays: %s", encoded)
	}
}

func TestMetricTrendAndFormatting(t *testing.T) {
	values := make([]float64, 100)
	for i := range values {
		values[i] = float64(i)
	}
	trend := downsampleMetricValues(values, 24)
	if len(trend) != 24 || trend[len(trend)-1] != 99 {
		t.Fatalf("downsampling lost the latest sample: %#v", trend)
	}
	if got := metricSparkline([]float64{2, 2}); got != "▁▁" {
		t.Errorf("flat sparkline = %q", got)
	}
	if got := metricSparkline([]float64{0, 1}); got != "▁█" {
		t.Errorf("sparkline = %q", got)
	}
	for _, tt := range []struct {
		value float64
		unit  string
		want  string
	}{
		{1.25, "percent", "1.2%"},
		{1024, "bytes", "1.0 KiB"},
		{1500, "milliseconds", "1.50 s"},
		{12.5, "milliseconds", "12.5 ms"},
		{0, "raw", "0"},
	} {
		if got := formatMetricValue(tt.value, tt.unit); got != tt.want {
			t.Errorf("formatMetricValue(%v, %q) = %q, want %q", tt.value, tt.unit, got, tt.want)
		}
	}
}

func TestRenderMetricsReportEmptySections(t *testing.T) {
	live := []metricLiveRow{{Source: "gitops-agent", Metric: "cpu_percent"}}
	history := []metricHistoryRow{{Source: "gitops-agent", Metric: "cpu_percent", Samples: 1}}
	tests := []struct {
		name         string
		report       metricsReport
		wantContains []string
		wantMissing  []string
	}{
		{"history only", metricsReport{History: history},
			[]string{"LIVE\nNo live values", "HISTORY"}, []string{"No stored samples", "No metric data"}},
		{"live only", metricsReport{Live: live},
			[]string{"LIVE", "HISTORY\nNo stored samples"}, []string{"No live values", "No metric data"}},
		{"both empty", metricsReport{},
			[]string{"No metric data is available"}, []string{"No live values", "No stored samples"}},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			var out bytes.Buffer
			if err := renderMetricsReport(&out, tc.report, false); err != nil {
				t.Fatal(err)
			}
			for _, want := range tc.wantContains {
				if !strings.Contains(out.String(), want) {
					t.Errorf("output missing %q:\n%s", want, out.String())
				}
			}
			for _, absent := range tc.wantMissing {
				if strings.Contains(out.String(), absent) {
					t.Errorf("output has unexpected %q:\n%s", absent, out.String())
				}
			}
		})
	}
}

func TestBuildMetricsReportMetricsWithoutSamples(t *testing.T) {
	now := time.Date(2026, 12, 17, 12, 0, 0, 0, time.UTC)
	definitions := []metricDefinition{
		{Name: "cpu_percent", Type: "counter", Unit: "percent", Source: "gitops-agent"},
		{Name: "app_reconcile", Type: "histogram", Unit: "milliseconds", Source: "gitops-agent"},
	}
	opts := metricsReportOptions{quantiles: []string{"p50", "p95", "p99"}}
	withData := metricsHistoryResponse{Content: []metricHistoryPoint{
		{Source: "gitops-agent", ReceivedAt: now, Values: map[string]float64{"cpu_percent": 2}},
	}}

	report := buildMetricsReport("agent-a", definitions, metricsLatestResponse{}, withData, opts, now)
	if len(report.History) != 2 {
		t.Fatalf("want the metric with data plus one row for the empty histogram, got %#v", report.History)
	}
	empty := report.History[1]
	if empty.Metric != "app_reconcile" || empty.Samples != 0 || empty.Quantile != "" {
		t.Errorf("unexpected row for the metric without samples: %#v", empty)
	}
	var out bytes.Buffer
	if err := renderMetricsReport(&out, report, false); err != nil {
		t.Fatal(err)
	}
	if line := lineContaining(out.String(), "app_reconcile"); strings.Contains(line, "0.0 ms") || !strings.Contains(line, "-") {
		t.Errorf("no-sample row must show dashes, not zero values: %q", line)
	}

	none := buildMetricsReport("agent-a", definitions, metricsLatestResponse{}, metricsHistoryResponse{}, opts, now)
	if len(none.History) != 0 {
		t.Errorf("an agent with no data at all must stay empty, got %#v", none.History)
	}
}

func lineContaining(text, substr string) string {
	for _, line := range strings.Split(text, "\n") {
		if strings.Contains(line, substr) {
			return line
		}
	}
	return ""
}
