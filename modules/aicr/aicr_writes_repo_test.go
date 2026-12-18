// Copyright © 2026 Harness Inc.
// SPDX-License-Identifier: Apache-2.0

package aicr

import (
	"net/http"
	"strings"
	"testing"
)

const (
	codeSettingsRoute = "GET /gateway/code/api/v1/repos/acc/org/proj/repo/+/settings/general"
	startRoute        = "POST /gateway/aicr/api/v1/pullreqs/7/review/start"
	notEnabledMsg     = "AI code review is not enabled for acc/org/proj/repo; run `harness update aicr_repository:enable acc/org/proj/repo`"
)

var prIDs = map[string]string{"repo_path": "acc/org/proj/repo", "pr_number": "7"}

func TestStartAICRReview_Preflight(t *testing.T) {
	cases := map[string]struct {
		settings   reply
		wantRefuse bool
	}{
		"explicit false refuses": {ok(`{"ai_pullreq_review_enabled":false}`), true},
		"true proceeds":          {ok(`{"ai_pullreq_review_enabled":true}`), false},
		"404 proceeds":           {resp(404, `{"message":"nope"}`), false},
		"missing proceeds":       {ok(`{}`), false},
		"non-boolean proceeds":   {ok(`{"ai_pullreq_review_enabled":"false"}`), false},
	}
	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			f := newFake(t, map[string]reply{
				codeSettingsRoute: tc.settings,
				startRoute:        resp(202, `{"pr_number":7,"status":"running","run":{"id":"r1","status":"running","config":{"x":1}}}`),
			})
			err := startAICRReviewWorkflow(testCtx(t, f, prIDs, nil))
			posted := len(f.unsafe()) == 1
			if tc.wantRefuse && (err == nil || err.Error() != notEnabledMsg || posted) {
				t.Fatalf("err=%v posted=%v, want refusal without POST", err, posted)
			}
			if !tc.wantRefuse && (err != nil || !posted) {
				t.Fatalf("err=%v posted=%v, want POST", err, posted)
			}
		})
	}
}

func TestCheckOnboardResult(t *testing.T) {
	const repo = "acc/org/proj/repo"
	entry := func(m map[string]any) map[string]any { return map[string]any{"repositories": []any{m}} }
	cases := map[string]struct {
		body        map[string]any
		wantErr     string
		wantWarning bool
	}{
		"ok":             {entry(map[string]any{"repo_path": repo, "setting_enabled": true}), "", false},
		"embedded error": {entry(map[string]any{"repo_path": repo, "error": "boom"}), "boom", false},
		"empty":          {map[string]any{"repositories": []any{}}, "no repository result", false},
		"missing":        {map[string]any{}, "no repository result", false},
		"malformed":      {map[string]any{"repositories": []any{"x"}}, "malformed", false},
		"mismatch":       {entry(map[string]any{"repo_path": "acc/org/proj/other", "setting_enabled": true}), "different repository", false},
		"setting off":    {entry(map[string]any{"repo_path": repo, "setting_enabled": false}), "", true},
	}
	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			_, warning, err := checkOnboardResult(repo, tc.body)
			if tc.wantErr != "" && (err == nil || !strings.Contains(err.Error(), tc.wantErr)) || tc.wantErr == "" && (err != nil || (warning != "") != tc.wantWarning) {
				t.Fatalf("err=%v warning=%q, want err %q warning %v", err, warning, tc.wantErr, tc.wantWarning)
			}
		})
	}
}

func TestEnableAICRRepository_UsesImmediateParentSpace(t *testing.T) {
	f := newFake(t, map[string]reply{"POST /gateway/aicr/api/v2/onboard": ok(`{"repositories":[{"repo_path":"acc/org/proj/repo","setting_enabled":true}]}`)})
	if err := enableAICRRepositoryWorkflow(testCtx(t, f, map[string]string{"repo_path": "acc/org/proj/repo"}, nil)); err != nil {
		t.Fatal(err)
	}
	if len(f.reqs) != 1 || !strings.Contains(f.reqs[0].query, "space_path=acc%2Forg%2Fproj") || !strings.Contains(f.reqs[0].body, `"repo_path":"acc/org/proj/repo"`) {
		t.Fatalf("unexpected request: %+v", f.reqs)
	}
}

func TestCheckDisableResult(t *testing.T) {
	cases := map[string]struct {
		raw       any
		confirmed bool
		wantErr   bool
	}{
		"false is confirmed":  {map[string]any{"ai_pullreq_review_enabled": false}, true, false},
		"true failed":         {map[string]any{"ai_pullreq_review_enabled": true}, false, true},
		"missing is unknown":  {map[string]any{}, false, false},
		"non-bool is unknown": {map[string]any{"ai_pullreq_review_enabled": "false"}, false, false},
		"nil is unknown":      {nil, false, false},
	}
	for name, c := range cases {
		confirmed, err := checkDisableResult("r", c.raw)
		if confirmed != c.confirmed || (err != nil) != c.wantErr {
			t.Errorf("%s: confirmed=%v err=%v", name, confirmed, err)
		}
	}
}

func TestDisableAICRRepository_NonCodeRepoSendsNoPatch(t *testing.T) {
	f := newFake(t, map[string]reply{repoRoute: resp(404, `{"message":"repo not found"}`)})
	err := disableAICRRepositoryWorkflow(testCtx(t, f, map[string]string{"repo_path": "acc/org/proj/repo"}, nil))
	if err == nil || err.Error() != "acc/org/proj/repo is not a Harness Code repository" || len(f.unsafe()) != 0 {
		t.Fatalf("err=%v unsafe=%v", err, f.unsafe())
	}
}

func TestValidateDismissInput_NoteBytes(t *testing.T) {
	long := strings.Repeat("a", 1000)
	if _, n, err := validateDismissInput("k", "accepted_risk", "  "+long+"  "); err != nil || n != long {
		t.Errorf("1000 bytes after trim: n=%d err=%v", len(n), err)
	}
	for note, wantErr := range map[string]bool{strings.Repeat("é", 501): true, strings.Repeat("é", 500): false} {
		if _, _, err := validateDismissInput("k", "accepted_risk", note); (err != nil) != wantErr {
			t.Errorf("%d-byte note: err=%v, want error=%v", len(note), err, wantErr)
		}
	}
	if _, _, err := validateDismissInput("k", "bogus", ""); err == nil {
		t.Error("bad reason accepted")
	}
	for _, bad := range []string{".", "..", " .. "} {
		if _, err := validateFindingKey(bad); err == nil {
			t.Errorf("dot key %q accepted", bad)
		}
	}
}

func TestDismissAndUndo_KeyEscapingAndErrorMapping(t *testing.T) {
	const dismiss, undo = "POST /gateway/aicr/api/v1/pullreqs/7/findings/a%2Fb/dismiss", "POST /gateway/aicr/api/v1/pullreqs/7/findings/a%2Fb/undo"
	f := newFake(t, map[string]reply{dismiss: resp(http.StatusCreated, `{"finding_key":"a/b","reason":"accepted_risk","dismissed":1,"dismissed_by":{"uid":"u"}}`)})
	ctx := testCtx(t, f, prIDs, map[string]any{"key": "a/b", "reason": "accepted_risk"})
	if err := dismissAICRFindingWorkflow(ctx); err != nil || len(f.reqs) != 1 {
		t.Fatalf("dismiss: err=%v requests=%+v, want one request on the escaped key path", err, f.reqs)
	}

	cases := []struct {
		name    string
		route   string
		rep     reply
		run     func() error
		wantErr string
	}{
		{"dismiss 409 already dismissed", dismiss, resp(409, `{"message":"finding \"a/b\" is already dismissed"}`), func() error { return dismissAICRFindingWorkflow(ctx) }, "finding a/b is already dismissed"},
		{"dismiss other 409 passes through", dismiss, resp(409, `{"message":"stale review run"}`), func() error { return dismissAICRFindingWorkflow(ctx) }, "stale review run"},
		{"undo not dismissed", undo, resp(404, `{"message":"finding \"a/b\" is not dismissed"}`), func() error { return undoDismissAICRFindingWorkflow(ctx) }, "finding a/b is not dismissed"},
		{"undo other 404 passes through", undo, resp(404, `{"message":"pull request 7 has no AI review"}`), func() error { return undoDismissAICRFindingWorkflow(ctx) }, "has no AI review"},
	}
	for _, c := range cases {
		f.set(c.route, c.rep)
		if err := c.run(); err == nil || !strings.Contains(err.Error(), c.wantErr) {
			t.Errorf("%s: err=%v, want %q", c.name, err, c.wantErr)
		}
	}
}
