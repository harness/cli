// Copyright © 2026 Harness Inc.
// SPDX-License-Identifier: Apache-2.0

package ccm

import (
	"fmt"

	"github.com/harness/cli/v3/pkg/cmdctx"
	"github.com/harness/cli/v3/pkg/registry"
)

const (
	budgetUpdateBodyFnID          = "ccm_budget_update_body"
	costCategoryParentIdsBodyFnID = "ccm_cost_category_parent_ids_body"
)

// PUT /budgets/{id} answers 500 when the derived scope keys that GET returns are sent back.
var budgetScopeDerivedKeys = []string{"entityIds", "entityNames", "budgetScopeType"}

// ModuleInit registers CCM body transforms. Commands are declared in ccm.spec.yaml.
func ModuleInit(reg registry.ModuleRegistrar) {
	reg.RegisterBodyTransformFn(budgetUpdateBodyFnID, budgetUpdateBody)
	reg.RegisterBodyFn(costCategoryParentIdsBodyFnID, costCategoryParentIdsBody)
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

func costCategoryParentIdsBody(ctx *cmdctx.Ctx) (any, error) {
	return []string{ctx.ParentId}, nil
}
