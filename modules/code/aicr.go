// Copyright © 2026 Harness Inc.
// SPDX-License-Identifier: Apache-2.0

package code

import (
	"errors"
	"fmt"
	"math"
	"net/http"
	"net/url"
	"os"
	"strconv"
	"strings"

	"github.com/harness/cli/v3/pkg/client"
	"github.com/harness/cli/v3/pkg/cmdctx"
	"github.com/harness/cli/v3/pkg/endpoint"
	"github.com/harness/cli/v3/pkg/registry"
	"github.com/harness/cli/v3/pkg/spec"
)

const (
	aicrReviewFetchFnID     = "aicr_review_fetch"
	aicrFindingFetchFnID    = "aicr_finding_fetch"
	aicrRunFetchFnID        = "aicr_run_fetch"
	aicrRepositoryFetchFnID = "aicr_repository_fetch"
	aicrRuleFetchFnID       = "aicr_rule_fetch"
	aicrConventionFetchFnID = "aicr_convention_fetch"

	getAICRReviewStatusWorkflowID = "get_aicr_review_status"
	getAICRRunWorkflowID          = "get_aicr_run"
	getAICRSettingWorkflowID      = "get_aicr_setting"
	getAICRGateWorkflowID         = "get_aicr_gate"
	getAICRRuleWorkflowID         = "get_aicr_rule"
	getAICRConventionWorkflowID   = "get_aicr_convention"

	aicrSettingQueryParamsFnID    = "aicr_setting_query_params"
	aicrRepoConfigQueryParamsFnID = "aicr_repo_config_query_params"
	aicrIDsValidatorID            = "aicr_ids_validator"
)

func registerAICR(reg registry.ModuleRegistrar) {
	registerAICRRepoWrites(reg)
	reg.RegisterFetchFn(aicrReviewFetchFnID, projectedFetchFn(projectReviewRow, nil))
	reg.RegisterFetchFn(aicrFindingFetchFnID, projectedFetchFn(projectFinding, warnWhenNoSuccessfulReview))
	reg.RegisterFetchFn(aicrRunFetchFnID, projectedFetchFn(projectRun, checkRepoWhenEmpty(noRuns)))
	reg.RegisterFetchFn(aicrRepositoryFetchFnID, projectedFetchFn(projectRepository, nil))
	reg.RegisterFetchFn(aicrRuleFetchFnID, projectedFetchFn(projectRule, nil))
	reg.RegisterFetchFn(aicrConventionFetchFnID, projectedFetchFn(projectConvention, nil))

	reg.RegisterWorkflow(getAICRReviewWorkflowID, getAICRReviewWorkflow)
	reg.RegisterTextFormatter(aicrReviewTextFormatterID, aicrReviewTextFormatter)
	reg.RegisterWorkflow(getAICRReviewStatusWorkflowID, projectedGetWorkflow("aicr_review:status", projectReviewStatus, checkRepoWhenEmpty(noReviewStatus)))
	reg.RegisterWorkflow(getAICRRunWorkflowID, projectedGetWorkflow("aicr_run", projectRun, nil))
	reg.RegisterWorkflow(getAICRSettingWorkflowID, projectedGetWorkflow("aicr_setting", projectSetting, checkRepoWhenNoOwnRow))
	reg.RegisterWorkflow(getAICRGateWorkflowID, projectedGetWorkflow("aicr_gate", projectGate, nil))
	reg.RegisterWorkflow(getAICRRuleWorkflowID, getPolicyWorkflow(aicrRules))
	reg.RegisterWorkflow(getAICRConventionWorkflowID, getPolicyWorkflow(aicrConventions))

	reg.RegisterQueryParamsFn(aicrSettingQueryParamsFnID, aicrSettingQueryParamsFn)
	reg.RegisterQueryParamsFn(aicrRepoConfigQueryParamsFnID, aicrRepoConfigQueryParamsFn)
	reg.RegisterEndpointValidatorFn(aicrIDsValidatorID, aicrIDsValidator)
	registerAICRPolicyWrites(reg)
}

type repoPath struct {
	Full      string
	SpacePath string
	Leaf      string
}

var (
	errNoRepository = errors.New("no repository")
	errNoPR         = errors.New("no PR")
)

func splitRepoPath(p string) (repoPath, error) {
	segs := strings.Split(p, "/")
	if len(segs) < 2 || len(segs) > 4 {
		return repoPath{}, fmt.Errorf("invalid repo_path %q: expected <account>/<org>/<project>/<repo> (org and project optional)", p)
	}
	for _, s := range segs {
		if s == "" || s == "." || s == ".." || strings.TrimSpace(s) != s {
			return repoPath{}, fmt.Errorf("invalid repo_path %q: empty, whitespace, . or .. path segment", p)
		}
	}
	return repoPath{Full: p, Leaf: segs[len(segs)-1], SpacePath: strings.Join(segs[:len(segs)-1], "/")}, nil
}

func escapeRepoPath(repo string) string {
	segs := strings.Split(repo, "/")
	for i, s := range segs {
		segs[i] = url.PathEscape(s)
	}
	return strings.Join(segs, "/")
}

func aicrNotEnabledError(repo string) error {
	return fmt.Errorf("AI code review is not enabled for %s; run `harness update aicr_repository:enable %s`", repo, repo)
}

func apiError(err error) *client.APIError {
	var apiErr *client.APIError
	errors.As(err, &apiErr)
	return apiErr
}

func isNotFound(err error) bool {
	e := apiError(err)
	return e != nil && e.Status == http.StatusNotFound
}

// AICR answers a wrong repo_path with the same empty result as an unknown PR or an
// unconfigured repository, so empty results are cross-checked against Harness Code.
func repoExists(ctx *cmdctx.Ctx, repo string) error {
	_, _, err := client.New(ctx).Get("/gateway/code/api/v1/repos/"+escapeRepoPath(repo)+"/+/", nil)
	if isNotFound(err) {
		return fmt.Errorf("%w %s", errNoRepository, repo)
	}
	return err
}

func repoNotEnabled(ctx *cmdctx.Ctx, repo string) error {
	if err := repoExists(ctx, repo); err != nil {
		return err
	}
	return aicrNotEnabledError(repo)
}

func checkRepoWhenEmpty(empty func(raw any) bool) func(*cmdctx.Ctx, any) error {
	return func(ctx *cmdctx.Ctx, raw any) error {
		if repo := ctx.Ids["repo_path"]; repo != "" && empty(raw) {
			return repoExists(ctx, repo)
		}
		return nil
	}
}

func noRuns(raw any) bool {
	list, _ := raw.([]any)
	return len(list) == 0
}

func noReviewStatus(raw any) bool { return str(mapOf(raw)["status"]) == "" }

// repoConfigRow returns the repository's own AICR config row; a missing row means
// AI review is not enabled.
func repoConfigRow(ctx *cmdctx.Ctx, rp repoPath) (map[string]any, error) {
	raw, _, err := client.New(ctx).Get("/gateway/aicr/api/v1/config/repo", map[string]string{
		"space_path":      rp.SpacePath,
		"repo_identifier": rp.Leaf,
	})
	if isNotFound(err) {
		return nil, repoNotEnabled(ctx, rp.Full)
	}
	if err != nil {
		return nil, err
	}
	row := mapOf(raw)
	if id, _ := row["id"].(float64); id <= 0 {
		return nil, repoNotEnabled(ctx, rp.Full)
	}
	return row, nil
}

func repoConfigIDFor(ctx *cmdctx.Ctx, repo string) (int64, error) {
	rp, err := splitRepoPath(repo)
	if err != nil {
		return 0, err
	}
	row, err := repoConfigRow(ctx, rp)
	if err != nil {
		return 0, err
	}
	id, _ := row["id"].(float64)
	return int64(id), nil
}

func aicrRepoConfigQueryParamsFn(ctx *cmdctx.Ctx) (map[string]string, error) {
	repo := cmdctx.GetString(ctx.FlagValues, "repo")
	if repo == "" {
		return nil, nil
	}
	id, err := repoConfigIDFor(ctx, repo)
	if err != nil {
		return nil, queryParamsError{err}
	}
	return map[string]string{"repo_config_id": strconv.FormatInt(id, 10)}, nil
}

// queryParamsError marks an error from an AICR query_params_fn so the fetch wrappers can
// drop the core "query_params_fn <name>:" prefix before it reaches the user.
type queryParamsError struct{ error }

func (e queryParamsError) Unwrap() error { return e.error }

func userError(err error) error {
	var qe queryParamsError
	if errors.As(err, &qe) {
		return qe.error
	}
	return err
}

func aicrSettingQueryParamsFn(ctx *cmdctx.Ctx) (map[string]string, error) {
	repo := cmdctx.GetString(ctx.FlagValues, "repo")
	if repo == "" {
		return nil, nil
	}
	rp, err := splitRepoPath(repo)
	if err != nil {
		return nil, queryParamsError{err}
	}
	return map[string]string{"space_path": rp.SpacePath, "repo_identifier": rp.Leaf}, nil
}

func aicrIDsValidator(ctx *cmdctx.Ctx, _ cmdctx.EndpointRequest) error {
	if repo := ctx.Ids["repo_path"]; repo != "" {
		if _, err := splitRepoPath(repo); err != nil {
			return err
		}
	}
	if n := ctx.Ids["pr_number"]; n != "" {
		if num, err := strconv.ParseUint(n, 10, 64); err != nil || num == 0 {
			return fmt.Errorf("invalid PR number %q", n)
		}
	}
	return nil
}

func checkRepoWhenNoOwnRow(ctx *cmdctx.Ctx, raw any) error {
	repo := cmdctx.GetString(ctx.FlagValues, "repo")
	if id, _ := mapOf(raw)["id"].(float64); repo == "" || id > 0 {
		return nil
	}
	return repoNotEnabled(ctx, repo)
}

func warnWhenNoSuccessfulReview(ctx *cmdctx.Ctx, raw any) error {
	if runID, _ := mapOf(raw)["run_id"].(string); runID != "" {
		return nil
	}
	repo, pr := ctx.Ids["repo_path"], ctx.Ids["pr_number"]
	if repo == "" || pr == "" {
		return nil
	}
	if err := repoExists(ctx, repo); err != nil {
		return err
	}
	fmt.Fprintf(os.Stderr, "warning: no successful AI review is recorded for PR %s in %s, or the PR number is wrong; see `harness get aicr_review %s/%s`\n", pr, repo, repo, pr)
	return nil
}

// projectedFetchFn makes every list format, including --raw, see only the projection.
func projectedFetchFn(project func(any) any, inspect func(*cmdctx.Ctx, any) error) cmdctx.FetchFn {
	return func(ctx *cmdctx.Ctx, ep *spec.EndpointSpec, wantStart, wantCount int, cursor any) (*cmdctx.PageResult, error) {
		p, err := endpoint.HTTPFetchFn(ctx, ep, wantStart, wantCount, cursor)
		if err != nil {
			return nil, userError(err)
		}
		if inspect != nil {
			if err := inspect(ctx, p.Raw); err != nil {
				return nil, err
			}
		}
		p.Raw = nil
		for i, it := range p.Items {
			p.Items[i] = integralNumbers(project(it))
		}
		return p, nil
	}
}

func projectedGetWorkflow(noun string, project func(any) any, check func(*cmdctx.Ctx, any) error) registry.WorkflowFn {
	return func(ctx *cmdctx.Ctx) error {
		cs := ctx.Resolver.GetSpec("get", noun)
		if cs == nil || cs.Endpoint == nil {
			return fmt.Errorf("get %s command spec not found", noun)
		}
		if cmdctx.GetBool(ctx.FlagValues, "list-fields") {
			_, err := registry.RunEndpoint(ctx, cs.Endpoint)
			return err
		}
		raw, err := registry.CallEndpoint(ctx, cs.Endpoint)
		if err != nil {
			return userError(err)
		}
		if check != nil {
			if err := check(ctx, raw); err != nil {
				return err
			}
		}
		return registry.RenderSingleItem(ctx, cs.Endpoint, integralNumbers(project(raw)))
	}
}

func isAncestorSpace(spacePath, candidate string) bool {
	return candidate != "" && (spacePath == candidate || strings.HasPrefix(spacePath, candidate+"/"))
}

// checkPolicyAppliesToRepo rejects rows belonging to another repo or unrelated space,
// because GET /v1/{rules,conventions}/{id} ignores repo_path and space_path query params.
func checkPolicyAppliesToRepo(kind policyKind, id string, row map[string]any, rp repoPath, repoConfigID int64) error {
	rowRepoID, _ := row["repo_config_id"].(float64)
	if rowRepoID > 0 {
		if int64(rowRepoID) != repoConfigID {
			return fmt.Errorf("%s %s does not apply to repository %s; it belongs to another repository", kind.label, id, rp.Full)
		}
		return nil
	}
	if sp, _ := row["space_path"].(string); !isAncestorSpace(rp.SpacePath, sp) {
		return fmt.Errorf("%s %s does not apply to repository %s; it belongs to space %s", kind.label, id, rp.Full, sp)
	}
	return nil
}

// projectPolicyForRepo fills in inherited when reading a single row through --repo,
// since GET by id omits it while list includes it.
func projectPolicyForRepo(project func(any) any) func(any) any {
	return func(v any) any {
		r := project(v)
		if m := mapOf(r); m != nil {
			if _, ok := m["inherited"]; !ok {
				m["inherited"] = mapOf(v)["space_config_id"] != nil
			}
		}
		return r
	}
}

func getPolicyWorkflow(kind policyKind) registry.WorkflowFn {
	return func(ctx *cmdctx.Ctx) error {
		cs := ctx.Resolver.GetSpec("get", kind.noun)
		if cs == nil || cs.Endpoint == nil {
			return fmt.Errorf("get %s command spec not found", kind.noun)
		}
		if cmdctx.GetBool(ctx.FlagValues, "list-fields") {
			_, err := registry.RunEndpoint(ctx, cs.Endpoint)
			return err
		}
		if err := validatePolicyID(kind, ctx.Id); err != nil {
			return err
		}
		project := kind.project
		var check func(*cmdctx.Ctx, any) error
		if repo := cmdctx.GetString(ctx.FlagValues, "repo"); repo != "" {
			rp, err := splitRepoPath(repo)
			if err != nil {
				return err
			}
			repoConfigID, err := repoConfigIDFor(ctx, repo)
			if err != nil {
				return err
			}
			project = projectPolicyForRepo(kind.project)
			check = func(_ *cmdctx.Ctx, raw any) error {
				return checkPolicyAppliesToRepo(kind, ctx.Id, mapOf(raw), rp, repoConfigID)
			}
		}
		raw, err := registry.CallEndpoint(ctx, cs.Endpoint)
		if err != nil {
			return userError(err)
		}
		if check != nil {
			if err := check(ctx, raw); err != nil {
				return err
			}
		}
		return registry.RenderSingleItem(ctx, cs.Endpoint, integralNumbers(project(raw)))
	}
}

// shortcut: copy of registry.integralFloatsToInts (unexported); drop when YAML number rendering is fixed in core.
func integralNumbers(v any) any {
	switch t := v.(type) {
	case map[string]any:
		out := make(map[string]any, len(t))
		for k, e := range t {
			out[k] = integralNumbers(e)
		}
		return out
	case []any:
		out := make([]any, len(t))
		for i, e := range t {
			out[i] = integralNumbers(e)
		}
		return out
	case float64:
		if t == math.Trunc(t) && math.Abs(t) < 1<<53 {
			return int64(t)
		}
	}
	return v
}

func deepCopy(v any) any {
	switch t := v.(type) {
	case map[string]any:
		out := make(map[string]any, len(t))
		for k, e := range t {
			out[k] = deepCopy(e)
		}
		return out
	case []any:
		out := make([]any, len(t))
		for i, e := range t {
			out[i] = deepCopy(e)
		}
		return out
	default:
		return v
	}
}

func pick(m map[string]any, keys ...string) map[string]any {
	out := make(map[string]any, len(keys))
	for _, k := range keys {
		if v, ok := m[k]; ok {
			out[k] = deepCopy(v)
		}
	}
	return out
}

func setPrincipalName(out, m map[string]any, key string) {
	if p, ok := m[key].(map[string]any); ok {
		if name, ok := p["name"]; ok {
			out[key] = name
		}
	}
}

func pickMap(v any, keys ...string) map[string]any {
	out := map[string]any{}
	for name, s := range mapOf(v) {
		if sm, ok := s.(map[string]any); ok {
			out[name] = pick(sm, keys...)
		}
	}
	return out
}

func mapItems(v any, f func(map[string]any) map[string]any) []any {
	list, _ := v.([]any)
	out := make([]any, 0, len(list))
	for _, e := range list {
		if m, ok := e.(map[string]any); ok {
			out = append(out, f(m))
		}
	}
	return out
}

func projectReviewRow(v any) any {
	m, ok := v.(map[string]any)
	if !ok {
		return nil
	}
	out := pick(m, "number", "title", "repo_path", "source_sha", "risk", "status", "grade", "issues", "latest_run_id", "created", "updated")
	if a, ok := m["author"].(map[string]any); ok {
		out["author"] = pick(a, "display_name")
	}
	return out
}

func projectReviewStatus(v any) any {
	m, ok := v.(map[string]any)
	if !ok {
		return nil
	}
	out := pick(m, "pr_number", "status")
	if run, ok := m["run"]; ok {
		out["run"] = projectRun(run)
	}
	return out
}

func projectRun(v any) any {
	m, ok := v.(map[string]any)
	if !ok {
		return nil
	}
	out := pick(m, "id", "status", "head_sha", "base_sha", "merge_base_sha", "diff_type",
		"lines_changed", "languages", "error_message", "started", "finished", "created", "updated")
	if stats, ok := m["stats"].(map[string]any); ok {
		out["stats"] = pickMap(stats, "status", "total")
	}
	return out
}

func projectFinding(v any) any {
	m, ok := v.(map[string]any)
	if !ok {
		return nil
	}
	out := pick(m, "key", "run_id", "status", "severity", "category", "source", "issue_code", "language", "path", "line_start", "line_end",
		"column_start", "column_end", "title", "message", "summary", "text", "code_snippet", "fix", "is_duplicate", "created")
	if md, ok := m["metadata"].(map[string]any); ok {
		if loi, ok := md["locations_of_interest"]; ok && loi != nil {
			out["locations_of_interest"] = deepCopy(loi)
		}
	}
	if d, ok := m["dismissal"].(map[string]any); ok {
		dm := pick(d, "reason", "note", "dismissed")
		setPrincipalName(dm, d, "dismissed_by")
		out["dismissal"] = dm
	}
	return out
}

func projectRepository(v any) any {
	m, ok := v.(map[string]any)
	if !ok {
		return nil
	}
	return pick(m, "repo_path", "provider", "connector_ref", "provider_repo", "created", "updated")
}

func projectSetting(v any) any {
	m, ok := v.(map[string]any)
	if !ok {
		return nil
	}
	out := pick(m, "space_path", "repo_identifier", "provider", "llm_connector_ref", "review_triggers", "dismissable",
		"review_triggers_scope", "dismissable_scope", "llm_connector_ref_scope", "updated")
	setPrincipalName(out, m, "updated_by")
	out["paths"] = mapItems(m["paths"], func(p map[string]any) map[string]any {
		return pick(p, "pattern", "type", "source", "scope")
	})
	if servers, ok := m["mcp_servers"]; ok {
		out["mcp_servers"] = pickMap(servers, "connector_path", "tools", "scope")
	}
	return out
}

func projectGate(v any) any {
	m, ok := v.(map[string]any)
	if !ok {
		return nil
	}
	return map[string]any{"categories": mapItems(m["categories"], func(c map[string]any) map[string]any {
		return pick(c, "category", "reported", "fail_at", "org_reported", "org_fail_at", "set_by")
	})}
}

func projectRule(v any) any {
	m, ok := v.(map[string]any)
	if !ok {
		return nil
	}
	out := pick(m, "id", "space_path", "provider", "overrides_id", "title", "description", "enabled", "overridable", "paths",
		"source", "status", "created", "updated", "inherited")
	setPrincipalName(out, m, "created_by")
	setPrincipalName(out, m, "updated_by")
	if o, ok := m["overridden_by"]; ok {
		out["overridden_by"] = projectRule(o)
	}
	return out
}

func projectConvention(v any) any {
	m, ok := v.(map[string]any)
	if !ok {
		return nil
	}
	out := pick(m, "id", "space_path", "provider", "title", "body", "enabled", "languages", "repos", "paths",
		"source", "status", "created", "updated", "inherited")
	setPrincipalName(out, m, "created_by")
	setPrincipalName(out, m, "updated_by")
	return out
}
