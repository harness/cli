// Copyright © 2026 Harness Inc.
// SPDX-License-Identifier: Apache-2.0

package aicr

import (
	"errors"
	"fmt"
	"io"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"unicode"

	"github.com/harness/cli/v3/pkg/client"
	"github.com/harness/cli/v3/pkg/cmdctx"
	"github.com/harness/cli/v3/pkg/console"
	"github.com/harness/cli/v3/pkg/registry"
)

const (
	getAICRReviewWorkflowID   = "get_aicr_review"
	aicrReviewTextFormatterID = "aicr_review_text"

	aicrFindingsPageLimit = 100
	aicrTopFindingsShown  = 10
)

func aicrPRPath(pr, leaf string) string {
	return "/gateway/aicr/api/v1/pullreqs/" + pr + "/" + leaf
}

func FetchReview(ctx *cmdctx.Ctx, repo, pr string) (map[string]any, error) {
	if _, err := splitRepoPath(repo); err != nil {
		return nil, err
	}
	prNum, err := strconv.ParseUint(pr, 10, 64)
	if err != nil || prNum == 0 {
		return nil, fmt.Errorf("invalid PR number %q", pr)
	}
	c := client.New(ctx)
	query := map[string]string{"repo_path": repo}

	rawReview, _, err := c.Get(aicrPRPath(pr, "review"), query)
	if isNotFound(err) {
		return nil, fmt.Errorf("%w %s in %s, or repo not found", ErrNoPR, pr, repo)
	}
	if err != nil {
		return nil, err
	}
	review := mapOf(rawReview)

	out := map[string]any{"repo_path": repo, "pr_number": int64(prNum)}
	if v, ok := review["source_sha"]; ok {
		out["source_sha"] = v
	}
	out["criteria"] = mapItems(review["criteria"], func(m map[string]any) map[string]any {
		return pick(m, "id", "status", "summary", "started", "ended")
	})
	verdictRunID := ""
	if v, ok := review["verdict"].(map[string]any); ok {
		out["verdict"] = pick(v, "run_id", "passed", "grade", "failing", "open", "new", "resolved", "rules_total", "rules_failed")
		verdictRunID, _ = v["run_id"].(string)
	}

	unavailable := map[string]any{}

	rawOverview, _, err := c.Get(aicrPRPath(pr, "overview"), query)
	switch {
	case isNotFound(err):
	case err != nil:
		unavailable["overview"] = err.Error()
	default:
		if ov := projectOverview(rawOverview); ov != nil {
			out["overview"] = ov
		}
	}

	rawFindings, _, err := c.Get(aicrPRPath(pr, "findings"), map[string]string{
		"repo_path": repo, "limit": strconv.Itoa(aicrFindingsPageLimit),
	})
	findingsOK := err == nil
	if err != nil {
		unavailable["findings"] = err.Error()
	}
	findingsRunID := ""
	if findingsOK {
		fm, _ := rawFindings.(map[string]any)
		findingsRunID, _ = fm["run_id"].(string)
		out["findings_run_id"] = findingsRunID
		findings := mapItems(fm["findings"], func(m map[string]any) map[string]any {
			p, _ := projectFinding(m).(map[string]any)
			return p
		})
		out["findings"] = findings
		counts, _ := fm["counts"].(map[string]any)
		out["findings_counts"] = pick(counts, "total", "critical", "major", "minor")
		total := int64(len(findings))
		if t, ok := counts["total"].(float64); ok {
			total = int64(t)
		}
		out["findings_total"] = total
		out["truncated"] = total > int64(len(findings))
		if d, ok := fm["dismissed"]; ok {
			out["dismissed"] = d
		}
		if findingsRunID != "" && verdictRunID != "" && findingsRunID != verdictRunID {
			out["generation_mismatch"] = fmt.Sprintf("findings are from run %s but the verdict is from run %s", findingsRunID, verdictRunID)
		}
	}

	if findingsOK && findingsRunID == "" && verdictRunID == "" {
		if err := repoExists(ctx, repo); err != nil {
			if errors.Is(err, errNoRepository) {
				return nil, err
			}
			unavailable["repository_check"] = err.Error()
		} else {
			out["note"] = "no successful review is recorded"
		}
	}

	if len(unavailable) > 0 {
		out["unavailable"] = unavailable
	}
	return out, nil
}

func projectOverview(v any) map[string]any {
	m, ok := v.(map[string]any)
	if !ok {
		return nil
	}
	nonBlank := func(k string) bool { return strings.TrimSpace(str(m[k])) != "" }
	out := map[string]any{}
	for _, k := range []string{"status", "commit_sha", "content"} {
		if nonBlank(k) {
			out[k] = m[k]
		}
	}
	// Mirrors AICR backend resolveStatus: pre-status overview rows omit status and
	// use a non-empty risk to distinguish a completed overview from a running one.
	if !nonBlank("status") && (nonBlank("risk") || len(out) > 0) {
		out["status"] = "running"
		if nonBlank("risk") {
			out["status"] = "success"
		}
	}
	if len(out) == 0 {
		return nil
	}
	if u, ok := m["updated"]; ok {
		out["updated"] = u
	}
	return out
}

func getAICRReviewWorkflow(ctx *cmdctx.Ctx) error {
	cs := ctx.Resolver.GetSpec("get", "aicr_review")
	if cs == nil || cs.Endpoint == nil {
		return fmt.Errorf("get aicr_review command spec not found")
	}
	if cmdctx.GetBool(ctx.FlagValues, "list-fields") {
		_, err := registry.RunEndpoint(ctx, cs.Endpoint)
		return err
	}
	if err := aicrIDsValidator(ctx, cmdctx.EndpointRequest{}); err != nil {
		return err
	}
	review, err := FetchReview(ctx, ctx.Ids["repo_path"], ctx.Ids["pr_number"])
	if err != nil {
		return err
	}
	return registry.RenderSingleItem(ctx, cs.Endpoint, integralNumbers(review))
}

func aicrReviewTextFormatter(w io.Writer, d cmdctx.DataAccessor) error {
	m, _ := d.GetData().(map[string]any)
	fmt.Fprintf(w, "\n%s  PR #%v\n", console.WithBold(str(m["repo_path"])), m["pr_number"])
	WriteReview(w, m, true)
	return nil
}

func str(v any) string {
	switch t := v.(type) {
	case nil:
		return ""
	case string:
		return t
	case float64:
		return strconv.FormatFloat(t, 'f', -1, 64)
	default:
		return fmt.Sprint(t)
	}
}

func mapOf(v any) map[string]any {
	m, _ := v.(map[string]any)
	return m
}

func severityRank(s string) int {
	switch s {
	case "critical":
		return 0
	case "major":
		return 1
	case "minor":
		return 2
	}
	return 3
}

func findingLocation(f map[string]any) string {
	loc := str(f["path"])
	start := str(f["line_start"])
	if start == "" {
		return loc
	}
	loc += ":" + start
	if end := str(f["line_end"]); end != "" && end != start {
		loc += "-" + end
	}
	return loc
}

var termEscapeRe = regexp.MustCompile(`\x1b(?:\][^\x07\x1b]*(?:\x07|\x1b\\)|\[[0-?]*[ -/]*[@-~]|[@-Z\\-_])`)

func sanitizeTerminal(s string) string {
	s = termEscapeRe.ReplaceAllString(s, "")
	return strings.Map(func(r rune) rune {
		if r == '\n' || r == '\t' {
			return r
		}
		if unicode.IsControl(r) {
			return -1
		}
		return r
	}, s)
}

func findingDetailText(f map[string]any) string {
	for _, k := range []string{"text", "summary", "message"} {
		if s := strings.TrimSpace(str(f[k])); s != "" {
			return s
		}
	}
	return ""
}

func WriteReview(w io.Writer, m map[string]any, detailed bool) {
	if sha := str(m["source_sha"]); sha != "" {
		fmt.Fprintf(w, "Criteria SHA (current head): %s\n", sha)
	}

	if v := mapOf(m["verdict"]); v != nil {
		result := "failed"
		if p, _ := v["passed"].(bool); p {
			result = "passed"
		}
		fmt.Fprintf(w, "\nVerdict: %s", result)
		if g := str(v["grade"]); g != "" {
			fmt.Fprintf(w, "  grade %s", g)
		}
		fmt.Fprintf(w, "  (run %s)\n", str(v["run_id"]))
		fmt.Fprintf(w, "  %s failing · %s open · %s new · %s resolved · rules failed %s/%s\n",
			str(v["failing"]), str(v["open"]), str(v["new"]), str(v["resolved"]), str(v["rules_failed"]), str(v["rules_total"]))
	} else {
		fmt.Fprintln(w, "\nVerdict: none")
	}

	if criteria, _ := m["criteria"].([]any); len(criteria) > 0 {
		fmt.Fprintln(w, "\nCriteria")
		for _, c := range criteria {
			cm := mapOf(c)
			line := fmt.Sprintf("  %-10s %s", sanitizeTerminal(str(cm["status"])), sanitizeTerminal(str(cm["id"])))
			if s := sanitizeTerminal(str(cm["summary"])); s != "" {
				line += "  " + s
			}
			fmt.Fprintln(w, line)
		}
	}

	if findings, ok := m["findings"].([]any); ok && str(m["findings_run_id"]) != "" {
		counts := mapOf(m["findings_counts"])
		fmt.Fprintf(w, "\nFindings (run %s): %s total", str(m["findings_run_id"]), str(m["findings_total"]))
		fmt.Fprintf(w, " · %s critical · %s major · %s minor", str(counts["critical"]), str(counts["major"]), str(counts["minor"]))
		if d, ok := m["dismissed"]; ok {
			fmt.Fprintf(w, " · %s dismissed (run-level)", str(d))
		}
		fmt.Fprintln(w)
		var shown []map[string]any
		for _, f := range findings {
			fm := mapOf(f)
			if fm == nil {
				continue
			}
			if !detailed && str(fm["status"]) == "dismissed" {
				continue
			}
			shown = append(shown, fm)
		}
		sort.SliceStable(shown, func(i, j int) bool {
			di := str(shown[i]["status"]) == "dismissed"
			dj := str(shown[j]["status"]) == "dismissed"
			if di != dj {
				return !di
			}
			return severityRank(str(shown[i]["severity"])) < severityRank(str(shown[j]["severity"]))
		})
		for i, f := range shown {
			if i == aicrTopFindingsShown {
				if detailed {
					fmt.Fprintf(w, "  … %d more findings on this page\n", len(shown)-i)
				} else {
					fmt.Fprintf(w, "  … %d more open findings on this page\n", len(shown)-i)
				}
				break
			}
			loc := sanitizeTerminal(findingLocation(f))
			title := sanitizeTerminal(str(f["title"]))
			if !detailed {
				fmt.Fprintf(w, "  %-8s %s  %s\n", sanitizeTerminal(str(f["severity"])), loc, title)
				continue
			}
			status := sanitizeTerminal(str(f["status"]))
			if status == "" {
				status = "open"
			}
			header := fmt.Sprintf("  %-8s %-9s %s  %s", sanitizeTerminal(str(f["severity"])), status, loc, title)
			if status == "dismissed" {
				if reason := sanitizeTerminal(str(mapOf(f["dismissal"])["reason"])); reason != "" {
					header += fmt.Sprintf("  (%s)", reason)
				}
			}
			fmt.Fprintln(w, header)
			if body := sanitizeTerminal(findingDetailText(f)); body != "" {
				for _, line := range strings.Split(body, "\n") {
					if strings.TrimSpace(line) == "" {
						continue
					}
					fmt.Fprintf(w, "    %s\n", line)
				}
			}
		}
		if t, _ := m["truncated"].(bool); t {
			fmt.Fprintf(w, "  Showing the first %d of %s findings; list the rest with `harness list aicr_finding %s/%s`\n",
				len(findings), str(m["findings_total"]), str(m["repo_path"]), str(m["pr_number"]))
		}
	}

	if ov := mapOf(m["overview"]); ov != nil {
		fmt.Fprintf(w, "\nOverview: %s", str(ov["status"]))
		if sha := str(ov["commit_sha"]); sha != "" {
			fmt.Fprintf(w, "  (commit %s)", sha)
		}
		fmt.Fprintln(w)
		if c := sanitizeTerminal(strings.TrimSpace(str(ov["content"]))); c != "" {
			fmt.Fprintf(w, "%s\n", console.RenderMarkdown(c))
		}
	}

	var notes []string
	if n := str(m["generation_mismatch"]); n != "" {
		notes = append(notes, "generation mismatch: "+n)
	}
	if n := str(m["note"]); n != "" {
		notes = append(notes, n)
	}
	if u := mapOf(m["unavailable"]); len(u) > 0 {
		keys := make([]string, 0, len(u))
		for k := range u {
			keys = append(keys, k)
		}
		sort.Strings(keys)
		for _, k := range keys {
			notes = append(notes, fmt.Sprintf("%s unavailable: %s", k, str(u[k])))
		}
	}
	if len(notes) > 0 {
		fmt.Fprintln(w)
		for _, n := range notes {
			fmt.Fprintf(w, "Note: %s\n", n)
		}
	}
}
