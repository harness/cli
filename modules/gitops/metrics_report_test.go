// Copyright © 2026 Harness Inc.
// SPDX-License-Identifier: Apache-2.0

package gitops

import (
	"bytes"
	"encoding/json"
	"fmt"
	"maps"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"slices"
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
	spiky := make([]float64, 100)
	spiky[10] = 50
	if trend := downsampleMetricValues(spiky, 24); slices.Max(trend) != 50 {
		t.Errorf("downsampling dropped a spike that MAX reports: %#v", trend)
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
		{512, "bytes", "512 B"},
		{1024, "bytes", "1.0 KiB"},
		{2 << 50, "bytes", "2048.0 TiB"},
		{1500, "milliseconds", "1.50 s"},
		{12.5, "milliseconds", "12.5 ms"},
		{0, "raw", "0"},
		{3, "raw", "3"},
		{1.0 / 3, "raw", "0.33"},
		{1234567, "raw", "1234567"},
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

func TestRenderMetricsReportLiveColumns(t *testing.T) {
	now := time.Date(2026, 12, 17, 12, 0, 0, 0, time.UTC)
	fresh, old, started := now.Add(-30*time.Second), now.Add(-5*time.Minute), now.Add(-time.Hour)
	value, p50, p95, p99 := 1.5, 1.0, 2.0, 3.0
	report := metricsReport{GeneratedAt: now, Live: []metricLiveRow{
		{Source: "gitops-agent", Metric: "cpu_percent", Unit: "percent", Value: &value, ReceivedAt: &fresh},
		{Source: "gitops-agent", Metric: "reconciler_duration", Unit: "milliseconds", P50: &p50, P95: &p95, P99: &p99,
			ReceivedAt: &old, ReporterStartedAt: &started, Stale: true},
	}}
	var out bytes.Buffer
	if err := renderMetricsReport(&out, report, false); err != nil {
		t.Fatal(err)
	}
	for metric, want := range map[string]string{
		"cpu_percent":         "gitops-agent cpu_percent 1.5% - - - 30s ago - -",
		"reconciler_duration": "gitops-agent reconciler_duration - 1.0 ms 2.0 ms 3.0 ms 5m0s ago 1h0m0s ago STALE",
	} {
		if got := strings.Join(strings.Fields(lineContaining(out.String(), metric)), " "); got != want {
			t.Errorf("%s row = %q, want %q", metric, got, want)
		}
	}
}

func TestBuildMetricsReportMetricsWithoutSamples(t *testing.T) {
	now := time.Date(2026, 12, 17, 12, 0, 0, 0, time.UTC)
	gauge := metricDefinition{Name: "cpu_percent", Type: "gauge", Unit: "percent", Source: "gitops-agent"}
	histogram := metricDefinition{Name: "app_reconcile", Type: "histogram", Unit: "milliseconds", Source: "gitops-agent"}
	history := func(values map[string]float64) metricsHistoryResponse {
		return metricsHistoryResponse{Content: []metricHistoryPoint{{Source: "gitops-agent", ReceivedAt: now, Values: values}}}
	}
	all := []string{"p50", "p95", "p99"}
	tests := []struct {
		name      string
		quantiles []string
		history   metricsHistoryResponse
		want      []string
	}{
		{"empty histogram gets one row per requested quantile", all,
			history(map[string]float64{"cpu_percent": 2}),
			[]string{"cpu_percent/=1", "app_reconcile/p50=0", "app_reconcile/p95=0", "app_reconcile/p99=0"}},
		{"empty histogram with the default quantile", []string{"p99"},
			history(map[string]float64{"cpu_percent": 2}),
			[]string{"cpu_percent/=1", "app_reconcile/p99=0"}},
		{"histogram missing some quantiles", all,
			history(map[string]float64{"cpu_percent": 2, "app_reconcile_p99": 5}),
			[]string{"app_reconcile/p99=1", "cpu_percent/=1", "app_reconcile/p50=0", "app_reconcile/p95=0"}},
		{"empty gauge has no quantile", all,
			history(map[string]float64{"app_reconcile_p50": 1, "app_reconcile_p95": 2, "app_reconcile_p99": 3}),
			[]string{"app_reconcile/p50=1", "app_reconcile/p95=1", "app_reconcile/p99=1", "cpu_percent/=0"}},
		{"no data at all stays empty", all, metricsHistoryResponse{}, nil},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			opts := metricsReportOptions{quantiles: tc.quantiles}
			report := buildMetricsReport("agent-a", []metricDefinition{histogram, gauge}, metricsLatestResponse{}, tc.history, opts, now)
			var got []string
			for _, row := range report.History {
				got = append(got, fmt.Sprintf("%s/%s=%d", row.Metric, row.Quantile, row.Samples))
			}
			if strings.Join(got, " ") != strings.Join(tc.want, " ") {
				t.Errorf("rows = %v, want %v", got, tc.want)
			}
		})
	}
}

func TestRenderMetricsReportRowWithoutSamples(t *testing.T) {
	report := metricsReport{History: []metricHistoryRow{
		{Source: "gitops-agent", Metric: "cpu_percent", Unit: "percent", Samples: 1, Trend: []float64{2}},
		{Source: "gitops-agent", Metric: "app_reconcile", Unit: "milliseconds", Quantile: "p99", Trend: []float64{}},
	}}
	var out bytes.Buffer
	if err := renderMetricsReport(&out, report, false); err != nil {
		t.Fatal(err)
	}
	line := strings.Fields(lineContaining(out.String(), "app_reconcile"))
	if want := []string{"gitops-agent", "app_reconcile", "p99", "-", "-", "-", "-", "0"}; strings.Join(line, " ") != strings.Join(want, " ") {
		t.Errorf("no-sample row = %v, want %v", line, want)
	}
	encoded, err := json.Marshal(report.History[1])
	if err != nil || !strings.Contains(string(encoded), `"quantile":"p99"`) || !strings.Contains(string(encoded), `"samples":0`) {
		t.Errorf("no-sample JSON row lost its quantile or sample count: %s, %v", encoded, err)
	}
}

func TestGetGitopsMetricsReport(t *testing.T) {
	const base = "/gitops/api/v1/agents/my-agent/metrics"
	config := jsonOf(map[string]any{"metrics": []map[string]any{
		{"name": "cpu_percent", "type": "gauge", "unit": "percent"},
		{"name": "reconciler_duration", "type": "histogram", "unit": "milliseconds", "source": "gitops-agent"},
		{"name": "cpu_percent", "type": "gauge", "unit": "percent", "source": "argocd-repo-server"},
	}})
	latest := jsonOf(map[string]any{"snapshots": []map[string]any{{
		"source": "gitops-agent", "receivedAt": "2026-12-17T11:59:00Z",
		"values": []map[string]any{{"name": "cpu_percent", "value": 1.5}},
	}}})
	history := jsonOf(map[string]any{"content": []map[string]any{{
		"source": "gitops-agent", "receivedAt": "2026-12-17T11:00:00Z",
		"values": map[string]any{"cpu_percent": 2, "reconciler_duration_p99": 7},
	}}})
	rangeFlags := map[string]any{"start-time": "2026-12-17T10:00:00Z", "end-time": "2026-12-17T12:00:00Z"}

	tests := []struct {
		name       string
		flags      map[string]any
		responses  map[string][]byte
		failPath   string
		wantErr    string
		wantPaths  []string
		wantQuery  map[string]map[string][]string
		wantOutput []string
	}{
		{
			name: "fetches config, latest and history with the selected filters",
			flags: map[string]any{
				"metric": []string{"cpu_percent", "reconciler_duration"}, "source": "gitops-agent", "dr-id": "dr-1",
			},
			responses: map[string][]byte{base + "/config": config, base + "/latest/values": latest, base: history},
			wantPaths: []string{base + "/config", base + "/latest/values", base},
			wantQuery: map[string]map[string][]string{
				base + "/config":        {"drIdentifier": {"dr-1"}},
				base + "/latest/values": {"names": {"cpu_percent", "reconciler_duration"}, "drIdentifier": {"dr-1"}},
				base: {
					"startTime": {"2026-12-17T10:00:00Z"}, "endTime": {"2026-12-17T12:00:00Z"},
					"source": {"gitops-agent"}, "drIdentifier": {"dr-1"},
				},
			},
			wantOutput: []string{`"metric":"cpu_percent"`, `"value":1.5`, `"quantile":"p99"`, `"last":7`},
		},
		{
			name:      "unknown metric stops before fetching values",
			flags:     map[string]any{"metric": []string{"missing"}},
			responses: map[string][]byte{base + "/config": config},
			wantErr:   `metric "missing" is not configured`,
			wantPaths: []string{base + "/config"},
		},
		{
			name:       "agent without configured metrics skips the value calls",
			responses:  map[string][]byte{base + "/config": jsonOf(map[string]any{"metrics": []any{}})},
			wantPaths:  []string{base + "/config"},
			wantOutput: []string{`"live":[]`, `"history":[]`},
		},
		{
			name:     "config failure",
			failPath: base + "/config",
			wantErr:  "get agent metrics config",
		},
		{
			name:      "history failure",
			responses: map[string][]byte{base + "/config": config, base + "/latest/values": latest},
			failPath:  base,
			wantErr:   "get agent metrics history",
		},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			local := time.Local
			time.Local = time.FixedZone("IST", 5*3600+1800)
			t.Cleanup(func() { time.Local = local })
			var paths []string
			queries := map[string]url.Values{}
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				paths = append(paths, r.URL.Path)
				queries[r.URL.Path] = r.URL.Query()
				w.Header().Set("Content-Type", "application/json")
				if r.URL.Path == tc.failPath {
					w.WriteHeader(http.StatusInternalServerError)
					w.Write([]byte(`{"message":"boom"}`))
					return
				}
				body, ok := tc.responses[r.URL.Path]
				if !ok {
					w.WriteHeader(http.StatusNotFound)
					return
				}
				w.Write(body)
			}))
			defer srv.Close()

			flags := map[string]any{}
			maps.Copy(flags, rangeFlags)
			maps.Copy(flags, tc.flags)
			ctx := newAgentCtx(flags, srv.URL)
			ctx.FormatFlags = cmdctx.FormatFlags{Format: "json", OutFile: filepath.Join(t.TempDir(), "out.json")}

			err := getGitopsMetricsReport(ctx)
			if tc.wantErr != "" {
				if err == nil || !strings.Contains(err.Error(), tc.wantErr) {
					t.Fatalf("error = %v, want %q", err, tc.wantErr)
				}
			} else if err != nil {
				t.Fatal(err)
			}
			if tc.wantPaths != nil && strings.Join(paths, " ") != strings.Join(tc.wantPaths, " ") {
				t.Errorf("requests = %v, want %v", paths, tc.wantPaths)
			}
			for path, want := range tc.wantQuery {
				for key, values := range want {
					if got := queries[path][key]; strings.Join(got, ",") != strings.Join(values, ",") {
						t.Errorf("%s ?%s = %v, want %v", path, key, got, values)
					}
				}
			}
			if len(tc.wantOutput) == 0 {
				return
			}
			out, readErr := os.ReadFile(ctx.FormatFlags.OutFile)
			if readErr != nil {
				t.Fatal(readErr)
			}
			var times struct{ StartTime, EndTime, GeneratedAt string }
			if err := json.Unmarshal(out, &times); err != nil {
				t.Fatal(err)
			}
			for _, ts := range []string{times.StartTime, times.EndTime, times.GeneratedAt} {
				if !strings.HasSuffix(ts, "Z") {
					t.Errorf("report times must be UTC, got %q", ts)
				}
			}
			compact := strings.Join(strings.Fields(string(out)), "")
			for _, want := range tc.wantOutput {
				if !strings.Contains(compact, want) {
					t.Errorf("output missing %s:\n%s", want, out)
				}
			}
		})
	}
}

func TestParseMetricsReportQuantileDefaults(t *testing.T) {
	now := time.Date(2026, 12, 17, 12, 0, 0, 0, time.UTC)
	for _, tt := range []struct{ flag, want string }{{"", "p99"}, {"p50", "p50"}, {"p95", "p95"}} {
		opts, err := parseMetricsReportOptions(&cmdctx.Ctx{FlagValues: map[string]any{"quantile": tt.flag}}, now)
		if err != nil || strings.Join(opts.quantiles, ",") != tt.want {
			t.Errorf("--quantile %q: got %v, %v; want %s", tt.flag, opts.quantiles, err, tt.want)
		}
	}
	if _, err := parseMetricsReportOptions(&cmdctx.Ctx{FlagValues: map[string]any{"last": "-1h"}}, now); err == nil {
		t.Error("expected range error to propagate")
	}
}

func TestFormatMetricAge(t *testing.T) {
	now := time.Date(2026, 12, 17, 12, 0, 0, 0, time.UTC)
	at := func(d time.Duration) *time.Time { ts := now.Add(d); return &ts }
	for _, tt := range []struct {
		ts   *time.Time
		want string
	}{
		{nil, "-"},
		{at(-90 * time.Second), "1m30s ago"},
		{at(time.Minute), "0s ago"},
		{at(-50 * time.Hour), "2d ago"},
	} {
		if got := formatMetricAge(tt.ts, now); got != tt.want {
			t.Errorf("formatMetricAge(%v) = %q, want %q", tt.ts, got, tt.want)
		}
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
