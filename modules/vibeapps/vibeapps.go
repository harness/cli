// Copyright © 2026 Harness Inc.
// SPDX-License-Identifier: Apache-2.0

package vibeapps

import (
	"github.com/harness/cli/v3/pkg/cmdctx"
	"github.com/harness/cli/v3/pkg/registry"
)

func ModuleInit(reg registry.ModuleRegistrar) {
	reg.RegisterTextFormatter("vibespace_detail", formatVibeSpaceDetail)
	reg.RegisterTextFormatter("vibeapp_detail", formatVibeAppDetail)
	reg.RegisterTextFormatter(vibeRunDetailFormatterID, formatVibeRunDetail)
	reg.RegisterTextFormatter(updatedVibeAppDetailFormatterID, formatUpdatedVibeAppDetail)
	reg.RegisterFlagResolveFn(resolveVibeSpaceFlagFn, resolveVibeSpace)
	reg.RegisterFetchFn(listVibeappDeploymentsFetchFnID, vibeappDeploymentFetch)
	reg.RegisterWorkflow(pullVibeappWorkflowID, pullVibeappWorkflow)
	reg.RegisterWorkflow(vibeappDeployWorkflowID, vibeappDeployWorkflow)
	reg.RegisterWorkflow(getVibeappConfigWorkflowID, getVibeappConfigWorkflow)
	reg.RegisterWorkflow(updateVibeappConfigWorkflowID, updateVibeappConfigWorkflow)
	reg.RegisterWorkflow(redeployVibeappWorkflowID, func(ctx *cmdctx.Ctx) error {
		return vibeappOperationWorkflow(ctx, func() error { return redeployVibeapp(ctx) })
	})
	reg.RegisterWorkflow(rollbackVibeappWorkflowID, func(ctx *cmdctx.Ctx) error {
		return vibeappOperationWorkflow(ctx, func() error { return rollbackVibeapp(ctx) })
	})
	reg.RegisterWorkflow(deployVibeappVersionWorkflowID, func(ctx *cmdctx.Ctx) error {
		return vibeappOperationWorkflow(ctx, func() error { return deployVibeappVersion(ctx) })
	})
	reg.RegisterWorkflow(pauseVibeappWorkflowID, func(ctx *cmdctx.Ctx) error {
		return vibeappOperationWorkflow(ctx, func() error { return pauseVibeapp(ctx) })
	})
	reg.RegisterWorkflow(resumeVibeappWorkflowID, func(ctx *cmdctx.Ctx) error {
		return vibeappOperationWorkflow(ctx, func() error { return resumeVibeapp(ctx) })
	})
	reg.RegisterWorkflow(scaleVibeappWorkflowID, func(ctx *cmdctx.Ctx) error {
		return vibeappOperationWorkflow(ctx, func() error { return scaleVibeapp(ctx) })
	})
	reg.RegisterWorkflow(updateVibeappSubdomainWorkflowID, func(ctx *cmdctx.Ctx) error {
		return vibeappOperationWorkflow(ctx, func() error { return updateVibeappSubdomain(ctx) })
	})
	reg.RegisterWorkflow(getVibeappOnboardingWorkflowID, getVibeappOnboardingWorkflow)
	reg.RegisterWorkflow(getVibeappDeploymentWorkflowID, getVibeappDeploymentWorkflow)
	reg.RegisterWorkflow(getVibeappOnboardingLogWorkflowID, func(ctx *cmdctx.Ctx) error {
		return vibeRunLogWorkflow(ctx, vibeRunOnboarding)
	})
	reg.RegisterWorkflow(getVibeappDeploymentLogWorkflowID, func(ctx *cmdctx.Ctx) error {
		return vibeRunLogWorkflow(ctx, vibeRunDeployment)
	})
	reg.RegisterWorkflow(decideVibeappOnboardingWorkflowID+"_approve", func(ctx *cmdctx.Ctx) error {
		return decideVibeRun(ctx, vibeRunOnboarding, "APPROVED")
	})
	reg.RegisterWorkflow(decideVibeappOnboardingWorkflowID+"_reject", func(ctx *cmdctx.Ctx) error {
		return decideVibeRun(ctx, vibeRunOnboarding, "REJECTED")
	})
	reg.RegisterWorkflow(decideVibeappDeploymentWorkflowID+"_approve", func(ctx *cmdctx.Ctx) error {
		return decideVibeRun(ctx, vibeRunDeployment, "APPROVED")
	})
	reg.RegisterWorkflow(decideVibeappDeploymentWorkflowID+"_reject", func(ctx *cmdctx.Ctx) error {
		return decideVibeRun(ctx, vibeRunDeployment, "REJECTED")
	})
}
