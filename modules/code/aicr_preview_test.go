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
		name       string
		run        func(*cmdctx.Ctx) error
		ids        map[string]string
		id         string
		noun       string
		flags      map[string]any
		muts       []cmdctx.FieldMutation
		wantMethod string
		wantPath   string
		wantBody   []string
	}{
		{name: "start review", run: startAICRReviewWorkflow, ids: prIDs, wantMethod: "POST", wantPath: aicr + "pullreqs/7/review/start"},
		{name: "enable", run: enableAICRRepositoryWorkflow, ids: repoIDs, wantMethod: "POST", wantPath: "/gateway/aicr/api/v2/onboard", wantBody: []string{`"repo_path": "acc/org/proj/repo"`}},
		{name: "disable", run: disableAICRRepositoryWorkflow, ids: repoIDs, wantMethod: "PATCH", wantPath: "/gateway/code/api/v1/repos/acc/org/proj/repo/+/settings/general", wantBody: []string{`"ai_pullreq_review_enabled": false`}},
		{name: "dismiss", run: dismissAICRFindingWorkflow, ids: prIDs, flags: map[string]any{"key": "k", "reason": "accepted_risk"}, wantMethod: "POST", wantPath: aicr + "pullreqs/7/findings/k/dismiss", wantBody: []string{`"reason": "accepted_risk"`}},
		{name: "undo dismiss", run: undoDismissAICRFindingWorkflow, ids: prIDs, flags: map[string]any{"key": "k"}, wantMethod: "POST", wantPath: aicr + "pullreqs/7/findings/k/undo"},
		{name: "setting", run: updateAICRSettingWorkflow, flags: map[string]any{"drafts": "true"}, wantMethod: "PUT", wantPath: aicr + "config/space", wantBody: []string{`"drafts": true`}},
		{name: "gate", run: updateAICRGateWorkflow, flags: map[string]any{"repo": "acct/org/proj/repo", "category": "hygiene", "reported": "false", "fail-at": "never"}, wantMethod: "PUT", wantPath: aicr + "gates", wantBody: []string{`"category": "hygiene"`, `"reported": false`, `"fail_at": "never"`}},
		{name: "rule override", run: overrideAICRRuleWorkflow, id: "9", flags: map[string]any{"repo": "acct/org/proj/repo", "enabled": "false"}, wantMethod: "PUT", wantPath: aicr + "rules/9/override", wantBody: []string{`"enabled": false`}},
		{name: "rule create", run: createPolicyWorkflow(aicrRules), noun: "aicr_rule", muts: []cmdctx.FieldMutation{set("title", "T")}, wantMethod: "POST", wantPath: aicr + "rules", wantBody: []string{`"title": "T"`}},
		{name: "rule update", run: updatePolicyWorkflow(aicrRules), noun: "aicr_rule", id: "9", muts: []cmdctx.FieldMutation{set("title", "T")}, wantMethod: "PATCH", wantPath: aicr + "rules/9", wantBody: []string{`"title": "T"`}},
		{name: "convention create", run: createPolicyWorkflow(aicrConventions), noun: "aicr_convention", muts: []cmdctx.FieldMutation{set("title", "T"), set("body", "B")}, wantMethod: "POST", wantPath: aicr + "conventions", wantBody: []string{`"title": "T"`, `"body": "B"`}},
		{name: "convention update", run: updatePolicyWorkflow(aicrConventions), noun: "aicr_convention", id: "9", muts: []cmdctx.FieldMutation{set("body", "B")}, wantMethod: "PATCH", wantPath: aicr + "conventions/9", wantBody: []string{`"body": "B"`}},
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
			s := out.String()
			wantLine := c.wantMethod + " " + f.URL + c.wantPath
			if !strings.Contains(s, wantLine) {
				t.Errorf("preview missing request line %q:\n%s", wantLine, s)
			}
			for _, sub := range c.wantBody {
				if !strings.Contains(s, sub) {
					t.Errorf("preview missing body %q:\n%s", sub, s)
				}
			}
		})
	}
}
