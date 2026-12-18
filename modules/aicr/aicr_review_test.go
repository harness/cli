// Copyright © 2026 Harness Inc.
// SPDX-License-Identifier: Apache-2.0

package aicr

import (
	"errors"
	"strings"
	"testing"
)

const (
	prRoutePrefix = "GET /gateway/aicr/api/v1/pullreqs/7/"
	repoRoute     = "GET /gateway/code/api/v1/repos/acc/org/proj/repo/+/"
)

func runReview(t *testing.T, routes map[string]reply) (*fakeAICR, map[string]any, error) {
	t.Helper()
	f := newFake(t, routes)
	out, err := FetchReview(testCtx(t, f, nil, nil), "acc/org/proj/repo", "7")
	return f, out, err
}

func TestFetchAICRReview(t *testing.T) {
	verdict := func(run string) reply {
		return ok(`{"source_sha":"abc","criteria":[],"verdict":{"run_id":"` + run + `","passed":true,"grade":"A"}}`)
	}
	findings := func(run string) reply {
		return ok(`{"run_id":"` + run + `","counts":{"total":150,"critical":0,"major":0,"minor":150},"dismissed":2,"findings":[{"key":"k","severity":"minor"}]}`)
	}
	emptyFindings := ok(`{"run_id":"","findings":[]}`)

	t.Run("generation mismatch is noted, no extra repo call, truncation flagged", func(t *testing.T) {
		f, out, err := runReview(t, map[string]reply{prRoutePrefix + "review": verdict("r1"), prRoutePrefix + "overview": ok(`{}`), prRoutePrefix + "findings": findings("r2")})
		if err != nil {
			t.Fatal(err)
		}
		if out["generation_mismatch"] == nil || out["note"] != nil || f.count("/repos/") != 0 {
			t.Errorf("mismatch=%v note=%v repoCalls=%d", out["generation_mismatch"], out["note"], f.count("/repos/"))
		}
		if out["truncated"] != true || out["findings_total"] != int64(150) || out["findings_run_id"] != "r2" {
			t.Errorf("truncation/run fields wrong: %v", out)
		}
	})

	t.Run("findings failure is unavailable and never a no-review note", func(t *testing.T) {
		f, out, err := runReview(t, map[string]reply{
			prRoutePrefix + "review": ok(`{"criteria":[]}`), prRoutePrefix + "overview": ok(`{}`), prRoutePrefix + "findings": resp(500, `{"message":"boom"}`),
		})
		if err != nil {
			t.Fatal(err)
		}
		u, _ := out["unavailable"].(map[string]any)
		if u["findings"] == nil || out["note"] != nil || out["findings"] != nil || f.count("/repos/") != 0 {
			t.Errorf("unavailable=%v note=%v repoCalls=%d", u, out["note"], f.count("/repos/"))
		}
	})

	t.Run("empty run_id checks the repo once", func(t *testing.T) {
		routes := map[string]reply{prRoutePrefix + "review": ok(`{"criteria":[]}`), prRoutePrefix + "overview": ok(`{}`), prRoutePrefix + "findings": emptyFindings, repoRoute: ok(`{}`)}
		f, out, err := runReview(t, routes)
		if err != nil || out["note"] != "no successful review is recorded" || f.count("/repos/") != 1 {
			t.Fatalf("err=%v note=%v repoCalls=%d", err, out["note"], f.count("/repos/"))
		}
		routes[repoRoute] = resp(404, `{}`)
		if _, _, err := runReview(t, routes); !errors.Is(err, errNoRepository) {
			t.Fatalf("missing repo: err=%v", err)
		}
	})

	t.Run("a verdict contradicting empty findings suppresses the note", func(t *testing.T) {
		f, out, err := runReview(t, map[string]reply{prRoutePrefix + "review": verdict("r1"), prRoutePrefix + "overview": ok(`{}`), prRoutePrefix + "findings": emptyFindings})
		if err != nil || out["note"] != nil || f.count("/repos/") != 0 {
			t.Fatalf("err=%v note=%v repoCalls=%d", err, out["note"], f.count("/repos/"))
		}
	})

	t.Run("review 404 is fatal and makes no further request", func(t *testing.T) {
		f, _, err := runReview(t, map[string]reply{prRoutePrefix + "review": resp(404, `{}`)})
		if !errors.Is(err, ErrNoPR) || err.Error() != "no PR 7 in acc/org/proj/repo, or repo not found" || len(f.reqs) != 1 {
			t.Fatalf("err=%v requests=%d", err, len(f.reqs))
		}
	})

	t.Run("overview 404 or blank means no overview, not unavailable", func(t *testing.T) {
		for name, overview := range map[string]reply{"404": resp(404, `{}`), "blank": ok(`{"content":"","commit_sha":""}`)} {
			_, out, err := runReview(t, map[string]reply{prRoutePrefix + "review": verdict("r1"), prRoutePrefix + "overview": overview, prRoutePrefix + "findings": findings("r1")})
			if err != nil || out["overview"] != nil || out["unavailable"] != nil {
				t.Fatalf("%s: err=%v overview=%v unavailable=%v", name, err, out["overview"], out["unavailable"])
			}
		}
	})
}

func TestProjectOverview_LegacyStatus(t *testing.T) {
	cases := []struct {
		name string
		in   map[string]any
		want any
	}{
		{"blank stays blank", map[string]any{"content": "", "commit_sha": ""}, nil},
		{"content without risk is running", map[string]any{"content": "text"}, "running"},
		{"risk present is success", map[string]any{"content": "text", "risk": "low"}, "success"},
		{"explicit status wins", map[string]any{"status": "error", "risk": "low"}, "error"},
	}
	for _, c := range cases {
		out := projectOverview(c.in)
		if c.want == nil && out != nil {
			t.Errorf("%s: overview = %v, want nil", c.name, out)
		} else if out["status"] != c.want {
			t.Errorf("%s: status = %v, want %v", c.name, out["status"], c.want)
		}
	}
}

func TestWriteReview_SanitizesTerminalEscapes(t *testing.T) {
	var buf strings.Builder
	WriteReview(&buf, map[string]any{
		"findings_run_id": "r1",
		"findings_total":  1,
		"findings_counts": map[string]any{"critical": 1, "major": 0, "minor": 0},
		"findings": []any{map[string]any{
			"severity":   "critical",
			"status":     "dismissed",
			"path":       "src/app.go",
			"line_start": 10,
			"title":      "Spoof\x1b[31mRed\x1b[0m",
			"text":       "Line1\x1b]8;;https://evil.test\x07click\x1b]8;;\x07\r\nLine2\x00",
			"dismissal":  map[string]any{"reason": "accepted_risk\x1b[2J"},
		}},
	}, true)
	got := buf.String()
	if strings.ContainsAny(got, "\x1b\x07\x00\r") {
		t.Fatalf("unsanitized control characters remained in output: %q", got)
	}
	for _, want := range []string{"SpoofRed", "Line1click", "Line2", "(accepted_risk)"} {
		if !strings.Contains(got, want) {
			t.Errorf("missing %q in output:\n%s", want, got)
		}
	}
}
