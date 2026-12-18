// Copyright © 2026 Harness Inc.
// SPDX-License-Identifier: Apache-2.0

package aicr

import (
	"errors"
	"fmt"
	"os"
	"reflect"
	"slices"
	"strconv"
	"strings"

	"github.com/harness/cli/v3/pkg/client"
	"github.com/harness/cli/v3/pkg/cmdctx"
	"github.com/harness/cli/v3/pkg/registry"
	"github.com/harness/cli/v3/pkg/spec"
)

const (
	updateAICRSettingWorkflowID    = "update_aicr_setting"
	updateAICRGateWorkflowID       = "update_aicr_gate"
	createAICRRuleWorkflowID       = "create_aicr_rule"
	updateAICRRuleWorkflowID       = "update_aicr_rule"
	overrideAICRRuleWorkflowID     = "override_aicr_rule"
	createAICRConventionWorkflowID = "create_aicr_convention"
	updateAICRConventionWorkflowID = "update_aicr_convention"

	aicrConfigPath = "/gateway/aicr/api/v1/config/"
	aicrGatesPath  = "/gateway/aicr/api/v1/gates"
)

var (
	aicrGateCategories = []string{"security", "reliability", "complexity", "hygiene"}
	aicrGateFailAt     = []string{"never", "critical", "major_and_above", "any"}
	aicrPathTypes      = []string{"excluded", "tests"}
)

func registerAICRPolicyWrites(reg registry.ModuleRegistrar) {
	reg.RegisterWorkflow(updateAICRSettingWorkflowID, updateAICRSettingWorkflow)
	reg.RegisterWorkflow(updateAICRGateWorkflowID, updateAICRGateWorkflow)
	reg.RegisterWorkflow(createAICRRuleWorkflowID, createPolicyWorkflow(aicrRules))
	reg.RegisterWorkflow(updateAICRRuleWorkflowID, updatePolicyWorkflow(aicrRules))
	reg.RegisterWorkflow(overrideAICRRuleWorkflowID, overrideAICRRuleWorkflow)
	reg.RegisterWorkflow(createAICRConventionWorkflowID, createPolicyWorkflow(aicrConventions))
	reg.RegisterWorkflow(updateAICRConventionWorkflowID, updatePolicyWorkflow(aicrConventions))
}

func Scope(ctx *cmdctx.Ctx) string {
	a := ctx.ScopedAuth()
	var parts []string
	for _, p := range []string{a.AccountID, a.OrgID, a.ProjectID} {
		if p != "" {
			parts = append(parts, p)
		}
	}
	return strings.Join(parts, "/")
}

// finishWrite is the one way write commands print: a previewed request is a silent
// success, anything else renders the projected result through the command's spec.
func finishWrite(ctx *cmdctx.Ctx, verb, noun string, result any, project func(any) any, err error) error {
	if errors.Is(err, client.ErrRequestPreviewed) {
		return nil
	}
	if err != nil {
		return err
	}
	if project != nil {
		result = project(result)
	}
	ep := &spec.EndpointSpec{ItemExpr: "it", NoFields: true}
	if cs := ctx.Resolver.GetSpec(verb, noun); cs != nil && cs.Endpoint != nil {
		ep = cs.Endpoint
	}
	return registry.RenderSingleItem(ctx, ep, integralNumbers(result))
}

func parseBoolFlag(name, v string) (bool, error) {
	switch v {
	case "true":
		return true, nil
	case "false":
		return false, nil
	}
	return false, fmt.Errorf("invalid --%s %q: expected true or false", name, v)
}

type settingsChange struct {
	triggers    map[string]any
	dismissable *any
	connector   *string
	setServers  map[string]string
	serverTools map[string][]string
	rmServers   []string
	addPaths    []aicrPath
	rmPaths     []aicrPath
}

type aicrPath struct{ Type, Pattern string }

func (p aicrPath) key() string { return p.Type + ":" + p.Pattern }

func parseTriState(name, v string) (any, error) {
	if v == "inherit" {
		return nil, nil
	}
	b, err := parseBoolFlag(name, v)
	if err != nil {
		return nil, fmt.Errorf("invalid --%s %q: expected true, false or inherit", name, v)
	}
	return b, nil
}

func parseAICRPath(flag, v string) (aicrPath, error) {
	typ, pattern, ok := strings.Cut(v, ":")
	if !ok || !slices.Contains(aicrPathTypes, typ) {
		return aicrPath{}, fmt.Errorf("invalid --%s %q: expected <type>:<glob> with type %s", flag, v, strings.Join(aicrPathTypes, " or "))
	}
	if pattern == "" || len(pattern) > 512 || strings.HasPrefix(pattern, "/") || strings.Contains(pattern, `\`) || slices.Contains(strings.Split(pattern, "/"), "..") {
		return aicrPath{}, fmt.Errorf("invalid --%s %q: the glob must be non-empty, at most 512 characters, relative, and free of \\ and .. segments", flag, v)
	}
	return aicrPath{Type: typ, Pattern: pattern}, nil
}

func splitNameValue(flag, v string) (string, string, error) {
	name, val, ok := strings.Cut(v, "=")
	if !ok || strings.TrimSpace(name) == "" {
		return "", "", fmt.Errorf("invalid --%s %q: expected <name>=<value>", flag, v)
	}
	return name, val, nil
}

func parseSettingsChange(ctx *cmdctx.Ctx) (settingsChange, error) {
	ch := settingsChange{triggers: map[string]any{}}
	fv := ctx.FlagValues
	for flag, key := range map[string]string{"on-pr-open": "on_pr_open", "on-push": "on_push", "drafts": "drafts"} {
		if !ctx.ProvidedFlags[flag] {
			continue
		}
		v, err := parseTriState(flag, cmdctx.GetString(fv, flag))
		if err != nil {
			return ch, err
		}
		ch.triggers[key] = v
	}
	if ctx.ProvidedFlags["dismissable"] {
		v, err := parseTriState("dismissable", cmdctx.GetString(fv, "dismissable"))
		if err != nil {
			return ch, err
		}
		ch.dismissable = &v
	}
	if ctx.ProvidedFlags["connector"] {
		c := cmdctx.GetString(fv, "connector")
		if c == "" {
			return ch, errors.New("--connector needs a connector reference or inherit")
		}
		if c == "inherit" {
			c = ""
		}
		ch.connector = &c
	}
	for _, raw := range cmdctx.GetStringSlice(fv, "set-mcp-server") {
		name, path, err := splitNameValue("set-mcp-server", raw)
		if err != nil {
			return ch, err
		}
		if path == "" {
			return ch, fmt.Errorf("invalid --set-mcp-server %q: connector path is empty", raw)
		}
		if ch.setServers == nil {
			ch.setServers = map[string]string{}
		}
		ch.setServers[name] = path
	}
	for _, raw := range cmdctx.GetStringSlice(fv, "mcp-tools") {
		name, list, err := splitNameValue("mcp-tools", raw)
		if err != nil {
			return ch, err
		}
		tools := []string{}
		for _, t := range strings.Split(list, ",") {
			if t = strings.TrimSpace(t); t != "" {
				tools = append(tools, t)
			}
		}
		if ch.serverTools == nil {
			ch.serverTools = map[string][]string{}
		}
		ch.serverTools[name] = tools
	}
	ch.rmServers = cmdctx.GetStringSlice(fv, "remove-mcp-server")
	for _, name := range ch.rmServers {
		if _, both := ch.setServers[name]; both {
			return ch, fmt.Errorf("MCP server %q is both set and removed", name)
		}
	}
	for _, raw := range cmdctx.GetStringSlice(fv, "add-path") {
		p, err := parseAICRPath("add-path", raw)
		if err != nil {
			return ch, err
		}
		ch.addPaths = append(ch.addPaths, p)
	}
	for _, raw := range cmdctx.GetStringSlice(fv, "remove-path") {
		p, err := parseAICRPath("remove-path", raw)
		if err != nil {
			return ch, err
		}
		if slices.ContainsFunc(ch.addPaths, func(a aicrPath) bool { return a == p }) {
			return ch, fmt.Errorf("path %s is both added and removed", p.key())
		}
		ch.rmPaths = append(ch.rmPaths, p)
	}
	return ch, nil
}

func (ch settingsChange) empty() bool {
	return len(ch.triggers) == 0 && ch.dismissable == nil && ch.connector == nil && len(ch.setServers) == 0 &&
		len(ch.serverTools) == 0 && len(ch.rmServers) == 0 && len(ch.addPaths) == 0 && len(ch.rmPaths) == 0
}

func (ch settingsChange) spaceOnly() []string {
	var out []string
	if ch.connector != nil {
		out = append(out, "--connector")
	}
	if len(ch.setServers) > 0 {
		out = append(out, "--set-mcp-server")
	}
	if len(ch.serverTools) > 0 {
		out = append(out, "--mcp-tools")
	}
	if len(ch.rmServers) > 0 {
		out = append(out, "--remove-mcp-server")
	}
	return out
}

// settingsBodyFromRow rebuilds the PUT body from an allowlist, so read-only and unknown
// keys of the stored row never reach the request or its preview.
func settingsBodyFromRow(row map[string]any, repo bool) map[string]any {
	rt := mapOf(row["review_triggers"])
	body := map[string]any{
		"review_triggers": map[string]any{"on_pr_open": rt["on_pr_open"], "on_push": rt["on_push"], "drafts": rt["drafts"]},
		"dismissable":     row["dismissable"],
		"paths": mapItems(row["paths"], func(p map[string]any) map[string]any {
			return pick(p, "pattern", "type", "source")
		}),
	}
	if !repo {
		connector, _ := row["llm_connector_ref"].(string)
		body["llm_connector_ref"] = connector
		body["mcp_servers"] = pickMap(row["mcp_servers"], "connector_path", "tools")
	}
	return body
}

type pathNotOwnedError struct{ path aicrPath }

func (e pathNotOwnedError) Error() string { return "path not stored on this scope: " + e.path.key() }

func indexOfPath(paths []any, p aicrPath) int {
	return slices.IndexFunc(paths, func(e any) bool {
		m := mapOf(e)
		return m["type"] == p.Type && m["pattern"] == p.Pattern
	})
}

func (ch settingsChange) apply(body map[string]any) error {
	rt := mapOf(body["review_triggers"])
	for k, v := range ch.triggers {
		rt[k] = v
	}
	if ch.dismissable != nil {
		body["dismissable"] = *ch.dismissable
	}
	if ch.connector != nil {
		body["llm_connector_ref"] = *ch.connector
	}

	paths, _ := body["paths"].([]any)
	for _, p := range ch.rmPaths {
		i := indexOfPath(paths, p)
		if i < 0 {
			return pathNotOwnedError{p}
		}
		paths = slices.Delete(paths, i, i+1)
	}
	for _, p := range ch.addPaths {
		if indexOfPath(paths, p) < 0 {
			paths = append(paths, map[string]any{"pattern": p.Pattern, "type": p.Type, "source": "user"})
		}
	}
	body["paths"] = paths

	if len(ch.setServers)+len(ch.serverTools)+len(ch.rmServers) == 0 {
		return nil
	}
	servers := mapOf(body["mcp_servers"])
	for _, name := range ch.rmServers {
		if _, ok := servers[name]; !ok {
			return fmt.Errorf("MCP server %q is not configured on this scope", name)
		}
		delete(servers, name)
	}
	for name, path := range ch.setServers {
		s, _ := servers[name].(map[string]any)
		if s == nil {
			s = map[string]any{}
		}
		s["connector_path"] = path
		servers[name] = s
	}
	for name, tools := range ch.serverTools {
		s, ok := servers[name].(map[string]any)
		if !ok {
			return fmt.Errorf("--mcp-tools: MCP server %q is not configured; add it with --set-mcp-server", name)
		}
		if len(tools) == 0 {
			delete(s, "tools")
			continue
		}
		list := make([]any, len(tools))
		for i, t := range tools {
			list[i] = t
		}
		s["tools"] = list
	}
	return nil
}

func settingsRoute(rp *repoPath, scope string) (string, map[string]string) {
	if rp == nil {
		return "space", map[string]string{"space_path": scope}
	}
	return "repo", map[string]string{"space_path": rp.SpacePath, "repo_identifier": rp.Leaf}
}

func settingsOwnRow(ctx *cmdctx.Ctx, rp *repoPath, scope string) (map[string]any, error) {
	if rp != nil {
		return repoConfigRow(ctx, *rp)
	}
	route, qp := settingsRoute(nil, scope)
	raw, _, err := client.New(ctx).Get(aicrConfigPath+route, qp)
	if isNotFound(err) {
		return map[string]any{}, nil
	}
	return mapOf(raw), err
}

func inheritedPath(ctx *cmdctx.Ctx, rp *repoPath, scope string, p aicrPath) bool {
	route, qp := settingsRoute(rp, scope)
	qp["recursive"] = "true"
	raw, _, err := client.New(ctx).Get(aicrConfigPath+route, qp)
	paths, _ := mapOf(raw)["paths"].([]any)
	return err == nil && indexOfPath(paths, p) >= 0
}

func updateAICRSetting(ctx *cmdctx.Ctx) (any, error) {
	ch, err := parseSettingsChange(ctx)
	if err != nil {
		return nil, err
	}
	var rp *repoPath
	scope := Scope(ctx)
	if repo := cmdctx.GetString(ctx.FlagValues, "repo"); repo != "" {
		parsed, err := splitRepoPath(repo)
		if err != nil {
			return nil, err
		}
		rp = &parsed
		if bad := ch.spaceOnly(); len(bad) > 0 {
			return nil, fmt.Errorf("%s apply to a space, not a repository; remove --repo or the flag", strings.Join(bad, ", "))
		}
	}
	if ch.empty() {
		return nil, errors.New("nothing to change: pass at least one of --on-pr-open, --on-push, --drafts, --dismissable, --connector, --add-path, --remove-path or an MCP server flag")
	}

	row, err := settingsOwnRow(ctx, rp, scope)
	if err != nil {
		return nil, err
	}
	body := settingsBodyFromRow(row, rp != nil)
	before := deepCopy(body)
	var notOwned pathNotOwnedError
	if err := ch.apply(body); errors.As(err, &notOwned) {
		if inheritedPath(ctx, rp, scope, notOwned.path) {
			return nil, fmt.Errorf("path %s is inherited from a parent scope; remove it there", notOwned.path.key())
		}
		return nil, fmt.Errorf("path %s is not set on this scope", notOwned.path.key())
	} else if err != nil {
		return nil, err
	}
	if reflect.DeepEqual(before, body) {
		return nil, errors.New("no change: the requested values already match the stored settings")
	}

	route, qp := settingsRoute(rp, scope)
	result, _, err := client.New(ctx).Put(aicrConfigPath+route, qp, body)
	return result, err
}

func updateAICRSettingWorkflow(ctx *cmdctx.Ctx) error {
	result, err := updateAICRSetting(ctx)
	if err == nil {
		if effective, rerr := getEffectiveAICRSetting(ctx); rerr != nil {
			fmt.Fprintf(os.Stderr, "warning: settings updated, but re-reading the effective settings failed: %v\n", userError(rerr))
		} else {
			result = effective
		}
	}
	return finishWrite(ctx, "update", "aicr_setting", result, projectSetting, err)
}

// The PUT response is the scope's own row, so the effective setting is read again.
func getEffectiveAICRSetting(ctx *cmdctx.Ctx) (any, error) {
	cs := ctx.Resolver.GetSpec("get", "aicr_setting")
	if cs == nil || cs.Endpoint == nil {
		return nil, errors.New("get aicr_setting command spec not found")
	}
	return registry.CallEndpoint(ctx, cs.Endpoint)
}

func aicrGateRequest(ctx *cmdctx.Ctx) (map[string]string, map[string]any, error) {
	fv := ctx.FlagValues
	category := cmdctx.GetString(fv, "category")
	if !slices.Contains(aicrGateCategories, category) {
		return nil, nil, fmt.Errorf("invalid --category %q: expected %s", category, strings.Join(aicrGateCategories, ", "))
	}
	if !ctx.ProvidedFlags["reported"] {
		return nil, nil, errors.New("--reported is required: pass true or false")
	}
	reported, err := parseBoolFlag("reported", cmdctx.GetString(fv, "reported"))
	if err != nil {
		return nil, nil, err
	}
	failAt := cmdctx.GetString(fv, "fail-at")
	if !slices.Contains(aicrGateFailAt, failAt) {
		return nil, nil, fmt.Errorf("invalid --fail-at %q: expected %s", failAt, strings.Join(aicrGateFailAt, ", "))
	}
	body := map[string]any{"categories": []any{map[string]any{"category": category, "reported": reported, "fail_at": failAt}}}

	repo := cmdctx.GetString(fv, "repo")
	if repo == "" {
		return map[string]string{"space_path": Scope(ctx)}, body, nil
	}
	id, err := repoConfigIDFor(ctx, repo)
	if err != nil {
		return nil, nil, err
	}
	return map[string]string{"repo_config_id": strconv.FormatInt(id, 10), "repo_path": repo}, body, nil
}

func updateAICRGateWorkflow(ctx *cmdctx.Ctx) error {
	qp, body, err := aicrGateRequest(ctx)
	if err != nil {
		return err
	}
	result, _, err := client.New(ctx).Put(aicrGatesPath, qp, body)
	return finishWrite(ctx, "update", "aicr_gate", result, projectGate, err)
}

type policyKind struct {
	noun       string
	collection string
	label      string
	project    func(any) any
}

var (
	aicrRules       = policyKind{"aicr_rule", "rules", "rule", projectRule}
	aicrConventions = policyKind{"aicr_convention", "conventions", "convention", projectConvention}
)

func lastMutation(ctx *cmdctx.Ctx, field string) (cmdctx.FieldMutation, bool) {
	var found cmdctx.FieldMutation
	ok := false
	for _, m := range ctx.MutationFlags {
		if id, _, _ := strings.Cut(m.Key, "."); id == field {
			found, ok = m, true
		}
	}
	if !ok {
		if v, has := ctx.SetArgs[field]; has {
			return cmdctx.FieldMutation{Kind: cmdctx.MutationSet, Key: field, Value: v, HasValue: true}, true
		}
	}
	return found, ok
}

func checkPolicyStatusMutation(ctx *cmdctx.Ctx) error {
	m, ok := lastMutation(ctx, "status")
	if !ok {
		return nil
	}
	if m.Kind != cmdctx.MutationSet || (m.Value != "active" && m.Value != "archived") {
		return errors.New("status can only be set to active or archived: --set status=archived|active")
	}
	return nil
}

func checkPolicyCreate(ctx *cmdctx.Ctx) error {
	if _, ok := lastMutation(ctx, "status"); ok {
		return errors.New(`field "status" cannot be set on create (update-only field); new items are active`)
	}
	if m, ok := lastMutation(ctx, "title"); !ok || m.Kind != cmdctx.MutationSet || strings.TrimSpace(m.Value) == "" {
		return errors.New("a title is required: --set title=<text>")
	}
	return nil
}

func policyEndpoint(ctx *cmdctx.Ctx, verb string, kind policyKind) (*spec.EndpointSpec, error) {
	cs := ctx.Resolver.GetSpec(verb, kind.noun)
	if cs == nil || cs.Endpoint == nil {
		return nil, fmt.Errorf("%s %s command spec not found", verb, kind.noun)
	}
	return cs.Endpoint, nil
}

func createPolicyWorkflow(kind policyKind) registry.WorkflowFn {
	return func(ctx *cmdctx.Ctx) error {
		ep, err := policyEndpoint(ctx, "create", kind)
		if err != nil {
			return err
		}
		if cmdctx.GetBool(ctx.FlagValues, "list-fields") {
			_, err := registry.RunEndpoint(ctx, ep)
			return err
		}
		if err := checkPolicyCreate(ctx); err != nil {
			return err
		}
		ctx.FlagValues["repo_config_id"] = ""
		if repo := cmdctx.GetString(ctx.FlagValues, "repo"); repo != "" {
			id, err := repoConfigIDFor(ctx, repo)
			if err != nil {
				return err
			}
			ctx.FlagValues["repo_config_id"] = strconv.FormatInt(id, 10)
		}
		result, err := registry.CallEndpoint(ctx, ep)
		return finishWrite(ctx, "create", kind.noun, result, kind.project, err)
	}
}

// The backend authorizes a rule or convention by its own scope, not the one named in the
// request, so rows of another scope must be rejected here.
func checkPolicyOwnership(kind policyKind, id string, row map[string]any, repo string, repoConfigID int64, scope string) error {
	rowRepoID, _ := row["repo_config_id"].(float64)
	if repo != "" {
		if int64(rowRepoID) != repoConfigID {
			return fmt.Errorf("%s %s does not belong to repository %s; it is inherited or belongs to another scope", kind.label, id, repo)
		}
		return nil
	}
	if rowRepoID > 0 {
		return fmt.Errorf("%s %s belongs to a repository; pass --repo <repo_path>", kind.label, id)
	}
	if sp, _ := row["space_path"].(string); sp != scope {
		return fmt.Errorf("%s %s does not belong to %s; it is inherited or belongs to another scope", kind.label, id, scope)
	}
	return nil
}

func validatePolicyID(kind policyKind, id string) error {
	if n, err := strconv.ParseUint(id, 10, 64); err != nil || n == 0 {
		return fmt.Errorf("invalid %s id %q: expected a positive number", kind.label, id)
	}
	return nil
}

func updatePolicyWorkflow(kind policyKind) registry.WorkflowFn {
	return func(ctx *cmdctx.Ctx) error {
		ep, err := policyEndpoint(ctx, "update", kind)
		if err != nil {
			return err
		}
		if cmdctx.GetBool(ctx.FlagValues, "list-fields") {
			_, err := registry.RunEndpoint(ctx, ep)
			return err
		}
		if err := validatePolicyID(kind, ctx.Id); err != nil {
			return err
		}
		if err := checkPolicyStatusMutation(ctx); err != nil {
			return err
		}
		repo := cmdctx.GetString(ctx.FlagValues, "repo")
		scope := Scope(ctx)
		qp := map[string]string{}
		var repoConfigID int64
		if repo != "" {
			if repoConfigID, err = repoConfigIDFor(ctx, repo); err != nil {
				return err
			}
			qp["repo_path"] = repo
		} else {
			qp["space_path"] = scope
		}
		raw, _, err := client.New(ctx).Get("/gateway/aicr/api/v1/"+kind.collection+"/"+ctx.Id, qp)
		if err != nil {
			return err
		}
		if err := checkPolicyOwnership(kind, ctx.Id, mapOf(raw), repo, repoConfigID, scope); err != nil {
			return err
		}
		// shortcut: get-then-patch does a second GET to reuse core's --set/--add/--del set mutator; merge if latency matters.
		result, err := registry.CallEndpoint(ctx, ep)
		return finishWrite(ctx, "update", kind.noun, result, kind.project, err)
	}
}

func overrideAICRRuleWorkflow(ctx *cmdctx.Ctx) error {
	if err := validatePolicyID(aicrRules, ctx.Id); err != nil {
		return err
	}
	if !ctx.ProvidedFlags["enabled"] {
		return errors.New("--enabled is required: pass true or false")
	}
	enabled, err := parseBoolFlag("enabled", cmdctx.GetString(ctx.FlagValues, "enabled"))
	if err != nil {
		return err
	}
	repo := cmdctx.GetString(ctx.FlagValues, "repo")
	id, err := repoConfigIDFor(ctx, repo)
	if err != nil {
		return err
	}
	qp := map[string]string{"repo_config_id": strconv.FormatInt(id, 10), "repo_path": repo}
	result, _, err := client.New(ctx).Put("/gateway/aicr/api/v1/rules/"+ctx.Id+"/override", qp, map[string]any{"enabled": enabled})
	return finishWrite(ctx, "update", "aicr_rule:override", result, projectRule, err)
}
