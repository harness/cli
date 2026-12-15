// Copyright © 2026 Harness Inc.
// SPDX-License-Identifier: Apache-2.0

package ccm

import (
	"fmt"
	"math"
	"strconv"
	"time"

	"github.com/harness/cli/v3/pkg/client"
	"github.com/harness/cli/v3/pkg/cmdctx"
)

const (
	anomalyWindowValidatorID  = "ccm_anomaly_window"
	anomalyExistsValidatorID  = "ccm_anomaly_exists"
	anomalyNumbersValidatorID = "ccm_anomaly_numbers"
)

// anomalyWindow rejects what the list body expression would silently drop: an
// unparseable time leaves the request on the default 30-day window.
func anomalyWindow(ctx *cmdctx.Ctx, _ cmdctx.EndpointRequest) error {
	var start, end time.Time
	for _, f := range []struct {
		flag string
		out  *time.Time
	}{{"start-time", &start}, {"end-time", &end}} {
		v := cmdctx.GetString(ctx.FlagValues, f.flag)
		if v == "" {
			continue
		}
		t, err := parseAnomalyTime(v)
		if err != nil {
			return fmt.Errorf("--%s %q: want a date (2026-12-01) or an RFC 3339 time (2026-12-01T10:00:00Z)", f.flag, v)
		}
		if f.flag == "end-time" && len(v) == len("2006-01-02") {
			t = t.Add(24*time.Hour - time.Millisecond)
		}
		*f.out = t
	}
	if !start.IsZero() && !end.IsZero() && start.After(end) {
		return fmt.Errorf("--start-time %s is after --end-time %s", start.Format(time.RFC3339), end.Format(time.RFC3339))
	}
	return nil
}

func parseAnomalyTime(v string) (time.Time, error) {
	if t, err := time.Parse("2006-01-02", v); err == nil {
		return t, nil
	}
	return time.Parse(time.RFC3339, v)
}

// anomalyNumbers rejects what the body expressions float() would silently drop:
// a malformed amount leaves the request unfiltered.
func anomalyNumbers(ctx *cmdctx.Ctx, _ cmdctx.EndpointRequest) error {
	for _, flag := range []string{"min-amount", "min-anomalous-spend"} {
		v := cmdctx.GetString(ctx.FlagValues, flag)
		if v == "" {
			continue
		}
		n, err := strconv.ParseFloat(v, 64)
		if err != nil || n < 0 || math.IsNaN(n) || math.IsInf(n, 0) {
			return fmt.Errorf("--%s %q: want a non-negative number", flag, v)
		}
	}
	return nil
}

// anomalyExists stops a feedback write on an unknown id: the API answers 200 with
// data=false, which the CLI would otherwise report as success.
func anomalyExists(ctx *cmdctx.Ctx, _ cmdctx.EndpointRequest) error {
	raw, _, err := client.New(ctx).Get("/ccm/api/anomaly/v2/drill-down", map[string]string{"anomalyId": ctx.Id})
	if err != nil {
		return err
	}
	if m, ok := raw.(map[string]any); !ok || m["data"] == nil {
		return fmt.Errorf("anomaly %q not found", ctx.Id)
	}
	return nil
}
