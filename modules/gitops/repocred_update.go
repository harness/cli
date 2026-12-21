// Copyright © 2026 Harness Inc.
// SPDX-License-Identifier: Apache-2.0

package gitops

import (
	"errors"

	"github.com/harness/cli/v3/pkg/cmdctx"
	"github.com/harness/cli/v3/pkg/spec"
)

const repoCredUpdateWorkflowID = "gitops_repocred_update"
const argoProjectUpdateWorkflowID = "gitops_argo_project_update"

func executeGitopsRepoCredUpdate(ctx *cmdctx.Ctx) error {
	return runFileOrMutationUpdate(ctx, "gitops_repocred")
}

func executeGitopsArgoProjectUpdate(ctx *cmdctx.Ctx) error {
	return runFileOrMutationUpdate(ctx, "gitops_argo_project")
}

func runFileOrMutationUpdate(ctx *cmdctx.Ctx, noun string) error {
	useFile := cmdctx.GetString(ctx.FlagValues, "file") != ""
	if useFile && (len(ctx.SetArgs) > 0 || len(ctx.DelArgs) > 0) {
		return errors.New("-f cannot be combined with --set or --del: the file replaces the whole resource")
	}
	if !useFile && len(ctx.SetArgs) == 0 && len(ctx.DelArgs) == 0 && len(ctx.MutationFlags) == 0 {
		return errors.New("nothing to update: give a field to change (--set/--del) or -f")
	}
	cs := ctx.Resolver.GetSpec("update", noun)
	if cs == nil || cs.Endpoint == nil {
		return errors.New("no spec found for update " + noun)
	}
	ep := cs.Endpoint
	if useFile {
		fileEp := *ep
		fileEp.FileBody = spec.FileBodyOptional
		ep = &fileEp
	}
	_, err := ctx.Resolver.RunEndpoint(ctx, ep)
	return err
}
