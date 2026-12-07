// Copyright © 2026 Harness Inc.
// SPDX-License-Identifier: Apache-2.0

package code

import (
	"strings"
	"testing"

	"github.com/harness/cli/v3/pkg/cmdctx"
)

func TestPreview_SendsNoUnsafeRequest(t *testing.T) {
	const aicr = "/gateway/aicr/api/v1/"
	routes := map[string]reply{
		repoRoute:                       ok(`{}`),
		codeSettingsRoute:               ok(`{"ai_pullreq_review_enabled":true}`),
		spaceRoute:                      ok(ownSpaceRow),
		repoCfgRoute:                    ok(`{"id":42}`),
		"GET " + aicr + "rules/9":       ok(`{"id":9,"space_path":"acct","repo_config_id":0,"title":"t","enabled":true,"paths":[]}`),
		"GET " + aicr + "conventions/9": ok(`{"id":9,"space_path":"acct","repo_config_id":0,"title":"t","body":"b","enabled":true}`),
	}
	set := func(k, v string) cmdctx.FieldMutation {
		return cmdctx.FieldMutation{Kind: cmdctx.MutationSet, Key: k, Value: v, HasValue: true}
	}
	repoIDs := map[string]string{"repo_path": "acc/org/proj/repo"}
	cases := []struct {
		name  string
		run   func(*cmdctx.Ctx) error
		ids   map[string]string
		id    string
		noun  string
		flags map[string]any
		muts  []cmdctx.FieldMutation
		want  string
	}{
		{name: "start review", run: startAICRReviewWorkflow, ids: prIDs, want: "POST "},
		{name: "enable", run: enableAICRRepositoryWorkflow, ids: repoIDs, want: "POST "},
		{name: "disable", run: disableAICRRepositoryWorkflow, ids: repoIDs, want: "PATCH "},
		{name: "dismiss", run: dismissAICRFindingWorkflow, ids: prIDs, flags: map[string]any{"key": "k", "reason": "accepted_risk"}, want: "POST "},
		{name: "undo dismiss", run: undoDismissAICRFindingWorkflow, ids: prIDs, flags: map[string]any{"key": "k"}, want: "POST "},
		{name: "setting", run: updateAICRSettingWorkflow, flags: map[string]any{"drafts": "true"}, want: "PUT "},
		{name: "gate", run: updateAICRGateWorkflow, flags: map[string]any{"repo": "acct/org/proj/repo", "category": "hygiene", "reported": "false", "fail-at": "never"}, want: "PUT "},
		{name: "rule override", run: overrideAICRRuleWorkflow, id: "9", flags: map[string]any{"repo": "acct/org/proj/repo", "enabled": "false"}, want: "PUT "},
		{name: "rule create", run: createPolicyWorkflow(aicrRules), noun: "aicr_rule", muts: []cmdctx.FieldMutation{set("title", "T")}, want: "POST "},
		{name: "rule update", run: updatePolicyWorkflow(aicrRules), noun: "aicr_rule", id: "9", muts: []cmdctx.FieldMutation{set("title", "T")}, want: "PATCH "},
		{name: "convention create", run: createPolicyWorkflow(aicrConventions), noun: "aicr_convention", muts: []cmdctx.FieldMutation{set("title", "T"), set("body", "B")}, want: "POST "},
		{name: "convention update", run: updatePolicyWorkflow(aicrConventions), noun: "aicr_convention", id: "9", muts: []cmdctx.FieldMutation{set("body", "B")}, want: "PATCH "},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			f := newFake(t, routes)
			ctx := testCtx(t, f, c.ids, c.flags)
			ctx.Id, ctx.Noun = c.id, c.noun
			ctx.MutationFlags, ctx.MutationOrderCaptured = c.muts, len(c.muts) > 0
			out := &strings.Builder{}
			ctx.RequestPreview = out
			if err := c.run(ctx); err != nil {
				t.Fatal(err)
			}
			if u := f.unsafe(); len(u) != 0 {
				t.Fatalf("preview sent unsafe requests: %+v", u)
			}
			if !strings.Contains(out.String(), c.want) {
				t.Errorf("preview missing %q:\n%s", c.want, out)
			}
		})
	}
}
