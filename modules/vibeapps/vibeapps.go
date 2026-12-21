// Copyright © 2026 Harness Inc.
// SPDX-License-Identifier: Apache-2.0

package vibeapps

import "github.com/harness/cli/v3/pkg/registry"

func ModuleInit(reg registry.ModuleRegistrar) {
	reg.RegisterTextFormatter("vibespace_detail", formatVibeSpaceDetail)
	reg.RegisterTextFormatter("vibeapp_detail", formatVibeAppDetail)
	reg.RegisterFlagResolveFn(resolveVibeSpaceFlagFn, resolveVibeSpace)
	reg.RegisterWorkflow(pullVibeappWorkflowID, pullVibeappWorkflow)
	reg.RegisterWorkflow(getVibeappDeploymentLogWorkflowID, getVibeappDeploymentLogWorkflow)
	reg.RegisterWorkflow(vibeappDeployWorkflowID, vibeappDeployWorkflow)
	reg.RegisterFollowFn(vibeappRunFollowFnID, vibeappRunFollowFn)
}
