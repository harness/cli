// Copyright © 2026 Harness Inc.
// SPDX-License-Identifier: Apache-2.0

package har

import (
	"fmt"

	"github.com/harness/cli/v3/pkg/auth"
	"github.com/harness/cli/v3/pkg/cmdctx"
	"github.com/harness/cli/v3/pkg/hbase"
	"github.com/harness/cli/v3/pkg/registry"
)

// configureWorkflow wraps a configure handler for tool. The credential check runs
// before the package host lookup so an SSO profile fails without a network call.
func configureWorkflow(tool string, fn registry.WorkflowFn) registry.WorkflowFn {
	return func(ctx *cmdctx.Ctx) error {
		if err := requireAPIKey(ctx.Auth, tool); err != nil {
			return err
		}
		return withPackageHost(fn)(ctx)
	}
}

// requireAPIKey rejects auth that has no PAT/SAT/ST to write into tool's config file.
func requireAPIKey(a *auth.ResolvedAuth, tool string) error {
	switch {
	case a.AuthType == auth.AuthTypeSSO:
		return fmt.Errorf("SSO profiles cannot be used to configure %s: the credential is written to a config file "+
			"and SSO tokens are short-lived; use a PAT or SAT profile (--profile <name>) or set %s",
			tool, hbase.EnvAPIKey)
	case a.PATToken == "":
		return fmt.Errorf("no API token to write into the %s config: run '%s' or set %s",
			tool, a.LoginHint("login"), hbase.EnvAPIKey)
	}
	return nil
}
