// Copyright © 2026 Harness Inc.
// SPDX-License-Identifier: Apache-2.0

package gitops

import (
	"fmt"
	"time"

	"github.com/harness/cli/v3/pkg/cmdctx"
)

const (
	metricsRangeFnID = "gitops_agent_metrics_range"
	metricsMaxRange  = 14 * 24 * time.Hour
)

// The API accepts an inverted or over-long range and answers with an empty result, so reject it here.
func metricsRangeParams(ctx *cmdctx.Ctx) (map[string]string, error) {
	start, err := parseMetricsTime(ctx, "start-time")
	if err != nil {
		return nil, err
	}
	end, err := parseMetricsTime(ctx, "end-time")
	if err != nil {
		return nil, err
	}
	if err := validateMetricsRange(start, end); err != nil {
		return nil, err
	}
	return map[string]string{
		"startTime": start.UTC().Format(time.RFC3339),
		"endTime":   end.UTC().Format(time.RFC3339),
	}, nil
}

func parseMetricsTime(ctx *cmdctx.Ctx, flag string) (time.Time, error) {
	raw := cmdctx.GetString(ctx.FlagValues, flag)
	t, err := time.Parse(time.RFC3339, raw)
	if err != nil {
		return time.Time{}, fmt.Errorf("--%s %q is not an RFC3339 time, e.g. 2026-11-18T00:00:00Z", flag, raw)
	}
	return t, nil
}

func validateMetricsRange(start, end time.Time) error {
	if start.After(end) {
		return fmt.Errorf("--start-time is after --end-time")
	}
	if end.Sub(start) > metricsMaxRange {
		return fmt.Errorf("range is over 14 days (the metrics retention window); use a shorter range")
	}
	return nil
}

func metricsReportRange(ctx *cmdctx.Ctx, now time.Time) (time.Time, time.Time, error) {
	last := cmdctx.GetString(ctx.FlagValues, "last")
	startRaw := cmdctx.GetString(ctx.FlagValues, "start-time")
	endRaw := cmdctx.GetString(ctx.FlagValues, "end-time")
	if last == "" && startRaw == "" && endRaw == "" {
		last = "24h"
	}
	if last != "" {
		if startRaw != "" || endRaw != "" {
			return time.Time{}, time.Time{}, fmt.Errorf("--last cannot be combined with --start-time or --end-time")
		}
		d, err := time.ParseDuration(last)
		if err != nil || d <= 0 {
			return time.Time{}, time.Time{}, fmt.Errorf("--last %q must be a positive duration in minutes or hours, e.g. 30m, 24h or 168h for 7 days", last)
		}
		if d > metricsMaxRange {
			return time.Time{}, time.Time{}, fmt.Errorf("--last is over 14 days (the metrics retention window); use a shorter range")
		}
		return now.Add(-d), now, nil
	}
	if startRaw == "" || endRaw == "" {
		return time.Time{}, time.Time{}, fmt.Errorf("--start-time and --end-time must be given together")
	}
	start, err := parseMetricsTime(ctx, "start-time")
	if err != nil {
		return time.Time{}, time.Time{}, err
	}
	end, err := parseMetricsTime(ctx, "end-time")
	if err != nil {
		return time.Time{}, time.Time{}, err
	}
	if err := validateMetricsRange(start, end); err != nil {
		return time.Time{}, time.Time{}, err
	}
	return start.UTC(), end.UTC(), nil
}
