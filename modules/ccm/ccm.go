// Copyright © 2026 Harness Inc.
// SPDX-License-Identifier: Apache-2.0

package ccm

import (
	"fmt"

	"github.com/harness/cli/v3/pkg/cmdctx"
	"github.com/harness/cli/v3/pkg/registry"
)

const (
	budgetUpdateBodyFnID             = "ccm_budget_update_body"
	accountOverrideCreateBodyFnID    = "ccm_recommendation_account_override_create_body"
	accountOverrideUpdateBodyFnID    = "ccm_recommendation_account_override_update_body"
	recommendationPreferenceBodyFnID = "ccm_recommendation_preference_body"
	groupAmountBodyFnID              = "ccm_budget_group_amount_body"
	costCategoryParentIdsBodyFnID    = "ccm_cost_category_parent_ids_body"
)

// PUT /budgets/{id} answers 500 when the derived scope keys that GET returns are sent back.
var budgetScopeDerivedKeys = []string{"entityIds", "entityNames", "budgetScopeType"}

// ModuleInit registers CCM body transforms and validators. Commands are declared in ccm.spec.yaml.
func ModuleInit(reg registry.ModuleRegistrar) {
	reg.RegisterBodyTransformFn(budgetUpdateBodyFnID, budgetUpdateBody)
	reg.RegisterBodyFn(accountOverrideCreateBodyFnID, accountOverrideCreateBody)
	reg.RegisterBodyFn(accountOverrideUpdateBodyFnID, accountOverrideUpdateBody)
	reg.RegisterBodyTransformFn(recommendationPreferenceBodyFnID, recommendationPreferenceBody)
	reg.RegisterBodyFn(groupAmountBodyFnID, groupAmountBody)
	reg.RegisterBodyFn(costCategoryParentIdsBodyFnID, costCategoryParentIdsBody)
	reg.RegisterEndpointValidatorFn(anomalyWindowValidatorID, anomalyWindow)
	reg.RegisterEndpointValidatorFn(commitmentWindowValidatorID, commitmentWindow)
	reg.RegisterEndpointValidatorFn(commitmentCoverageValidatorID, commitmentCoverage)
	reg.RegisterEndpointValidatorFn(anomalyNumbersValidatorID, anomalyNumbers)
	reg.RegisterEndpointValidatorFn(anomalyExistsValidatorID, anomalyExists)
	reg.RegisterBodyFn(graphqlBodyFnID, graphqlBody)
	reg.RegisterEndpointValidatorFn(graphqlGuardID, graphqlQueryOnly)
	reg.RegisterWorkflow(graphqlWorkflowID, graphqlWorkflow)
	reg.RegisterBodyFn(gridBodyFnID, gridBody)
	reg.RegisterFetchFn(graphqlFetchFnID, graphqlFetch)
	reg.RegisterEndpointValidatorFn(windowGuardID, windowGuard)
	reg.RegisterEndpointValidatorFn(filterValueGuardID, filterValueGuard)
	reg.RegisterBodyFn(detailsBodyFnID, detailsBody)
	reg.RegisterBodyFn(filterValueBodyFnID, filterValueBody)
	reg.RegisterBodyFn(recommendationFilterBodyFnID, recommendationFilterBody)
	reg.RegisterBodyFn(recommendationTicketBodyFnID, recommendationTicketBody)
	reg.RegisterBodyFn(recommendationIgnoreBodyFnID, recommendationIgnoreBody)
	reg.RegisterQueryParamsFn(recommendationDetailQueryFnID, recommendationDetailQuery)
	reg.RegisterEndpointValidatorFn(recommendationNumbersValidID, recommendationNumbers)
	reg.RegisterWorkflow(detailsWorkflowID, detailsWorkflow)
	reg.RegisterEndpointValidatorFn(aiBudgetAmountsValidatorID, aiBudgetAmounts)
	reg.RegisterWorkflow(aiBudgetApproveWorkflowID, aiBudgetReview("approve"))
	reg.RegisterWorkflow(aiBudgetRejectWorkflowID, aiBudgetReview("reject"))
}

func budgetUpdateBody(_ *cmdctx.Ctx, body any) (any, error) {
	m, ok := body.(map[string]any)
	if !ok {
		return nil, fmt.Errorf("budget update body is %T, want an object", body)
	}
	if scope, ok := m["scope"].(map[string]any); ok {
		for _, k := range budgetScopeDerivedKeys {
			delete(scope, k)
		}
	}
	return m, nil
}

// groupAmountBody is the bare id array aggregatedAmount expects; the ids are budgets or
// groups depending on which flag was given.
func groupAmountBody(ctx *cmdctx.Ctx) (any, error) {
	ids, err := groupAmountIDs(ctx)
	if err != nil {
		return nil, err
	}
	return ids, nil
}

func groupAmountIDs(ctx *cmdctx.Ctx) ([]string, error) {
	budgets := cmdctx.GetStringSlice(ctx.FlagValues, "budget-id")
	groups := cmdctx.GetStringSlice(ctx.FlagValues, "group-id")
	switch {
	case len(budgets) > 0 && len(groups) > 0:
		return nil, fmt.Errorf("--budget-id and --group-id cannot be combined")
	case len(budgets) > 0:
		return budgets, nil
	case len(groups) > 0:
		return groups, nil
	}
	return nil, fmt.Errorf("one of --budget-id or --group-id is required")
}

func costCategoryParentIdsBody(ctx *cmdctx.Ctx) (any, error) {
	return []string{ctx.ParentId}, nil
}
