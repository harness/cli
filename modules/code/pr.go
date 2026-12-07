// Copyright © 2026 Harness Inc.
// SPDX-License-Identifier: Apache-2.0

package code

import (
	"errors"
	"fmt"
	"io"
	"strings"
	"time"

	"github.com/harness/cli/v3/pkg/cmdctx"
	"github.com/harness/cli/v3/pkg/console"
	"github.com/harness/cli/v3/pkg/exprenv"
	"github.com/harness/cli/v3/pkg/extractutil"
	"github.com/harness/cli/v3/pkg/format"
	"github.com/harness/cli/v3/pkg/hlog"
	"github.com/harness/cli/v3/pkg/registry"
	"github.com/harness/cli/v3/pkg/spec"
)

const getPRWorkflowID = "get_pr"
const prTextFormatterID = "pr_text"

// isMachineFormat mirrors exprenv.isMachineFormat (unexported): these formats are
// meant for structured consumption, so extra ad hoc sections are skipped.
func isMachineFormat(format string) bool {
	switch format {
	case "json", "jsonl", "yaml", "csv", "tsv", "markdown", "ui":
		return true
	}
	return false
}

// GetPRWorkflow implements "get pr". The base pull request is a hard fail; the activity
// summary and the AI review are best-effort and never fail the command.
func GetPRWorkflow(ctx *cmdctx.Ctx) error {
	baseSpec := ctx.Resolver.GetSpec("get", "pr")
	if baseSpec == nil || baseSpec.Endpoint == nil {
		return fmt.Errorf("get pr command spec not found")
	}

	if isMachineFormat(ctx.FormatFlags.Format) || cmdctx.GetBool(ctx.FlagValues, "list-fields") {
		_, err := registry.RunEndpoint(ctx, baseSpec.Endpoint)
		return err
	}

	pr, err := registry.CallEndpoint(ctx, baseSpec.Endpoint)
	if err != nil {
		return err
	}

	activityEndpoint := &spec.EndpointSpec{
		Path: "/code/api/v1/repos/{{ctx.idParts[0]}}/pullreq/{{ctx.idParts[1]}}/activities",
	}
	activityData, err := registry.CallEndpoint(ctx, activityEndpoint)
	if err != nil {
		hlog.Warn("activity fetch failed, omitting comments summary from get pr", "err", err)
		activityData = nil
	}

	return renderPR(ctx, baseSpec, pr, activityData, fetchPRAICRReview(ctx))
}

func fetchPRAICRReview(ctx *cmdctx.Ctx) map[string]any {
	parts := strings.Split(ctx.Id, "/")
	if len(parts) != 2 {
		return nil
	}
	a := ctx.ScopedAuth()
	scope := make([]string, 0, 4)
	for _, p := range []string{a.AccountID, a.OrgID, a.ProjectID, parts[0]} {
		if p != "" {
			scope = append(scope, p)
		}
	}
	review, err := fetchAICRReview(ctx, strings.Join(scope, "/"), parts[1])
	if err != nil {
		hlog.Warn("AI review fetch failed, omitting it from get pr", "err", err)
		if errors.Is(err, errNoPR) {
			return nil
		}
		return map[string]any{"unavailable": map[string]any{"review": err.Error()}}
	}
	return review
}

// renderPR prints "get pr" in parts: labeled fields, description, comments summary,
// AI review, footer.
func renderPR(ctx *cmdctx.Ctx, baseSpec *spec.CommandSpec, pr any, activityData any, aicr map[string]any) error {
	w, err := format.OpenWriter(ctx.FormatFlags.OutFile)
	if err != nil {
		return err
	}

	exprEnv := exprenv.Make(ctx)
	interpolate := func(tmpl string, item any) string {
		s, _ := exprenv.ResolvePath(exprenv.WithIt(exprEnv, item), tmpl)
		return s
	}
	data := extractutil.MakeDataAccessor(exprEnv, pr)

	renderPRHeader(w, data)

	renderPRDescription(w, data)

	if activities, ok := activityData.([]any); ok {
		fmt.Fprintln(w)
		renderCommentsSummary(w, activities, time.Now(), "harness list pr_comment "+ctx.Id)
	}

	if aicr != nil {
		fmt.Fprintln(w)
		printDivider(w, "AI Review")
		writeAICRReview(w, aicr)
		fmt.Fprintln(w)
	}

	_, err = fmt.Fprint(w, interpolate(baseSpec.Endpoint.TextFooter, pr))
	return err
}

// renderPRHeader prints a gh-pr-view-style header: "#<number> <title>" with a
// colorized state/draft badge, then compact author/branch and stat summary lines.
func renderPRHeader(w io.Writer, d cmdctx.DataAccessor) {
	number := d.GetInt64("it.number")
	title := d.GetString("it.title")
	state := strings.ToLower(d.GetString("it.state"))

	badge := state
	if d.GetBool("it.is_draft") && state == "open" {
		badge = "draft"
	}

	when := d.GetInt64("it.created")
	if merged := d.GetInt64("it.merged"); merged > 0 {
		when = merged
	}

	fmt.Fprintf(w, "\n%s %s  %s\n\n",
		console.WithBold(title),
		fmt.Sprintf("#%d", number),
		relativeTime(when),
	)

	author := d.GetString("it.author.display_name")
	source := d.GetString("it.source_branch")
	target := d.GetString("it.target_branch")
	fmt.Fprintf(w, "%s • %s wants to merge %s into %s\n",
		console.WithColor(prStateColor(badge), strings.ToUpper(badge)), author, source, target)

	files := d.GetInt64("it.stats.files_changed")
	commits := d.GetInt64("it.stats.commits")
	additions := d.GetInt64("it.stats.additions")
	deletions := d.GetInt64("it.stats.deletions")
	fmt.Fprintf(w, "%d file%s changed · %d commit%s · %s %s ",
		files, plural(files), commits, plural(commits),
		console.WithColor(console.ColorGreen, fmt.Sprintf("+%d", additions)),
		console.WithColor(console.ColorRed, fmt.Sprintf("-%d", deletions)),
	)

	var extras []string
	if check := d.GetString("it.merge_check_status"); check != "" {
		extras = append(extras, checkStatusText(check))
	}
	if required := d.GetInt64("it.stats.reviews.required_count"); required > 0 {
		approved := d.GetInt64("it.stats.reviews.latest_approvals")
		extras = append(extras, fmt.Sprintf("Reviews: %d/%d approved", approved, required))
	}
	if len(extras) > 0 {
		fmt.Fprintln(w, strings.Join(extras, " · "))
	}

	fmt.Fprintln(w)
}

// dividerPad is the dash count on each side of a printDivider label.
const dividerPad = 8

// printDivider prints a colorized "──── Label ────" section divider.
func printDivider(w io.Writer, label string) {
	pad := strings.Repeat("─", dividerPad)
	fmt.Fprintln(w, console.WithColor(console.ColorBrightBlack, pad+" "+label+" "+pad))
}

// renderPRDescription prints the PR's description as a heading-delimited markdown block.
func renderPRDescription(w io.Writer, d cmdctx.DataAccessor) {
	fmt.Fprintln(w)
	printDivider(w, "Description")
	if desc := strings.TrimSpace(d.GetString("it.description")); desc != "" {
		fmt.Fprintf(w, "\n%s\n", console.RenderMarkdown(desc))
	}
}

// prTextFormatter renders the header and description shared by "get pr"'s full CLI
// output and the --ui detail pane. It's registered as the "pr" endpoint's
// text_formatter so both paths render consistently — the --ui pane only ever fetches
// the base pr payload (a TextFormatterFn has no access to ctx.Resolver to also pull
// in the activity section GetPRWorkflow composes separately).
func prTextFormatter(w io.Writer, d cmdctx.DataAccessor) error {
	renderPRHeader(w, d)
	renderPRDescription(w, d)
	return nil
}

// checkStatusText renders a merge_check_status value as a colorized one-liner,
// following gh pr view's "✓ Checks passing" style.
func checkStatusText(status string) string {
	switch strings.ToLower(status) {
	case "mergeable":
		return console.WithColor(console.ColorGreen, "• ✓ Checks passing")
	case "unchecked", "checking":
		return console.WithColor(console.ColorYellow, "• … Checks running")
	default:
		return console.WithColor(console.ColorRed, "• ✗ Checks failing ("+status+")")
	}
}

// plural returns "s" unless n is exactly 1.
func plural(n int64) string {
	if n == 1 {
		return ""
	}
	return "s"
}

// prStateColor maps a PR state/badge ("open"/"draft"/"merged"/"closed",
// case-insensitive) to the color it's displayed in, following riskColor's
// green/yellow/red conventions. Returns 0 (no color) for any other value.
func prStateColor(state string) console.Color {
	switch strings.ToLower(state) {
	case "open":
		return console.ColorGreen
	case "draft":
		return console.ColorYellow
	case "merged":
		return console.ColorMagenta
	case "closed":
		return console.ColorRed
	default:
		return 0
	}
}

// createPRBodyFn builds the pull request create body.
// Required: --set title=<title> source_branch=<branch> target_branch=<branch>
// Optional: --set description=<text>  OR  -f <file> for multi-line description.
func createPRBodyFn(ctx *cmdctx.Ctx) (any, error) {
	title := ctx.SetArgs["title"]
	if title == "" {
		return nil, fmt.Errorf("--set title=<title> is required")
	}
	sourceBranch := ctx.SetArgs["source_branch"]
	if sourceBranch == "" {
		return nil, fmt.Errorf("--set source_branch=<branch> is required")
	}
	targetBranch := ctx.SetArgs["target_branch"]
	if targetBranch == "" {
		targetBranch = "main"
	}

	description := ctx.SetArgs["description"]

	// -f / --file overrides --set description when provided
	if fileText, err := cmdctx.SlurpInputFile(ctx.FlagValues); err == nil && strings.TrimSpace(fileText) != "" {
		description = strings.TrimRight(fileText, "\n")
	}

	isDraft := ctx.SetArgs["is_draft"] == "true"

	body := map[string]any{
		"title":         title,
		"source_branch": sourceBranch,
		"target_branch": targetBranch,
		"description":   description,
		"is_draft":      isDraft,
	}
	return body, nil
}
