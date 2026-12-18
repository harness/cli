// Copyright © 2026 Harness Inc.
// SPDX-License-Identifier: Apache-2.0

package code

import (
	"encoding/json"
	"errors"
	"fmt"
	"reflect"
	"strings"
	"testing"

	"github.com/harness/cli/v3/pkg/cmdctx"
	"github.com/harness/cli/v3/pkg/exprenv"
)

func TestSplitRepoPath(t *testing.T) {
	ok := map[string]repoPath{
		"acc/org/proj/repo": {Full: "acc/org/proj/repo", SpacePath: "acc/org/proj", Leaf: "repo"},
		"acc/org/repo":      {Full: "acc/org/repo", SpacePath: "acc/org", Leaf: "repo"},
		"acc/repo":          {Full: "acc/repo", SpacePath: "acc", Leaf: "repo"},
	}
	for in, want := range ok {
		got, err := splitRepoPath(in)
		if err != nil || got != want {
			t.Errorf("splitRepoPath(%q) = %+v, %v; want %+v", in, got, err, want)
		}
	}
	for _, in := range []string{"", "repo", "a/b/c/d/e", "acc//repo", "acc/org/ ", " acc/repo", "acc /repo", "/acc/repo", "acc/repo/", "acc/./repo", "acc/org/../repo", "acc/repo/.."} {
		if _, err := splitRepoPath(in); err == nil {
			t.Errorf("splitRepoPath(%q) accepted, want error", in)
		}
	}
}

func TestProjectRun_AllowlistsPublicStatsAndDoesNotMutateInput(t *testing.T) {
	in := map[string]any{
		"id": "r1", "status": "success", "config": map[string]any{"secret": "x"}, "pipeline_ref": "p", "pullreq_id": 5.0,
		"from_ref": "main", "from_run_id": "r0", "repo_path": "a/b/c/d",
		"stats": map[string]any{"go": map[string]any{
			"status": "success", "total": 3.0, "rejected": 1.0, "duplicates": 1.0,
			"metrics": []any{}, "errors": []any{map[string]any{"hmessage": "stack"}}, "error": "boom",
			"usage": map[string]any{"tokens": 9.0},
		}},
	}
	snapshot := deepCopy(in)

	out := projectRun(in).(map[string]any)

	if !reflect.DeepEqual(in, snapshot) {
		t.Fatalf("input was mutated:\n got %v\nwant %v", in, snapshot)
	}
	for _, k := range []string{"config", "pipeline_ref", "pullreq_id", "from_ref", "from_run_id", "repo_path"} {
		if _, ok := out[k]; ok {
			t.Errorf("%q leaked into public run", k)
		}
	}
	goStats := out["stats"].(map[string]any)["go"].(map[string]any)
	wantStats := map[string]any{"status": "success", "total": 3.0}
	if !reflect.DeepEqual(goStats, wantStats) {
		t.Errorf("stats = %v, want %v", goStats, wantStats)
	}
}

func TestProjectFinding_KeepsActionableFieldsDropsInternals(t *testing.T) {
	in := map[string]any{
		"id": 2020.0, "pullreq_id": 3701.0, "ordinal": 0.0,
		"metadata": map[string]any{
			"locations_of_interest": []any{map[string]any{"path": "a.go", "line": 10.0}},
			"meta":                  map[string]any{"secret": "x"},
			"extra":                 map[string]any{"raw": 1},
		},
		"key": "k1", "run_id": "r1", "status": "open", "severity": "critical", "category": "security",
		"title": "Eval", "message": "eval RCE", "code_snippet": "eval(x)", "is_duplicate": false, "created": 123.0,
	}
	out := projectFinding(in).(map[string]any)
	for _, k := range []string{"id", "pullreq_id", "ordinal", "metadata"} {
		if _, ok := out[k]; ok {
			t.Errorf("%q leaked into public finding", k)
		}
	}
	for _, k := range []string{"key", "run_id", "message", "code_snippet", "is_duplicate", "created", "locations_of_interest"} {
		if _, ok := out[k]; !ok {
			t.Errorf("%q missing from public finding", k)
		}
	}
}

func TestProjections_ExposePrincipalNameOnly(t *testing.T) {
	principal := map[string]any{"uid": "u1", "type": "user", "name": "Ann", "email": "ann@example.com"}
	cases := map[string]any{
		"finding": projectFinding(map[string]any{"key": "k", "dismissal": map[string]any{"reason": "r", "dismissed_by": principal}}),
		"setting": projectSetting(map[string]any{"provider": "p", "updated_by": principal}),
		"rule": projectRule(map[string]any{"id": 1.0, "created_by": principal, "updated_by": principal,
			"overridden_by": map[string]any{"id": 2.0, "created_by": principal}}),
		"convention": projectConvention(map[string]any{"id": 1.0, "created_by": principal}),
	}
	for name, v := range cases {
		b, _ := json.Marshal(v)
		s := string(b)
		if strings.Contains(s, "ann@example.com") || strings.Contains(s, "u1") || !strings.Contains(s, "Ann") {
			t.Errorf("%s projection = %s, want name only", name, s)
		}
	}
}

func TestFindingTotalExpr(t *testing.T) {
	loadCodeSpec(t)
	raw := map[string]any{"counts": map[string]any{"total": 10.0, "critical": 2.0, "major": 3.0, "minor": 5.0}}
	cases := []struct {
		severity []any
		want     float64
	}{
		{nil, 10},
		{[]any{"critical"}, 2},
		{[]any{"critical", "major"}, 5},
		{[]any{"major", "major"}, 3},
	}
	for _, noun := range []string{"aicr_finding", "aicr_finding:run"} {
		cs := specResolver{}.GetSpec("list", noun)
		if cs == nil || cs.Endpoint == nil || cs.Endpoint.Paging == nil {
			t.Fatalf("list %s has no paging spec", noun)
		}
		for _, c := range cases {
			env := exprenv.WithIt(map[string]any{"flags": map[string]any{"severity": c.severity}}, raw)
			v, ok := exprenv.EvalExprAny(env, cs.Endpoint.Paging.TotalExpr)
			if !ok || fmt.Sprint(v) != fmt.Sprint(c.want) {
				t.Errorf("%s severity %v: total = %v (resolved %v), want %v", noun, c.severity, v, ok, c.want)
			}
		}
	}
}

func TestAICRFieldExprs(t *testing.T) {
	loadCodeSpec(t)
	exprOf := func(noun, id string) string {
		n := specResolver{}.GetNoun(noun)
		for _, f := range n.Fields {
			if f.ID == id {
				return f.Expr
			}
		}
		t.Fatalf("%s.%s has no field", noun, id)
		return ""
	}
	cases := []struct {
		noun, field, raw, want string
	}{
		{"aicr_gate", "categories", `{"categories":[{"category":"security","reported":true,"fail_at":"critical","set_by":"organization"}]}`,
			"security     reported true   fail at critical         set by organization"},
		{"aicr_rule", "enabled", `{"enabled":true,"overridden_by":{"enabled":false}}`, "false"},
		{"aicr_rule", "enabled", `{"enabled":true}`, "true"},
		{"aicr_finding", "line", `{"line_start":76,"line_end":83}`, "76-83"},
		{"aicr_finding", "line", `{"line_start":49,"line_end":49}`, "49"},
		{"aicr_run", "stats", `{"stats":{"javascript":{"status":"success","total":9}}}`, "javascript: success (9)"},
		{"aicr_setting", "review_triggers_scope", `{"review_triggers_scope":{"drafts":"","on_push":"acct/org/proj"}}`, "on_push=acct/org/proj"},
		{"aicr_setting", "paths", `{"paths":[{"type":"excluded","pattern":"vendor/**","scope":"acct/org/proj"}]}`, "Paths:\n  excluded:vendor/**  (acct/org/proj)"},
		{"aicr_setting", "mcp_servers", `{"mcp_servers":{"docs":{"connector_path":"account.llm","tools":["read","search"],"scope":"acct/org/proj"}}}`, "MCP Servers:\n  docs -> account.llm [read, search]  (acct/org/proj)"},
	}
	for _, c := range cases {
		var raw any
		if err := json.Unmarshal([]byte(c.raw), &raw); err != nil {
			t.Fatal(err)
		}
		v, ok := exprenv.EvalExprAny(exprenv.WithIt(map[string]any{}, raw), exprOf(c.noun, c.field))
		if !ok || fmt.Sprint(v) != c.want {
			t.Errorf("%s.%s on %s = %v (resolved %v), want %q", c.noun, c.field, c.raw, v, ok, c.want)
		}
	}
}

func TestWarnWhenNoSuccessfulReview(t *testing.T) {
	f := newFake(t, map[string]reply{repoRoute: ok(`{}`)})
	ctx := testCtx(t, f, map[string]string{"repo_path": "acc/org/proj/repo", "pr_number": "7"}, nil)

	if err := warnWhenNoSuccessfulReview(ctx, map[string]any{"run_id": "r1", "findings": []any{}}); err != nil || len(f.reqs) != 0 {
		t.Fatalf("zero-findings run: err=%v requests=%d, want none", err, len(f.reqs))
	}
	if err := warnWhenNoSuccessfulReview(ctx, map[string]any{"run_id": ""}); err != nil || len(f.reqs) != 1 {
		t.Fatalf("empty run_id, repo exists: err=%v requests=%d", err, len(f.reqs))
	}
	f.set(repoRoute, resp(404, `{}`))
	if err := warnWhenNoSuccessfulReview(ctx, map[string]any{"run_id": ""}); !errors.Is(err, errNoRepository) {
		t.Fatalf("missing repo: err=%v, want errNoRepository", err)
	}
}

func TestRepoExists_EscapesSegments(t *testing.T) {
	f := newFake(t, map[string]reply{"GET /gateway/code/api/v1/repos/acc/org/repo%3Fx=1%23f/+/": ok(`{}`)})
	if err := repoExists(testCtx(t, f, nil, nil), "acc/org/repo?x=1#f"); err != nil {
		t.Fatalf("repoExists escaped path failed: %v", err)
	}
	if len(f.reqs) != 1 || f.reqs[0].path != "/gateway/code/api/v1/repos/acc/org/repo%3Fx=1%23f/+/" || strings.Contains(f.reqs[0].query, "x=1") {
		t.Fatalf("unexpected request: %+v", f.reqs)
	}
}

func TestRepoConfigIDFor(t *testing.T) {
	const route = "GET /gateway/aicr/api/v1/config/repo"
	const repoRoute = "GET /gateway/code/api/v1/repos/acc/org/repo/+/"
	cases := map[string]struct {
		rep      reply
		repo     reply
		want     int64
		wantErr  string
		wantIs   error
	}{
		"zero id":      {ok(`{"id":0}`), ok(`{}`), 0, "AI code review is not enabled for acc/org/repo", nil},
		"404":          {resp(404, `{}`), ok(`{}`), 0, "AI code review is not enabled for acc/org/repo", nil},
		"missing repo": {resp(404, `{}`), resp(404, `{}`), 0, "no repository acc/org/repo", errNoRepository},
		"positive id":  {ok(`{"id":42}`), resp(404, `{}`), 42, "", nil},
	}
	for name, c := range cases {
		t.Run(name, func(t *testing.T) {
			f := newFake(t, map[string]reply{route: c.rep, repoRoute: c.repo})
			id, err := repoConfigIDFor(testCtx(t, f, nil, nil), "acc/org/repo")
			if c.wantErr != "" {
				if err == nil || !strings.Contains(err.Error(), c.wantErr) {
					t.Fatalf("err=%v, want substring %q", err, c.wantErr)
				}
				if c.wantIs != nil && !errors.Is(err, c.wantIs) {
					t.Fatalf("err=%v, want errors.Is(_, %v)", err, c.wantIs)
				}
				if id != 0 {
					t.Fatalf("id=%d on error, want 0", id)
				}
				return
			}
			if err != nil {
				t.Fatalf("unexpected err: %v", err)
			}
			if id != c.want {
				t.Fatalf("id=%d, want %d", id, c.want)
			}
		})
	}
}

func TestIntegralNumbers(t *testing.T) {
	in := map[string]any{"updated": float64(1796293224749), "ratio": 0.5, "items": []any{float64(3)}}
	out := integralNumbers(in).(map[string]any)
	if out["updated"] != int64(1796293224749) || out["ratio"] != 0.5 || out["items"].([]any)[0] != int64(3) {
		t.Fatalf("converted = %#v", out)
	}
	if in["updated"] != float64(1796293224749) {
		t.Fatal("input was mutated")
	}
	a, _ := json.Marshal(in)
	b, _ := json.Marshal(out)
	if string(a) != string(b) {
		t.Fatalf("JSON changed: %s vs %s", a, b)
	}
}

func TestProjectPolicyForRepo_InheritedFromSpaceRow(t *testing.T) {
	cases := map[string]struct {
		raw  string
		want bool
	}{
		"space row": {`{"id":169,"space_config_id":3,"space_path":"acc/org/proj"}`, true},
		"repo row":  {`{"id":261,"repo_config_id":9,"space_path":"acc/org/proj"}`, false},
	}
	for name, c := range cases {
		t.Run(name, func(t *testing.T) {
			var raw any
			json.Unmarshal([]byte(c.raw), &raw)
			if got := mapOf(projectPolicyForRepo(projectRule)(raw))["inherited"]; got != c.want {
				t.Fatalf("rule inherited = %v, want %v", got, c.want)
			}
			if got := mapOf(projectPolicyForRepo(projectConvention)(raw))["inherited"]; got != c.want {
				t.Fatalf("convention inherited = %v, want %v", got, c.want)
			}
		})
	}
}

func TestCheckPolicyAppliesToRepo(t *testing.T) {
	rp, _ := splitRepoPath("acc/org/proj/repo")
	cases := []struct {
		name    string
		row     map[string]any
		wantErr string
	}{
		{"own repo row", map[string]any{"repo_config_id": 9.0}, ""},
		{"other repo row", map[string]any{"repo_config_id": 7.0}, "belongs to another repository"},
		{"parent project space", map[string]any{"space_path": "acc/org/proj"}, ""},
		{"ancestor org space", map[string]any{"space_path": "acc/org"}, ""},
		{"ancestor account space", map[string]any{"space_path": "acc"}, ""},
		{"unrelated space", map[string]any{"space_path": "acc/other"}, "belongs to space acc/other"},
		{"prefix trap space", map[string]any{"space_path": "acc/org/pro"}, "belongs to space acc/org/pro"},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			err := checkPolicyAppliesToRepo(aicrRules, "1", c.row, rp, 9)
			if c.wantErr == "" && err != nil {
				t.Fatalf("unexpected err: %v", err)
			}
			if c.wantErr != "" && (err == nil || !strings.Contains(err.Error(), c.wantErr)) {
				t.Fatalf("err = %v, want %q", err, c.wantErr)
			}
		})
	}
}

func TestAICRIDsValidator_RejectsZeroPR(t *testing.T) {
	ctx := &cmdctx.Ctx{Ids: map[string]string{"repo_path": "acc/org/proj/repo", "pr_number": "0"}}
	if err := aicrIDsValidator(ctx, cmdctx.EndpointRequest{}); err == nil {
		t.Fatal("pr_number 0 accepted, want error")
	}
}

func TestSameLeafInDifferentProjects(t *testing.T) {
	const route = "GET /gateway/aicr/api/v1/config/repo?space_path="
	f := newFake(t, map[string]reply{
		route + "acct%2Forg%2Fp1": ok(`{"id":1}`),
		route + "acct%2Forg%2Fp2": ok(`{"id":2}`),
	})
	for repo, wantID := range map[string]string{"acct/org/p1/repo": "1", "acct/org/p2/repo": "2"} {
		qp, _, err := aicrGateRequest(testCtx(t, f, nil, map[string]any{"repo": repo, "category": "hygiene", "reported": "false", "fail-at": "never"}))
		if err != nil || qp["repo_config_id"] != wantID || qp["repo_path"] != repo {
			t.Errorf("%s: qp=%v err=%v, want config id %s", repo, qp, err, wantID)
		}
	}
}

func TestListRunsAndStatusCheckRepoOnlyWhenEmpty(t *testing.T) {
	loadCodeSpec(t)
	ids := map[string]string{"repo_path": "acc/org/proj/repo", "pr_number": "7"}
	ep := specResolver{}.GetSpec("list", "aicr_run").Endpoint
	cases := map[string]struct {
		runs      string
		total     string
		repo      reply
		wantErr   error
		wantRepo  int
		wantItems int
	}{
		"null body is an empty list": {`null`, "0", ok(`{}`), nil, 1, 0},
		"typo'd repo":                {`[]`, "0", resp(404, `{}`), errNoRepository, 1, 0},
		"runs skip the repo check":   {`[{"id":"r1","config":{"x":1}}]`, "1", ok(`{}`), nil, 0, 1},
	}
	for name, c := range cases {
		t.Run(name, func(t *testing.T) {
			f := newFake(t, map[string]reply{prRoutePrefix + "runs": paged(c.runs, c.total), repoRoute: c.repo})
			ctx := testCtx(t, f, ids, nil)
			p, err := projectedFetchFn(projectRun, checkRepoWhenEmpty(noRuns))(ctx, ep, 0, 30, nil)
			if !errors.Is(err, c.wantErr) || f.count("/repos/") != c.wantRepo {
				t.Fatalf("err=%v repoCalls=%d", err, f.count("/repos/"))
			}
			if err == nil && (p.Items == nil || len(p.Items) != c.wantItems) {
				t.Errorf("items = %#v, want %d non-nil", p.Items, c.wantItems)
			}
			if err == nil && c.wantItems == 1 {
				if _, leaked := p.Items[0].(map[string]any)["config"]; leaked {
					t.Error("config leaked into projected run")
				}
			}
		})
	}

	f := newFake(t, map[string]reply{repoRoute: resp(404, `{}`)})
	check := checkRepoWhenEmpty(noReviewStatus)
	if err := check(testCtx(t, f, ids, nil), map[string]any{"pr_number": 7.0}); !errors.Is(err, errNoRepository) {
		t.Errorf("empty status on a typo'd repo: err=%v", err)
	}
	f = newFake(t, nil)
	if err := check(testCtx(t, f, ids, nil), map[string]any{"status": "running"}); err != nil || len(f.reqs) != 0 {
		t.Errorf("non-empty status: err=%v requests=%d", err, len(f.reqs))
	}
}
