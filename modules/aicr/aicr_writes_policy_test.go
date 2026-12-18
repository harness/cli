// Copyright © 2026 Harness Inc.
// SPDX-License-Identifier: Apache-2.0

package aicr

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"testing"

	"github.com/harness/cli/v3/pkg/cmdctx"
)

const (
	secretCanary = "CANARY-sk-live-0000"
	spaceRoute   = "GET /gateway/aicr/api/v1/config/space"
	repoCfgRoute = "GET /gateway/aicr/api/v1/config/repo"
	ownSpaceRow  = `{
  "id": 7,
  "llm_connector_ref": "account.llm",
  "mcp_servers": {"docs": {"connector_path": "account.mcp", "tools": ["search"], "scope": "acct", "api_key": "` + secretCanary + `"}},
  "review_triggers": {"on_pr_open": true, "on_push": true, "drafts": null},
  "review_triggers_scope": {"on_pr_open": "acct"},
  "dismissable": false,
  "paths": [{"pattern": "vendor/**", "type": "excluded", "source": "user", "scope": "acct"}],
  "created_by": {"name": "Ann", "email": "ann@example.com"},
  "updated": 1
}`
)

func TestUpdateSetting_PreservesUntouchedAndConvertsInherit(t *testing.T) {
	f := newFake(t, map[string]reply{spaceRoute: ok(ownSpaceRow), "PUT /gateway/aicr/api/v1/config/space": ok(`{"id":7}`)})
	ctx := testCtx(t, f, nil, map[string]any{
		"on-push":   "inherit",
		"connector": "inherit",
		"add-path":  []string{"tests:legacy/**", "excluded:vendor/**"},
	})
	if _, err := updateAICRSetting(ctx); err != nil {
		t.Fatal(err)
	}
	w := f.unsafe()
	if len(w) != 1 || w[0].method != http.MethodPut {
		t.Fatalf("writes = %+v, want one PUT", w)
	}
	var body map[string]any
	json.Unmarshal([]byte(w[0].body), &body)
	got, _ := json.Marshal(body)
	want := `{"dismissable":false,"llm_connector_ref":"","mcp_servers":{"docs":{"connector_path":"account.mcp","tools":["search"]}},` +
		`"paths":[{"pattern":"vendor/**","source":"user","type":"excluded"},{"pattern":"legacy/**","source":"user","type":"tests"}],` +
		`"review_triggers":{"drafts":null,"on_pr_open":true,"on_push":null}}`
	if string(got) != want {
		t.Fatalf("body\n got %s\nwant %s", got, want)
	}
}

func TestUpdateSetting_Rejections(t *testing.T) {
	f := newFake(t, map[string]reply{
		spaceRoute:                     ok(ownSpaceRow),
		spaceRoute + "?recursive=true": ok(`{"paths":[{"pattern":"gen/**","type":"excluded","source":"default","scope":"parent"}]}`),
		repoCfgRoute:                   ok(`{"id":0}`),
		"GET /gateway/code/api/v1/repos/acct/org/proj/repo/+/": ok(`{}`),
	})
	cases := []struct {
		name  string
		flags map[string]any
		want  string
	}{
		{"no change", map[string]any{"on-pr-open": "true", "dismissable": "false"}, "no change"},
		{"nothing requested", map[string]any{}, "nothing to change"},
		{"absent path removal", map[string]any{"remove-path": []string{"excluded:nope/**"}}, "not set on this scope"},
		{"inherited path removal", map[string]any{"remove-path": []string{"excluded:gen/**"}}, "inherited from a parent scope"},
		{"bad tri-state", map[string]any{"drafts": "maybe"}, "expected true, false or inherit"},
		{"repo connector", map[string]any{"repo": "acct/org/proj/repo", "connector": "account.x"}, "--connector apply to a space"},
		{"repo mcp", map[string]any{"repo": "acct/org/proj/repo", "set-mcp-server": []string{"a=b"}}, "--set-mcp-server apply to a space"},
		{"tools for unknown server", map[string]any{"mcp-tools": []string{"nope=a"}}, "not configured"},
		{"set and remove same server", map[string]any{"set-mcp-server": []string{"s1=account.x"}, "remove-mcp-server": []string{"s1"}}, `MCP server "s1" is both set and removed`},
		{"repo without own row", map[string]any{"repo": "acct/org/proj/repo", "drafts": "true"}, "AI code review is not enabled for acct/org/proj/repo"},
		{"dot segment", map[string]any{"repo": "acct/../repo", "drafts": "true"}, "invalid repo_path"},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			if _, err := updateAICRSetting(testCtx(t, f, nil, c.flags)); err == nil || !strings.Contains(err.Error(), c.want) {
				t.Fatalf("err = %v, want %q", err, c.want)
			}
		})
	}
	if len(f.unsafe()) != 0 {
		t.Fatalf("rejected updates wrote: %+v", f.unsafe())
	}
}

func TestUpdateSetting_PreviewNeverPrintsInternals(t *testing.T) {
	f := newFake(t, map[string]reply{spaceRoute: ok(ownSpaceRow)})
	out := &strings.Builder{}
	ctx := testCtx(t, f, nil, map[string]any{"drafts": "true"})
	ctx.RequestPreview = out
	if err := updateAICRSettingWorkflow(ctx); err != nil {
		t.Fatal(err)
	}
	if len(f.unsafe()) != 0 {
		t.Fatalf("preview sent writes: %+v", f.unsafe())
	}
	s := out.String()
	for _, leak := range []string{secretCanary, "ann@example.com", "created_by", `"scope"`} {
		if strings.Contains(s, leak) {
			t.Errorf("preview leaked %q:\n%s", leak, s)
		}
	}
	if !strings.Contains(s, "PUT ") || !strings.Contains(s, "account.mcp") || !strings.Contains(s, `"drafts": true`) {
		t.Errorf("preview missing expected request:\n%s", s)
	}
}

func TestUpdateGate_RequiresExplicitReportedAndFailAt(t *testing.T) {
	f := newFake(t, nil)
	omitted := testCtx(t, f, nil, map[string]any{"category": "security", "fail-at": "critical"})
	omitted.FlagValues["reported"] = "false"
	if _, _, err := aicrGateRequest(omitted); err == nil || !strings.Contains(err.Error(), "--reported is required") {
		t.Fatalf("omitted --reported: err = %v", err)
	}
	if _, _, err := aicrGateRequest(testCtx(t, f, nil, map[string]any{"category": "security", "reported": "false"})); err == nil || !strings.Contains(err.Error(), "--fail-at") {
		t.Fatalf("missing --fail-at: err = %v", err)
	}
	for reported, want := range map[string]bool{"false": false, "true": true} {
		qp, body, err := aicrGateRequest(testCtx(t, f, nil, map[string]any{"category": "security", "fail-at": "critical", "reported": reported}))
		if err != nil {
			t.Fatalf("reported=%s: unexpected err: %v", reported, err)
		}
		cats, ok := body["categories"].([]any)
		if !ok || len(cats) != 1 {
			t.Fatalf("reported=%s: categories = %#v", reported, body["categories"])
		}
		cat, ok := cats[0].(map[string]any)
		if !ok || cat["reported"] != want || cat["fail_at"] != "critical" || qp["space_path"] != "acct" {
			t.Errorf("reported=%s: qp=%v body=%v", reported, qp, body)
		}
	}
	if len(f.reqs) != 0 {
		t.Fatalf("validation made requests: %+v", f.reqs)
	}
}

func TestCheckPolicyOwnership(t *testing.T) {
	cases := []struct {
		name    string
		row     map[string]any
		repo    string
		cfgID   int64
		scope   string
		wantErr string
	}{
		{"own space row", map[string]any{"space_path": "acct/org"}, "", 0, "acct/org", ""},
		{"inherited parent row", map[string]any{"space_path": "acct"}, "", 0, "acct/org", "does not belong to acct/org"},
		{"repo row via space scope", map[string]any{"repo_config_id": 5.0, "space_path": "acct/org"}, "", 0, "acct/org", "belongs to a repository"},
		{"own repo row", map[string]any{"repo_config_id": 5.0}, "a/b/c/r", 5, "a/b/c", ""},
		{"other repo row", map[string]any{"repo_config_id": 6.0}, "a/b/c/r", 5, "a/b/c", "does not belong to repository"},
		{"space row via repo scope", map[string]any{"space_path": "a/b/c"}, "a/b/c/r", 5, "a/b/c", "does not belong to repository"},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			err := checkPolicyOwnership(aicrRules, "9", c.row, c.repo, c.cfgID, c.scope)
			if (err == nil) != (c.wantErr == "") || (err != nil && !strings.Contains(err.Error(), c.wantErr)) {
				t.Fatalf("err = %v, want %q", err, c.wantErr)
			}
		})
	}
}

func TestCheckPolicyCreate(t *testing.T) {
	mk := func(ops ...cmdctx.FieldMutation) *cmdctx.Ctx { return &cmdctx.Ctx{MutationFlags: ops} }
	set := func(k, v string) cmdctx.FieldMutation {
		return cmdctx.FieldMutation{Kind: cmdctx.MutationSet, Key: k, Value: v, HasValue: true}
	}
	for name, c := range map[string]struct {
		ctx  *cmdctx.Ctx
		want string
	}{
		"ok":               {mk(set("title", "T")), ""},
		"no title":         {mk(set("description", "d")), "title is required"},
		"blank title":      {mk(set("title", "  ")), "title is required"},
		"status on create": {mk(set("title", "T"), set("status", "archived")), "cannot be set on create"},
	} {
		err := checkPolicyCreate(c.ctx)
		if (err == nil) != (c.want == "") || (err != nil && !strings.Contains(err.Error(), c.want)) {
			t.Errorf("%s: err = %v, want %q", name, err, c.want)
		}
	}
	for status, wantErr := range map[string]bool{"deleted": true, "archived": false} {
		if err := checkPolicyStatusMutation(mk(set("status", status))); (err != nil) != wantErr {
			t.Errorf("status=%s: err=%v, want error=%v", status, err, wantErr)
		}
	}
}

func TestOverrideRule_RequiresExplicitEnabled(t *testing.T) {
	f := newFake(t, map[string]reply{repoCfgRoute: ok(`{"id":42}`)})
	omitted := testCtx(t, f, nil, map[string]any{"repo": "acct/org/proj/repo"})
	omitted.Id = "9"
	omitted.FlagValues["enabled"] = "false"
	if err := overrideAICRRuleWorkflow(omitted); err == nil || !strings.Contains(err.Error(), "--enabled is required") || len(f.reqs) != 0 {
		t.Fatalf("omitted --enabled: err=%v requests=%d", err, len(f.reqs))
	}
}

func TestUpdateSettingWorkflow_RendersEffectiveReadNotPutResponse(t *testing.T) {
	f := newFake(t, map[string]reply{spaceRoute: ok(ownSpaceRow), "PUT /gateway/aicr/api/v1/config/space": ok(`{"id":7}`)})
	ctx := testCtx(t, f, nil, map[string]any{"repo": "", "drafts": "true"})
	ctx.FormatFlags.Format = "json"
	if err := updateAICRSettingWorkflow(ctx); err != nil {
		t.Fatal(err)
	}
	out, err := os.ReadFile(ctx.FormatFlags.OutFile)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(out), "account.llm") {
		t.Fatalf("rendered output lacks the effective read's connector:\n%s", out)
	}
}

func TestUpdateSettingWorkflow_ReadBackFailureKeepsWrite(t *testing.T) {
	f := &fakeAICR{routes: map[string]reply{spaceRoute: ok(ownSpaceRow), "PUT /gateway/aicr/api/v1/config/space": ok(`{"id":7}`)}}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodGet && len(f.unsafe()) > 0 {
			http.Error(w, `{"message":"boom"}`, http.StatusInternalServerError)
			return
		}
		f.serve(w, r)
	}))
	t.Cleanup(srv.Close)
	f.URL = srv.URL
	ctx := testCtx(t, f, nil, map[string]any{"repo": "", "drafts": "true"})
	if err := updateAICRSettingWorkflow(ctx); err != nil {
		t.Fatalf("re-read failure failed the command: %v", err)
	}
	if w := f.unsafe(); len(w) != 1 || w[0].method != http.MethodPut {
		t.Fatalf("writes = %+v, want one PUT", w)
	}
}

func TestParseAICRPath_DotSegments(t *testing.T) {
	for _, okVal := range []string{"excluded:docs/v1..2/**", "tests:*..bak"} {
		if _, err := parseAICRPath("add-path", okVal); err != nil {
			t.Errorf("parseAICRPath(%q) rejected valid glob: %v", okVal, err)
		}
	}
	for _, badVal := range []string{"excluded:../secret", "excluded:a/../b", "excluded:.."} {
		if _, err := parseAICRPath("add-path", badVal); err == nil {
			t.Errorf("parseAICRPath(%q) accepted traversal segment", badVal)
		}
	}
}
