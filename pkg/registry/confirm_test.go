// Copyright © 2026 Harness Inc.
// SPDX-License-Identifier: Apache-2.0

package registry

import (
	"testing"

	"github.com/harness/cli/v3/pkg/auth"
	"github.com/harness/cli/v3/pkg/cmdctx"
)

func TestConfirmationScope(t *testing.T) {
	ctx := &cmdctx.Ctx{
		Auth:       &auth.ResolvedAuth{AccountID: "a1", OrgID: "o1", ProjectID: "p1"},
		FlagValues: map[string]any{"env": "e1"},
	}
	want := `account "a1", org "o1", project "p1", environment "e1"`
	if got := confirmationScope(ctx); got != want {
		t.Fatalf("scope = %q, want %q", got, want)
	}
	ctx.FlagValues = nil
	if got := confirmationScope(ctx); got != "" {
		t.Fatalf("scope without environment = %q, want empty", got)
	}
	ctx.Auth = nil
	ctx.FlagValues = map[string]any{"env": "e1"}
	if got := confirmationScope(ctx); got != `environment "e1"` {
		t.Fatalf("scope without auth = %q", got)
	}
}

func TestConfirmTarget(t *testing.T) {
	if got := confirmTarget("checkout", ""); got != `"checkout"` {
		t.Fatalf("target = %q", got)
	}
	if got := confirmTarget("checkout", `project "p1", environment "e1"`); got != `"checkout" in project "p1", environment "e1"` {
		t.Fatalf("scoped target = %q", got)
	}
}
