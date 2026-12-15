// Copyright © 2026 Harness Inc.
// SPDX-License-Identifier: Apache-2.0

package ccm

import (
	"fmt"

	"github.com/harness/cli/v3/pkg/cmdctx"
)

const (
	filterValueBodyFnID = "ccm_filter_value_body"
	filterValueGuardID  = "ccm_filter_value_args"
)

const filterValueQuery = `
query FetchPerspectiveFiltersValue(
  $filters: [QLCEViewFilterWrapperInput],
  $offset: Int,
  $limit: Int,
  $sortCriteria: [QLCEViewSortCriteriaInput],
  $isClusterQuery: Boolean = null,
  $isClusterHourlyData: Boolean = null
) {
  perspectiveFilters(
    filters: $filters
    offset: $offset
    limit: $limit
    sortCriteria: $sortCriteria
    isClusterQuery: $isClusterQuery
    isClusterHourlyData: $isClusterHourlyData
  ) {
    values
  }
}`

// filterField describes the field whose distinct values are listed. "label_key" lists the label
// keys, "label_value" the values of the label --key, anything else a standard field.
func filterField(valueType, key string) (map[string]any, string, error) {
	switch valueType {
	case "":
		return nil, "", fmt.Errorf("--type is required")
	case "label_key":
		return map[string]any{"fieldId": "labels.key", "fieldName": "labels.key", "identifier": "LABEL_V2", "identifierName": "Label V2"}, "NOT_NULL", nil
	case "label_value":
		if key == "" {
			return nil, "", fmt.Errorf("--key is required with --type label_value")
		}
		return map[string]any{"fieldId": "labels.value", "fieldName": key, "identifier": "LABEL_V2", "identifierName": "Label V2"}, "IN", nil
	}
	if f, ok := groupByFields[valueType]; ok {
		return map[string]any{"fieldId": valueType, "fieldName": f[0], "identifier": f[1], "identifierName": f[2]}, "IN", nil
	}
	return map[string]any{"fieldId": valueType, "fieldName": valueType, "identifier": "COMMON", "identifierName": "Common"}, "IN", nil
}

// filterValueGuard rejects a missing --type, or label_value without --key, before the request.
func filterValueGuard(ctx *cmdctx.Ctx, _ cmdctx.EndpointRequest) error {
	_, _, err := filterField(cmdctx.GetString(ctx.FlagValues, "type"), cmdctx.GetString(ctx.FlagValues, "key"))
	return err
}

func filterValueBody(ctx *cmdctx.Ctx) (any, error) {
	field, op, _ := filterField(cmdctx.GetString(ctx.FlagValues, "type"), cmdctx.GetString(ctx.FlagValues, "key"))
	startMs, endMs, _ := windowFromFlags(ctx)
	filters := buildFilters("", startMs, endMs)[1:]
	if id := cmdctx.GetString(ctx.FlagValues, "perspective"); id != "" {
		filters = buildFilters(id, startMs, endMs)
	}
	filters = append(filters, map[string]any{"idFilter": map[string]any{
		"values": []any{""}, "operator": op, "field": field,
	}})
	return map[string]any{
		"query":         filterValueQuery,
		"operationName": "FetchPerspectiveFiltersValue",
		"variables": map[string]any{
			"filters":             filters,
			"sortCriteria":        []any{map[string]any{"sortOrder": "ASCENDING", "sortType": "NAME"}},
			"isClusterQuery":      nil,
			"isClusterHourlyData": nil,
		},
	}, nil
}
