// Copyright © 2026 Harness Inc.
// SPDX-License-Identifier: Apache-2.0

package ccm

import "github.com/harness/cli/v3/pkg/registry"

// ModuleInit registers CCM body transforms. Commands are declared in ccm.spec.yaml.
func ModuleInit(reg registry.ModuleRegistrar) {
	reg.RegisterBodyTransformFn(budgetUpdateBodyFnID, budgetUpdateBody)
}
