// Copyright © 2026 Harness Inc.
// SPDX-License-Identifier: Apache-2.0

package ccm

import (
	"fmt"
	"math"
	"strconv"
	"time"

	"github.com/harness/cli/v3/pkg/cmdctx"
)

const (
	commitmentWindowValidatorID   = "ccm_commitment_window"
	commitmentCoverageValidatorID = "ccm_commitment_coverage"
)

// commitmentWindow rejects times the query expressions would fail to parse,
// which would otherwise send the request without start_date/end_date.
func commitmentWindow(ctx *cmdctx.Ctx, _ cmdctx.EndpointRequest) error {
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
		*f.out = t
	}
	if !start.IsZero() && !end.IsZero() && start.After(end) {
		return fmt.Errorf("--start-time %s is after --end-time %s", start.Format(time.RFC3339), end.Format(time.RFC3339))
	}
	return nil
}

// commitmentCoverage rejects a target the body expression float() would drop.
func commitmentCoverage(ctx *cmdctx.Ctx, _ cmdctx.EndpointRequest) error {
	v := cmdctx.GetString(ctx.FlagValues, "target-coverage")
	n, err := strconv.ParseFloat(v, 64)
	if err != nil || math.IsNaN(n) || n < 0 || n > 100 {
		return fmt.Errorf("--target-coverage %q: want a number from 0 to 100", v)
	}
	return nil
}
