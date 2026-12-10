// Copyright © 2026 Harness Inc.
// SPDX-License-Identifier: Apache-2.0

package ccm

import (
	"fmt"
	"math"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/harness/cli/v3/pkg/cmdctx"
)

const (
	recommendationFilterBodyFnID  = "ccm_recommendation_filter_body"
	recommendationDetailQueryFnID = "ccm_recommendation_detail_query"
	recommendationNumbersValidID  = "ccm_recommendation_numbers"
	recommendationTicketBodyFnID  = "ccm_recommendation_ticket_body"
	recommendationIgnoreBodyFnID  = "ccm_recommendation_ignore_body"
)

var (
	recommendationStates = []string{"OPEN", "APPLIED", "IGNORED", "TEMPORARILY_IGNORED"}
	// RESOURCE_NAME, which the MCP server offers, is answered with a 400.
	recommendationSorts = []string{"MONTHLY_SAVING", "MONTHLY_COST", "RESOURCE_TYPE", "APPLIED_AT"}
	sortOrders          = []string{"ASCENDING", "DESCENDING"}
)

// recommendationFilterBody builds the body shared by the recommendation list, count and stats
// endpoints. The defaults are the Open tab's: last processed within 4 days, saving of at least 1.
func recommendationFilterBody(ctx *cmdctx.Ctx) (any, error) {
	fv := ctx.FlagValues
	states, err := recommendationStatesFlag(fv)
	if err != nil {
		return nil, err
	}
	appliedOnly := len(states) == 1 && states[0] == "APPLIED"

	minSaving := 1.0
	if appliedOnly {
		minSaving = 0
	}
	if v := cmdctx.GetString(fv, "min-saving"); v != "" {
		n, err := nonNegativeFlag("min-saving", v)
		if err != nil {
			return nil, err
		}
		minSaving = n
	}

	body := map[string]any{"filterType": "CCMRecommendation", "minSaving": minSaving}

	if !appliedOnly {
		daysBack := 4
		if v := cmdctx.GetString(fv, "days-back"); v != "" {
			n, err := strconv.Atoi(v)
			if err != nil || n < 1 {
				return nil, fmt.Errorf("--days-back %q: want a whole number of days, 1 or more", v)
			}
			daysBack = n
		}
		body["daysBack"] = daysBack
	} else if cmdctx.GetString(fv, "days-back") != "" {
		return nil, fmt.Errorf("--days-back does not apply with --state APPLIED; use --start-time and --end-time")
	}

	k8s := map[string]any{"recommendationStates": states}
	if types := cmdctx.GetStringSlice(fv, "resource-type"); len(types) > 0 {
		k8s["resourceTypes"] = types
	}
	body["k8sRecommendationFilterPropertiesDTO"] = k8s

	cats, err := costCategoryFilters(cmdctx.GetString(fv, "cost-category"), cmdctx.GetStringSlice(fv, "cost-bucket"))
	if err != nil {
		return nil, err
	}
	if cats != nil {
		body["costCategoryDTOs"] = cats
	}

	if id := cmdctx.GetString(fv, "perspective"); id != "" {
		body["perspectiveFilters"] = []any{map[string]any{"viewMetadataFilter": map[string]any{"viewId": id, "isPreview": false}}}
	}

	applied, err := appliedWindow(fv, appliedOnly)
	if err != nil {
		return nil, err
	}
	if applied != nil {
		body["baseRecommendationFilterPropertiesDTO"] = applied
	}

	if v := cmdctx.GetString(fv, "sort"); v != "" {
		if !slices.Contains(recommendationSorts, v) {
			return nil, fmt.Errorf("--sort %q: want one of %s", v, strings.Join(recommendationSorts, ", "))
		}
		body["sortBy"] = v
	}
	if v := cmdctx.GetString(fv, "order"); v != "" {
		if !slices.Contains(sortOrders, v) {
			return nil, fmt.Errorf("--order %q: want one of %s", v, strings.Join(sortOrders, ", "))
		}
		body["sortOrder"] = v
	}
	return body, nil
}

// recommendationStatesFlag returns --state, OPEN by default. IGNORED also takes in the
// temporarily ignored ones, as the Recommendations page does.
func recommendationStatesFlag(fv map[string]any) ([]string, error) {
	states := cmdctx.GetStringSlice(fv, "state")
	if len(states) == 0 {
		return []string{"OPEN"}, nil
	}
	for _, s := range states {
		if !slices.Contains(recommendationStates, s) {
			return nil, fmt.Errorf("--state %q: want one of %s", s, strings.Join(recommendationStates, ", "))
		}
	}
	var unique []string
	for _, s := range states {
		if !slices.Contains(unique, s) {
			unique = append(unique, s)
		}
	}
	states = unique
	if slices.Contains(states, "IGNORED") && !slices.Contains(states, "TEMPORARILY_IGNORED") {
		states = append(slices.Clone(states), "TEMPORARILY_IGNORED")
	}
	return states, nil
}

func costCategoryFilters(category string, buckets []string) ([]any, error) {
	switch {
	case category == "" && len(buckets) == 0:
		return nil, nil
	case category == "":
		return nil, fmt.Errorf("--cost-bucket needs --cost-category")
	case len(buckets) == 0:
		return nil, fmt.Errorf("--cost-category needs --cost-bucket")
	}
	out := make([]any, 0, len(buckets))
	for _, b := range buckets {
		out = append(out, map[string]any{"costCategory": category, "costBucket": b})
	}
	return out, nil
}

// appliedWindow is the applied-at range of the Applied tab; the API only honours it for APPLIED.
func appliedWindow(fv map[string]any, appliedOnly bool) (map[string]any, error) {
	from, to := cmdctx.GetString(fv, "start-time"), cmdctx.GetString(fv, "end-time")
	if from == "" && to == "" {
		return nil, nil
	}
	if !appliedOnly {
		return nil, fmt.Errorf("--start-time and --end-time need --state APPLIED")
	}
	out := map[string]any{}
	var start, end time.Time
	for _, f := range []struct {
		flag, val, key string
		out            *time.Time
	}{{"start-time", from, "appliedAtStartTime", &start}, {"end-time", to, "appliedAtEndTime", &end}} {
		if f.val == "" {
			continue
		}
		t, dateOnly, err := parseWindowTime(f.val)
		if err != nil {
			return nil, fmt.Errorf("--%s %q: want a date (2026-12-01), an RFC 3339 time or epoch milliseconds", f.flag, f.val)
		}
		if f.flag == "end-time" && dateOnly {
			t = endOfDay(t)
		}
		*f.out = t
		out[f.key] = t.UnixMilli()
	}
	if !start.IsZero() && !end.IsZero() && start.After(end) {
		return nil, fmt.Errorf("--start-time is after --end-time")
	}
	return out, nil
}

var recommendationDetailTypes = []string{"WORKLOAD", "NODE_POOL", "ECS_SERVICE", "EC2_INSTANCE", "EC2_INSTANCE_V2", "AZURE_VM"}

// recommendationDetailQuery rejects listed types the API has no detail endpoint for (EBS_VOLUME, RDS_DB_INSTANCE, ...).
func recommendationDetailQuery(ctx *cmdctx.Ctx) (map[string]string, error) {
	v := cmdctx.GetString(ctx.FlagValues, "resource-type")
	if !slices.Contains(recommendationDetailTypes, v) {
		return nil, fmt.Errorf("--resource-type %q: no detail for this type; want one of %s", v, strings.Join(recommendationDetailTypes, ", "))
	}
	return map[string]string{"id": ctx.Id}, nil
}

func nonNegativeFlag(flag, v string) (float64, error) {
	n, err := strconv.ParseFloat(v, 64)
	if err != nil || n < 0 || math.IsNaN(n) || math.IsInf(n, 0) {
		return 0, fmt.Errorf("--%s %q: want a non-negative number", flag, v)
	}
	return n, nil
}

// recommendationNumbers rejects what the write commands would otherwise drop or forward: an
// unparseable --applied-savings is skipped from the body, with the request still sent.
func recommendationNumbers(ctx *cmdctx.Ctx, _ cmdctx.EndpointRequest) error {
	for _, flag := range []string{"applied-savings", "savings"} {
		if v := cmdctx.GetString(ctx.FlagValues, flag); v != "" {
			if _, err := nonNegativeFlag(flag, v); err != nil {
				return err
			}
		}
	}
	return nil
}

var ticketBodyFlags = []struct{ flag, key string }{
	{"resource-type", "resourceType"},
	{"project-key", "projectKey"},
	{"issue-type", "issueType"},
	{"issue-key", "issueKey"},
	{"transition-id", "transitionId"},
	{"ticket-type", "ticketType"},
	{"ticket-number", "ticketNumber"},
}

// recommendationTicketBody builds the body of the Jira and ServiceNow commands. Only the flags a
// command declares are set, so one function serves them all. The server judges the values, such as
// an unknown resource type.
func recommendationTicketBody(ctx *cmdctx.Ctx) (any, error) {
	fv := ctx.FlagValues
	body := map[string]any{"recommendationId": ctx.Id}
	for _, f := range ticketBodyFlags {
		if v := cmdctx.GetString(fv, f.flag); v != "" {
			body[f.key] = v
		}
	}
	if pairs := cmdctx.GetStringSlice(fv, "field"); len(pairs) > 0 {
		fields := make(map[string]string, len(pairs))
		for _, kv := range pairs {
			k, v, found := strings.Cut(kv, "=")
			if !found || strings.TrimSpace(k) == "" {
				return nil, fmt.Errorf("--field %q: want key=value", kv)
			}
			fields[strings.TrimSpace(k)] = v
		}
		body["fields"] = fields
	}
	return body, nil
}

// ignoreResourceFlags maps each resource flag of the ignore list to its body array and the
// fields of one entry, in the order of the flag's `/`-separated parts.
var ignoreResourceFlags = []struct {
	flag, key string
	parts     []string
}{
	{"workload", "workloads", []string{"clusterName", "namespace", "workloadName"}},
	{"nodepool", "nodepools", []string{"clusterName", "nodepoolName"}},
	{"ecs-service", "ecsServices", []string{"clusterName", "ecsServiceName"}},
	{"ec2-instance", "ec2Instances", []string{"awsAccountId", "instanceId"}},
	{"azure-vm", "azureVmIds", []string{"subscriptionId", "resourceGroupId", "vmName"}},
	{"aws-passthrough", "awsPassthroughResources", []string{"awsAccountId", "resourceId"}},
}

// recommendationIgnoreBody builds the body of the ignore list add and remove calls.
func recommendationIgnoreBody(ctx *cmdctx.Ctx) (any, error) {
	fv := ctx.FlagValues
	body := map[string]any{}
	for _, r := range ignoreResourceFlags {
		var entries []map[string]string
		for _, v := range cmdctx.GetStringSlice(fv, r.flag) {
			values := strings.Split(v, "/")
			if len(values) != len(r.parts) || slices.Contains(values, "") {
				return nil, fmt.Errorf("--%s %q: want %s", r.flag, v, strings.Join(r.parts, "/"))
			}
			entry := make(map[string]string, len(values))
			for i, part := range r.parts {
				entry[part] = values[i]
			}
			entries = append(entries, entry)
		}
		if entries != nil {
			body[r.key] = entries
		}
	}
	if len(body) == 0 {
		return nil, fmt.Errorf("give at least one resource: --workload, --nodepool, --ecs-service, --ec2-instance, --azure-vm or --aws-passthrough")
	}
	if v := cmdctx.GetString(fv, "comment"); v != "" {
		body["comments"] = v
	}
	if v := cmdctx.GetString(fv, "days"); v != "" || ctx.ProvidedFlags["days"] {
		n, err := strconv.Atoi(v)
		if err != nil || n < 1 {
			return nil, fmt.Errorf("--days %q: want a whole number of days, at least 1", v)
		}
		body["durationInDays"] = n
	}
	return body, nil
}

// The preference GET returns applied presets as full objects under appliedRecommendationPresets,
// but PUT takes recommendationPresets as a type -> preset id map and ignores the former.
func recommendationPreferenceBody(_ *cmdctx.Ctx, body any) (any, error) {
	m, ok := body.(map[string]any)
	if !ok {
		return nil, fmt.Errorf("preference body is %T, want an object", body)
	}
	applied, _ := m["appliedRecommendationPresets"].(map[string]any)
	ids := make(map[string]any, len(applied))
	for resourceType, v := range applied {
		switch p := v.(type) {
		case map[string]any:
			if id, ok := p["uuid"].(string); ok && id != "" {
				ids[resourceType] = id
			}
		case string:
			ids[resourceType] = p
		}
	}
	delete(m, "appliedRecommendationPresets")
	m["recommendationPresets"] = ids
	return m, nil
}

// parseCloudAccounts reads repeated --account flags given as <id> or <id>=<name>.
func parseCloudAccounts(values []string) ([]map[string]string, error) {
	accounts := make([]map[string]string, 0, len(values))
	for _, v := range values {
		id, name, _ := strings.Cut(v, "=")
		if id == "" {
			return nil, fmt.Errorf("--account %q: want <id> or <id>=<name>", v)
		}
		if name == "" {
			name = id
		}
		accounts = append(accounts, map[string]string{"id": id, "name": name})
	}
	if len(accounts) == 0 {
		return nil, fmt.Errorf("give at least one --account")
	}
	return accounts, nil
}

func accountOverrideCreateBody(ctx *cmdctx.Ctx) (any, error) {
	accounts, err := parseCloudAccounts(cmdctx.GetStringSlice(ctx.FlagValues, "account"))
	if err != nil {
		return nil, err
	}
	return map[string]any{
		"accountId":     ctx.Auth.AccountID,
		"resourceType":  cmdctx.GetString(ctx.FlagValues, "resource-type"),
		"presetId":      cmdctx.GetString(ctx.FlagValues, "preset"),
		"cloudAccounts": accounts,
	}, nil
}

// The update call takes the full account set as a bare array and replaces what is stored.
func accountOverrideUpdateBody(ctx *cmdctx.Ctx) (any, error) {
	return parseCloudAccounts(cmdctx.GetStringSlice(ctx.FlagValues, "account"))
}
