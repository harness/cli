// Copyright © 2026 Harness Inc.
// SPDX-License-Identifier: Apache-2.0

package ccm

import "github.com/harness/cli/v3/pkg/cmdctx"

const (
	detailsBodyFnID   = "ccm_details_body"
	detailsWorkflowID = "ccm_perspective_details"
)

const detailsQuery = `
query FetchPerspectiveDetailsSummaryWithBudget(
  $filters: [QLCEViewFilterWrapperInput],
  $aggregateFunction: [QLCEViewAggregationInput],
  $isClusterQuery: Boolean,
  $isClusterHourlyData: Boolean = null,
  $groupBy: [QLCEViewGroupByInput],
  $preferences: ViewPreferencesInput
) {
  perspectiveTrendStats(
    filters: $filters
    aggregateFunction: $aggregateFunction
    isClusterQuery: $isClusterQuery
    isClusterHourlyData: $isClusterHourlyData
    groupBy: $groupBy
    preferences: $preferences
  ) {
    cost { statsDescription statsLabel statsTrend statsValue value }
    idleCost { statsLabel statsValue value }
    unallocatedCost { statsLabel statsValue value }
    utilizedCost { statsLabel statsValue value }
    efficiencyScoreStats { statsLabel statsTrend statsValue }
  }
  perspectiveForecastCost(
    filters: $filters
    aggregateFunction: $aggregateFunction
    isClusterQuery: $isClusterQuery
    isClusterHourlyData: $isClusterHourlyData
    groupBy: $groupBy
    preferences: $preferences
  ) {
    cost { statsLabel statsTrend statsValue statsDescription value }
  }
}`

func detailsBody(ctx *cmdctx.Ctx) (any, error) {
	vars, err := perspectiveVariables(ctx, ctx.Id, "")
	if err != nil {
		return nil, err
	}
	vars["isClusterQuery"] = false
	delete(vars, "isClusterOnly")
	return map[string]any{
		"query":         detailsQuery,
		"operationName": "FetchPerspectiveDetailsSummaryWithBudget",
		"variables":     vars,
	}, nil
}

func dig(m map[string]any, path ...string) any {
	var cur any = m
	for _, k := range path {
		next, ok := cur.(map[string]any)
		if !ok {
			return nil
		}
		cur = next[k]
	}
	return cur
}

// detailsShape flattens the trend and forecast stats into one row. Idle, unallocated and utilized
// cost are null for perspectives without cluster data.
func detailsShape(data map[string]any) any {
	return map[string]any{
		"cost":             dig(data, "perspectiveTrendStats", "cost", "value"),
		"cost_trend":       dig(data, "perspectiveTrendStats", "cost", "statsTrend"),
		"period":           dig(data, "perspectiveTrendStats", "cost", "statsDescription"),
		"idle_cost":        dig(data, "perspectiveTrendStats", "idleCost", "value"),
		"unallocated_cost": dig(data, "perspectiveTrendStats", "unallocatedCost", "value"),
		"utilized_cost":    dig(data, "perspectiveTrendStats", "utilizedCost", "value"),
		"efficiency_score": dig(data, "perspectiveTrendStats", "efficiencyScoreStats", "statsValue"),
		"forecast_cost":    dig(data, "perspectiveForecastCost", "cost", "value"),
	}
}

func detailsWorkflow(ctx *cmdctx.Ctx) error {
	return runGraphQL(ctx, "get", "perspective:details", detailsShape)
}
