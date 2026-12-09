// Copyright © 2026 Harness Inc.
// SPDX-License-Identifier: Apache-2.0

package ccm

import (
	"fmt"
	"strconv"
	"strings"
	"time"

	"github.com/harness/cli/v3/pkg/cmdctx"
	"github.com/harness/cli/v3/pkg/endpoint"
	"github.com/harness/cli/v3/pkg/spec"
)

const (
	gridBodyFnID     = "ccm_grid_body"
	graphqlFetchFnID = "ccm_graphql_fetch"
	windowGuardID    = "ccm_window"
	defaultPreset    = "LAST_30_DAYS"
)

const gridQuery = `
query FetchperspectiveGrid(
  $filters: [QLCEViewFilterWrapperInput],
  $groupBy: [QLCEViewGroupByInput],
  $limit: Int,
  $offset: Int,
  $aggregateFunction: [QLCEViewAggregationInput],
  $isClusterOnly: Boolean!,
  $isClusterHourlyData: Boolean = null,
  $preferences: ViewPreferencesInput
) {
  perspectiveGrid(
    aggregateFunction: $aggregateFunction
    filters: $filters
    groupBy: $groupBy
    limit: $limit
    offset: $offset
    preferences: $preferences
    isClusterHourlyData: $isClusterHourlyData
    sortCriteria: [{sortType: COST, sortOrder: DESCENDING}]
  ) {
    data { name id cost costTrend }
  }
  perspectiveTotalCount(
    filters: $filters
    groupBy: $groupBy
    isClusterQuery: $isClusterOnly
    isClusterHourlyData: $isClusterHourlyData
  )
}`

var groupByFields = map[string][3]string{
	"region":            {"Region", "COMMON", "Common"},
	"awsUsageaccountid": {"Account", "AWS", "AWS"},
	"awsServicecode":    {"Service", "AWS", "AWS"},
	"awsBillingEntity":  {"Billing Entity", "AWS", "AWS"},
	"awsInstancetype":   {"Instance Type", "AWS", "AWS"},
	"awsLineItemType":   {"Line Item Type", "AWS", "AWS"},
	"awspayeraccountid": {"Payer Account", "AWS", "AWS"},
	"awsUsageType":      {"Usage Type", "AWS", "AWS"},
	"cloudProvider":     {"Cloud Provider", "COMMON", "Common"},
	"none":              {"None", "COMMON", "Common"},
	"product":           {"Product", "COMMON", "Common"},
	"genAIModel":        {"Model", "AI", "AI"},
	"genAIProvider":     {"Provider", "AI", "AI"},
	"genAIUsageType":    {"Token Type", "AI", "AI"},
	"genAIPrincipal":    {"Principal", "AI", "AI"},
	"genAIPrincipalId":  {"Principal Id", "AI", "AI"},
	"genAISubAccountId": {"Sub Account ID", "AI", "AI"},
	"genAISubProvider":  {"Sub Provider", "AI", "AI"},
}

// buildGroupBy maps a predefined field name to its entity descriptor; any other value is a label key.
func buildGroupBy(field string) []any {
	if field == "" {
		field = "product"
	}
	if f, ok := groupByFields[field]; ok {
		return []any{map[string]any{"entityGroupBy": map[string]any{
			"fieldId": field, "fieldName": f[0], "identifier": f[1], "identifierName": f[2],
		}}}
	}
	return []any{map[string]any{"entityGroupBy": map[string]any{
		"fieldId": "labels.value", "fieldName": field, "identifier": "LABEL_V2", "identifierName": "Label V2",
	}}}
}

func endOfDay(t time.Time) time.Time {
	return time.Date(t.Year(), t.Month(), t.Day(), 23, 59, 59, 999_000_000, time.UTC)
}

// presetWindow resolves a relative window to UTC bounds; ok is false for an unknown preset.
func presetWindow(preset string, now time.Time) (start, end time.Time, ok bool) {
	now = now.UTC()
	y, m, d := now.Year(), now.Month(), now.Day()
	day := func(yy int, mm time.Month, dd int) time.Time { return time.Date(yy, mm, dd, 0, 0, 0, 0, time.UTC) }
	qStart := (m - 1) / 3 * 3
	switch preset {
	case "LAST_7":
		return day(y, m, d-6), endOfDay(now), true
	case "THIS_MONTH":
		return day(y, m, 1), endOfDay(day(y, m+1, 0)), true
	case "LAST_30_DAYS":
		return day(y, m, d-30), endOfDay(now), true
	case "THIS_QUARTER":
		return day(y, qStart+1, 1), endOfDay(now), true
	case "THIS_YEAR":
		return day(y, 1, 1), endOfDay(now), true
	case "LAST_MONTH":
		return day(y, m-1, 1), endOfDay(day(y, m, 0)), true
	case "LAST_QUARTER":
		return day(y, qStart+1-3, 1), endOfDay(day(y, qStart+1, 0)), true
	case "LAST_YEAR":
		return day(y-1, 1, 1), endOfDay(day(y-1, 12, 31)), true
	case "LAST_3_MONTHS":
		return day(y, m-3, 1), endOfDay(day(y, m, 0)), true
	case "LAST_6_MONTHS":
		return day(y, m-6, 1), endOfDay(day(y, m, 0)), true
	case "LAST_12_MONTHS":
		return day(y, m-12, 1), endOfDay(day(y, m, 0)), true
	}
	return time.Time{}, time.Time{}, false
}

// parseWindowTime accepts YYYY-MM-DD (UTC), RFC 3339 or epoch milliseconds. dateOnly reports the first form.
func parseWindowTime(v string) (t time.Time, dateOnly bool, err error) {
	if t, err = time.Parse("2006-01-02", v); err == nil {
		return t, true, nil
	}
	if t, err = time.Parse(time.RFC3339, v); err == nil {
		return t, false, nil
	}
	if ms, perr := strconv.ParseInt(v, 10, 64); perr == nil {
		return time.UnixMilli(ms).UTC(), false, nil
	}
	return time.Time{}, false, fmt.Errorf("want a date (2026-12-01), an RFC 3339 time or epoch milliseconds")
}

// resolveWindow returns epoch-ms bounds. Explicit start and end must be given together and win over the preset.
func resolveWindow(preset, startFlag, endFlag string, now time.Time) (int64, int64, error) {
	if (startFlag == "") != (endFlag == "") {
		return 0, 0, fmt.Errorf("--start-time and --end-time must be given together")
	}
	if startFlag != "" {
		s, _, err := parseWindowTime(startFlag)
		if err != nil {
			return 0, 0, fmt.Errorf("--start-time %q: %w", startFlag, err)
		}
		e, dateOnly, err := parseWindowTime(endFlag)
		if err != nil {
			return 0, 0, fmt.Errorf("--end-time %q: %w", endFlag, err)
		}
		if dateOnly {
			e = endOfDay(e)
		}
		if s.After(e) {
			return 0, 0, fmt.Errorf("--start-time %s is after --end-time %s", startFlag, endFlag)
		}
		return s.UnixMilli(), e.UnixMilli(), nil
	}
	if preset == "" {
		preset = defaultPreset
	}
	s, e, ok := presetWindow(preset, now)
	if !ok {
		return 0, 0, fmt.Errorf("--time-filter %q: want one of %s", preset, strings.Join(timePresets, ", "))
	}
	return s.UnixMilli(), e.UnixMilli(), nil
}

var timePresets = []string{
	"LAST_7", "THIS_MONTH", "LAST_30_DAYS", "THIS_QUARTER", "THIS_YEAR", "LAST_MONTH",
	"LAST_QUARTER", "LAST_YEAR", "LAST_3_MONTHS", "LAST_6_MONTHS", "LAST_12_MONTHS",
}

func buildFilters(viewID string, startMs, endMs int64) []any {
	timeFilter := func(op string, ms int64) any {
		return map[string]any{"timeFilter": map[string]any{
			"field":    map[string]any{"fieldId": "startTime", "fieldName": "startTime", "identifier": "COMMON"},
			"operator": op,
			"value":    ms,
		}}
	}
	return []any{
		map[string]any{"viewMetadataFilter": map[string]any{"viewId": viewID, "isPreview": false}},
		timeFilter("AFTER", startMs),
		timeFilter("BEFORE", endMs),
	}
}

func buildPreferences() map[string]any {
	return map[string]any{
		"includeOthers":          false,
		"includeUnallocatedCost": false,
		"awsPreferences": map[string]any{
			"includeDiscounts": false, "includeCredits": false, "includeRefunds": false,
			"includeTaxes": false, "awsCost": "UNBLENDED",
		},
		"gcpPreferences":       nil,
		"azureViewPreferences": nil,
		"showAnomalies":        false,
	}
}

// windowFromFlags resolves the --time-filter / --start-time / --end-time flags.
func windowFromFlags(ctx *cmdctx.Ctx) (int64, int64, error) {
	return resolveWindow(
		cmdctx.GetString(ctx.FlagValues, "time-filter"),
		cmdctx.GetString(ctx.FlagValues, "start-time"),
		cmdctx.GetString(ctx.FlagValues, "end-time"),
		time.Now(),
	)
}

// windowGuard rejects a bad window before the request; the body builders rely on it.
func windowGuard(ctx *cmdctx.Ctx, _ cmdctx.EndpointRequest) error {
	_, _, err := windowFromFlags(ctx)
	return err
}

// perspectiveVariables is the variable set shared by the grid and the other perspective queries.
func perspectiveVariables(ctx *cmdctx.Ctx, viewID, groupBy string) map[string]any {
	startMs, endMs, _ := windowFromFlags(ctx)
	return map[string]any{
		"filters":             buildFilters(viewID, startMs, endMs),
		"groupBy":             buildGroupBy(groupBy),
		"aggregateFunction":   []any{map[string]any{"operationType": "SUM", "columnName": "cost"}},
		"isClusterOnly":       false,
		"isClusterHourlyData": false,
		"preferences":         buildPreferences(),
	}
}

func gridBody(ctx *cmdctx.Ctx) (any, error) {
	vars := perspectiveVariables(ctx, ctx.ParentId, cmdctx.GetString(ctx.FlagValues, "group-by"))
	return map[string]any{
		"query":         gridQuery,
		"operationName": "FetchperspectiveGrid",
		"variables":     vars,
	}, nil
}

// graphqlFetch pages the grid through variables.offset and variables.limit, surfaces GraphQL errors, and
// reads the group count from perspectiveTotalCount.
func graphqlFetch(ctx *cmdctx.Ctx, ep *spec.EndpointSpec, wantStart, wantCount int, cursor any) (*cmdctx.PageResult, error) {
	pr, err := endpoint.HTTPFetchFn(ctx, ep, wantStart, wantCount, cursor)
	if err != nil {
		return nil, err
	}
	if gerr := graphqlErrors(pr.Raw); gerr != nil {
		return nil, gerr
	}
	if m, ok := pr.Raw.(map[string]any); ok {
		if data, ok := m["data"].(map[string]any); ok {
			if n, ok := data["perspectiveTotalCount"].(float64); ok {
				pr.HasTotal, pr.Total = true, int64(n)
				pr.Last = pr.Last || int64(pr.StartOffset+len(pr.Items)) >= pr.Total
			}
		}
	}
	return pr, nil
}
