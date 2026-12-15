// Copyright © 2026 Harness Inc.
// SPDX-License-Identifier: Apache-2.0

package ccm

import (
	"fmt"
	"math"
	"strconv"

	"github.com/harness/cli/v3/pkg/cmdctx"
	"github.com/harness/cli/v3/pkg/registry"
)

const (
	aiBudgetAmountsValidatorID = "ccm_ai_budget_amounts"
	aiBudgetApproveWorkflowID  = "ccm_ai_budget_approve"
	aiBudgetRejectWorkflowID   = "ccm_ai_budget_reject"
)

// aiBudgetAmounts rejects what float() in the body expressions would silently drop:
// a malformed amount leaves the field out and the server picks its own default.
func aiBudgetAmounts(ctx *cmdctx.Ctx, _ cmdctx.EndpointRequest) error {
	for _, flag := range []string{"amount", "approved-amount"} {
		v := cmdctx.GetString(ctx.FlagValues, flag)
		if v == "" {
			continue
		}
		n, err := strconv.ParseFloat(v, 64)
		if err != nil || n <= 0 || math.IsNaN(n) || math.IsInf(n, 0) {
			return fmt.Errorf("--%s %q: want a positive number", flag, v)
		}
	}
	return nil
}

// aiBudgetReview fails the command when the review item was refused: the API answers
// 200 with results[0].success=false (unknown or already decided request).
func aiBudgetReview(variant string) func(*cmdctx.Ctx) error {
	return func(ctx *cmdctx.Ctx) error { return runAIBudgetReview(ctx, variant) }
}

func runAIBudgetReview(ctx *cmdctx.Ctx, variant string) error {
	cs := ctx.Resolver.GetSpec(ctx.Verb, ctx.Noun+":"+variant)
	if cs == nil || cs.Endpoint == nil {
		return fmt.Errorf("%s %s:%s command spec not found", ctx.Verb, ctx.Noun, variant)
	}
	resp, err := registry.CallEndpoint(ctx, cs.Endpoint)
	if err != nil {
		return err
	}
	if err := reviewFailure(resp); err != nil {
		return err
	}
	return registry.RenderSingleItem(ctx, cs.Endpoint, resp)
}

func reviewFailure(resp any) error {
	m, _ := resp.(map[string]any)
	inner, _ := m["response"].(map[string]any)
	results, _ := inner["results"].([]any)
	if len(results) == 0 {
		return fmt.Errorf("review returned no result")
	}
	r, _ := results[0].(map[string]any)
	if ok, _ := r["success"].(bool); ok {
		return nil
	}
	msg, _ := r["message"].(string)
	if msg == "" {
		msg = "request refused"
	}
	return fmt.Errorf("override request %v: %s", r["requestId"], msg)
}
