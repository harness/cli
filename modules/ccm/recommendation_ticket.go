// Copyright © 2026 Harness Inc.
// SPDX-License-Identifier: Apache-2.0

package ccm

import (
	"fmt"
	"slices"
	"strings"

	"github.com/harness/cli/v3/pkg/cmdctx"
)

const recommendationTicketBodyFnID = "ccm_recommendation_ticket_body"

var recommendationResourceTypes = []string{
	"WORKLOAD", "NODE_POOL", "ECS_SERVICE", "EC2_INSTANCE", "EC2_INSTANCE_V2", "GOVERNANCE",
	"AZURE_INSTANCE", "AZURE_VM", "AZURE_VMSS", "AZURE_DATABASE", "AZURE_STORAGE", "AZURE_FILES",
	"AZURE_APP_SERVICE", "EC2_AUTO_SCALING_GROUP", "EBS_VOLUME", "RDS_DB_INSTANCE", "RDS_DB_INSTANCE_STORAGE",
}

// ticketBodyFlags maps the flags of the Jira and ServiceNow commands to their body keys.
var ticketBodyFlags = []struct{ flag, key string }{
	{"project-key", "projectKey"},
	{"issue-type", "issueType"},
	{"issue-key", "issueKey"},
	{"transition-id", "transitionId"},
	{"ticket-type", "ticketType"},
	{"ticket-number", "ticketNumber"},
}

// recommendationTicketBody builds the body of the Jira and ServiceNow commands. Only the flags a
// command declares are set, so one function serves them all. --field is sent as `fields` whenever
// the command has it, because the API requires the key even when empty.
func recommendationTicketBody(ctx *cmdctx.Ctx) (any, error) {
	fv := ctx.FlagValues
	body := map[string]any{"recommendationId": ctx.Id}

	if rt := cmdctx.GetString(fv, "resource-type"); rt != "" {
		if !slices.Contains(recommendationResourceTypes, rt) {
			return nil, fmt.Errorf("--resource-type %q: want one of %s", rt, strings.Join(recommendationResourceTypes, ", "))
		}
		body["resourceType"] = rt
	}
	for _, f := range ticketBodyFlags {
		if v := cmdctx.GetString(fv, f.flag); v != "" {
			body[f.key] = v
		}
	}
	if _, ok := fv["field"]; ok {
		fields := map[string]string{}
		for _, kv := range cmdctx.GetStringSlice(fv, "field") {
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
