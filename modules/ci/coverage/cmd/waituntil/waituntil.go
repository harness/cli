// Copyright © 2026 Harness Inc.
// SPDX-License-Identifier: Apache-2.0

package waituntil

import (
	"context"
	"fmt"
	"time"

	covclient "github.com/harness/cli/v3/modules/ci/coverage/client"
	"github.com/harness/cli/v3/modules/ci/coverage/env"
	"github.com/harness/cli/v3/pkg/cmdctx"
	"github.com/harness/cli/v3/pkg/hlog"
)

const (
	defaultWaitTimeout  = 5 * time.Minute
	defaultWaitInterval = 10 * time.Second
)

// waitUntilFlags holds the raw --flag values for `execute coverage:wait_until`.
type waitUntilFlags struct {
	accountID   string
	executionID string
	gt          float64
	gte         float64
	patchGt     float64
	patchGte    float64
	timeout     string
	interval    string
}

// waitUntil polls the coverage service until all reports for the
// execution are processed, then evaluates the result against the given
// thresholds. The legacy TI-service dual-write fallback is deliberately not
// ported (see plan Decision 5): only the primary coverage-service path runs.
func waitUntil(ctx *cmdctx.Ctx, f waitUntilFlags) error {
	if f.gt == 0 && f.gte == 0 && f.patchGt == 0 && f.patchGte == 0 {
		return fmt.Errorf("at least one threshold flag must be specified (--gt, --gte, --patch-gt, --patch-gte)")
	}

	vendor, err := env.Info()
	if err != nil {
		return fmt.Errorf("failed to get CI vendor info: %v", err)
	}

	accountID := f.accountID
	if accountID == "" {
		accountID, err = vendor.AccountID()
		if err != nil {
			return fmt.Errorf("failed to get account ID: %w", err)
		}
	}

	executionID := f.executionID
	if executionID == "" {
		executionID = vendor.Execution()
		if executionID == "" {
			return fmt.Errorf("failed to get execution ID")
		}
	}

	timeout, err := parseWaitDuration(f.timeout, defaultWaitTimeout, "--wait-timeout")
	if err != nil {
		return err
	}
	interval, err := parseWaitDuration(f.interval, defaultWaitInterval, "--interval")
	if err != nil {
		return err
	}

	waitCtx := *ctx
	timeoutContext, cancel := context.WithTimeout(ctx.Context, timeout)
	defer cancel()
	waitCtx.Context = timeoutContext

	hlog.Info("waiting for coverage reports", "endpoint", ctx.Auth.APIUrl, "timeout", timeout.String())

	ticker := time.NewTicker(interval)
	defer ticker.Stop()

	var lastSummary *covclient.ReportSummary
	for {
		select {
		case <-timeoutContext.Done():
			if lastSummary == nil {
				return fmt.Errorf("timeout: no coverage data received within %s", timeout)
			}
			return evaluateThresholds(f, lastSummary)
		case <-ticker.C:
			summary, complete, err := getSummary(&waitCtx, f, accountID, executionID)
			if err != nil {
				if covclient.IsClientError(err) {
					return err
				}
				hlog.Warn("failed to get coverage, retrying", "err", err)
				continue
			}

			if summary != nil {
				lastSummary = summary
				hlog.Debug("coverage status", "coverage", summary.Coverage, "reports", summary.ReportCount)
			} else {
				hlog.Debug("waiting for coverage data")
			}

			if complete {
				hlog.Info("coverage processing complete")
				if lastSummary == nil {
					return fmt.Errorf("state is complete but no coverage data available")
				}
				return evaluateThresholds(f, lastSummary)
			}
		}
	}
}

func parseWaitDuration(raw string, def time.Duration, flagName string) (time.Duration, error) {
	if raw == "" {
		return def, nil
	}
	d, err := time.ParseDuration(raw)
	if err != nil {
		return 0, fmt.Errorf("%s %q is not a duration such as 10s or 5m", flagName, raw)
	}
	if d <= 0 {
		return 0, fmt.Errorf("%s must be greater than zero, got %s", flagName, d)
	}
	return d, nil
}

// getSummary fetches the latest coverage summary and whether
// processing is complete. The status endpoint is tried first; a 404 falls
// back to the tree endpoint (older executions / before status existed), and
// so does a status response with no patch data when a patch threshold is in
// use (the tree endpoint computes patch coverage, status does not always).
func getSummary(
	ctx *cmdctx.Ctx, f waitUntilFlags, accountID, executionID string,
) (*covclient.ReportSummary, bool, error) {
	statusResp, err := covclient.ExecutionStatus(ctx, accountID, executionID)
	if err == nil {
		complete := statusResp.IsComplete()
		summary := statusResp.Summary
		patchRequired := f.patchGt > 0 || f.patchGte > 0
		if patchRequired && summary != nil && summary.Patch == nil {
			hlog.Debug("status endpoint returned no patch data, falling back to tree endpoint")
			treeSummary, treeErr := covclient.ExecutionTree(ctx, accountID, executionID)
			if treeErr != nil {
				return nil, complete, fmt.Errorf("tree endpoint failed: %w", treeErr)
			}
			return treeSummary, complete, nil
		}
		return summary, complete, nil
	}

	if covclient.IsNotFound(err) {
		hlog.Debug("status endpoint not available, falling back to tree endpoint")
		summary, treeErr := covclient.ExecutionTree(ctx, accountID, executionID)
		if treeErr != nil {
			return nil, false, fmt.Errorf("tree endpoint failed: %w", treeErr)
		}
		return summary, false, nil
	}
	return nil, false, fmt.Errorf("status endpoint failed: %w", err)
}

func evaluateThresholds(f waitUntilFlags, summary *covclient.ReportSummary) error {
	if summary == nil {
		return fmt.Errorf("no coverage data available")
	}

	var failures []string

	if f.gt > 0 && summary.Coverage <= f.gt {
		failures = append(failures, fmt.Sprintf("coverage %.2f%% is not > %.2f%%", summary.Coverage, f.gt))
	}
	if f.gte > 0 && summary.Coverage < f.gte {
		failures = append(failures, fmt.Sprintf("coverage %.2f%% is not >= %.2f%%", summary.Coverage, f.gte))
	}

	if f.patchGt > 0 || f.patchGte > 0 {
		failures = append(failures, patchThresholdFailures(f, summary)...)
	}

	hlog.Info("coverage", "percent", fmt.Sprintf("%.2f%%", summary.Coverage), "lines", fmt.Sprintf("%d/%d", summary.Hits, summary.Lines))
	if summary.Patch != nil {
		hlog.Info("patch coverage", "percent", fmt.Sprintf("%.2f%%", summary.Patch.Coverage), "lines", fmt.Sprintf("%d/%d", summary.Patch.Hits, summary.Patch.Lines))
	}

	if len(failures) > 0 {
		hlog.Error("quality gate failed")
		for _, failure := range failures {
			hlog.Error("  - " + failure)
		}
		return fmt.Errorf("quality gate failed: %d threshold(s) not met", len(failures))
	}

	hlog.Info("quality gate passed")
	return nil
}

// patchThresholdFailures reports patch-gate failures. A counted diff with no
// coverable lines is skipped. A zero-line patch whose diff was never applied
// fails, so a missing diff cannot pass the gate.
func patchThresholdFailures(f waitUntilFlags, summary *covclient.ReportSummary) []string {
	if summary.Patch == nil {
		hlog.Info("no patch coverage data available, skipping patch threshold check")
		return nil
	}
	if summary.Patch.Lines == 0 && summary.PatchCounted {
		hlog.Info("no coverable lines changed, skipping patch threshold check")
		return nil
	}
	if summary.Patch.Lines == 0 {
		return []string{"patch diff was not computed"}
	}

	var failures []string
	if f.patchGt > 0 && summary.Patch.Coverage <= f.patchGt {
		failures = append(failures, fmt.Sprintf(
			"patch coverage %.2f%% is not > %.2f%%", summary.Patch.Coverage, f.patchGt))
	}
	if f.patchGte > 0 && summary.Patch.Coverage < f.patchGte {
		failures = append(failures, fmt.Sprintf(
			"patch coverage %.2f%% is not >= %.2f%%", summary.Patch.Coverage, f.patchGte))
	}
	return failures
}
