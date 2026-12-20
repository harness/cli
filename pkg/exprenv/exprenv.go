// Copyright © 2026 Harness Inc.
// SPDX-License-Identifier: Apache-2.0

// Package exprenv builds and evaluates expr-lang environments for spec expressions.
package exprenv

import (
	"encoding/json"
	"fmt"
	"maps"
	"net/url"
	"strings"

	"github.com/expr-lang/expr"

	"github.com/harness/cli/v3/pkg/auth"
	"github.com/harness/cli/v3/pkg/cmdctx"
	"github.com/harness/cli/v3/pkg/exprenv/exprfuncs"
	"github.com/harness/cli/v3/pkg/hbase"
	"github.com/harness/cli/v3/pkg/spec"
	"github.com/harness/cli/v3/pkg/strutil"
)

func isMachineFormat(flags map[string]any) bool {
	f, _ := flags["format"].(string)
	switch f {
	case "json", "jsonl", "csv", "tsv", "markdown", "ui":
		return true
	}
	return false
}

// WithIt returns a shallow copy of env with "it" set to val.
func WithIt(env map[string]any, val any) map[string]any {
	out := make(map[string]any, len(env)+1)
	maps.Copy(out, env)
	out["it"] = val
	return out
}

// BaseFuncs returns the ctx-independent functions injected into every expr-lang
// environment. ptyEnabled gates the PTY-sensitive rendering functions
// (pipelineSparkline, statusIcon, prLabelColor).
func BaseFuncs(ptyEnabled bool) map[string]any {
	return map[string]any{
		"lastPart":              exprfuncs.LastPart,
		"coalesce":              exprfuncs.Coalesce,
		"isBlank":               exprfuncs.IsBlank,
		"formatTags":            exprfuncs.FormatTags,
		"formatTagDisplay":      exprfuncs.FormatTagDisplay,
		"formatMetadata":        exprfuncs.FormatMetadata,
		"pipelineSparkline":     exprfuncs.NewPipelineSparkline(ptyEnabled),
		"statusIcon":            exprfuncs.NewStatusIcon(ptyEnabled),
		"prLabelColor":          exprfuncs.NewPrLabelColor(ptyEnabled),
		"spaceAfter":            exprfuncs.SpaceAfter,
		"duration":              exprfuncs.Duration,
		"harScopeUrl":           exprfuncs.HarScopeUrl,
		"scopePath":             exprfuncs.HarScopeUrl,
		"epochMs":               exprfuncs.EpochMs,
		"parseDateMs":           exprfuncs.ParseDateMs,
		"jsonArray":             exprfuncs.JsonArray,
		"jsonArrayPretty":       exprfuncs.JsonArrayPretty,
		"formatRoleAssignments": exprfuncs.FormatRoleAssignments,
		"formatRoleIds":         exprfuncs.FormatRoleIds,
		"truncate":              exprfuncs.Truncate,
		"substr":                exprfuncs.Substr,
		"formatOrder":           exprfuncs.FormatOrder,
		"env":                   exprfuncs.Env,
		"yamlParse":             exprfuncs.YamlParse,
		"omitNil":               exprfuncs.OmitNil,
		"b64decode":             exprfuncs.Base64Decode,
		"idjoin":                newIdJoin(nil),
		"pathEscape":            url.PathEscape,
		"multiparam":            multiParam,
	}
}

// multiParam encodes list as a query_params value that is sent as repeated keys. It takes any
// because multi-value flags arrive as []string, not []any. Nil items are skipped.
func multiParam(list any) string {
	var values []string
	switch l := list.(type) {
	case []string:
		values = l
	case []any:
		for _, v := range l {
			if v != nil {
				values = append(values, strutil.Stringify(v))
			}
		}
	}
	b, _ := json.Marshal(append([]string{}, values...))
	return hbase.MultiParamPrefix + string(b)
}

// newIdJoin returns the expr idjoin(parts...) helper, checking the plain-form
// round trip against formats (see spec.IdJoin).
func newIdJoin(formats []spec.IdFormat) func(parts ...any) string {
	return func(parts ...any) string {
		values := make([]string, len(parts))
		for i, p := range parts {
			if p != nil {
				values[i] = strutil.Stringify(p)
			}
		}
		return spec.IdJoin(formats, values...)
	}
}

// Make builds the expr-lang environment from ctx.
// Flags are exposed as a flat map under "flags".
func Make(ctx *cmdctx.Ctx) map[string]any {
	var a *auth.ResolvedAuth
	if ctx.Auth != nil {
		a = ctx.ScopedAuth()
	}

	parts := []string{}
	if a != nil {
		for _, p := range []string{a.AccountID, a.OrgID, a.ProjectID} {
			if p != "" {
				parts = append(parts, p)
			}
		}
	}

	idParts := strings.Split(ctx.Id, "/")
	parentIdParts := strings.Split(ctx.ParentId, "/")
	ids := ctx.Ids
	if ids != nil {
		if ctx.Id != "" {
			idParts = ctx.IdParts
		} else if ctx.ParentId != "" {
			parentIdParts = ctx.IdParts
		}
	} else {
		ids = map[string]string{}
	}

	idList := ctx.IdList
	if idList == nil {
		idList = []string{}
	}

	flags := ctx.FlagValues
	if flags == nil {
		flags = map[string]any{}
	}
	providedFlags := maps.Clone(ctx.ProvidedFlags)
	if providedFlags == nil {
		providedFlags = map[string]bool{}
	}

	env := map[string]any{
		"ctx": map[string]any{
			"id":            ctx.Id,
			"parentId":      ctx.ParentId,
			"idParts":       idParts,
			"parentIdParts": parentIdParts,
			"ids":           ids,
			"idList":        idList,
			"level":         ctx.Level,
			"args":          ctx.Args,
			"setArgs":       ctx.SetArgs,
			"delArgs":       ctx.DelArgs,
		},
		"auth": func() map[string]any {
			if a == nil {
				return map[string]any{"account": "", "org": "", "project": "", "scope": "", "ui_url": ""}
			}
			uiURL := a.UIUrl
			if uiURL == "" {
				uiURL = a.APIUrl
			}
			return map[string]any{
				"account": a.AccountID,
				"org":     a.OrgID,
				"project": a.ProjectID,
				"scope":   strings.Join(parts, "/"),
				"ui_url":  uiURL,
			}
		}(),
		"flags":         flags,
		"providedFlags": providedFlags,
	}
	maps.Copy(env, BaseFuncs(ctx.IsPty && !isMachineFormat(flags)))
	env["flagIfProvided"] = func(name string) any {
		if !providedFlags[name] {
			return nil
		}
		return flags[name]
	}
	if ctx.Resolver != nil {
		noun := ctx.Noun
		if ctx.FieldsNoun != "" {
			noun = ctx.FieldsNoun
		}
		injectUrlFn(env, ctx, ctx.Resolver.GetNoun(noun))
		if getCs := ctx.Resolver.GetSpec("get", noun); getCs != nil && len(getCs.IdFormats) > 0 {
			env["idjoin"] = newIdJoin(getCs.IdFormatList())
		}
	}
	return env
}

// EvalItemsExpr evaluates s as an expr-lang expression expected to return a []any.
func EvalItemsExpr(env map[string]any, s string) ([]any, error) {
	program, err := expr.Compile(s, expr.Env(env), expr.AsAny())
	if err != nil {
		return nil, err
	}
	out, err := expr.Run(program, env)
	if err != nil {
		return nil, err
	}
	if out == nil {
		return []any{}, nil
	}
	items, ok := out.([]any)
	if !ok {
		return nil, fmt.Errorf("expression returned %T, want []any", out)
	}
	return items, nil
}

// EvalExprAnyErr evaluates s as an expr-lang expression and returns the raw result.
// A nil result returns (nil, nil); a compile or runtime failure returns the error.
func EvalExprAnyErr(env map[string]any, s string) (any, error) {
	program, err := expr.Compile(s, expr.Env(env), expr.AsAny())
	if err != nil {
		return nil, err
	}
	return expr.Run(program, env)
}

// EvalExprAny evaluates s as an expr-lang expression and returns the raw result.
// The bool is false when the expression fails or the result is nil.
func EvalExprAny(env map[string]any, s string) (any, bool) {
	out, err := EvalExprAnyErr(env, s)
	if err != nil || out == nil {
		return nil, false
	}
	return out, true
}

// EvalExpr evaluates s as an expr-lang expression, returning the result as a string.
// Returns "" when the expression fails or produces a nil/empty result.
func EvalExpr(env map[string]any, s string) string {
	out, ok := EvalExprAny(env, s)
	if !ok {
		return ""
	}
	s2 := strutil.Stringify(out)
	if s2 == "<nil>" || s2 == "map[]" {
		return ""
	}
	return s2
}

// EvalHeaders evaluates pipeline_auth's header expressions in a restricted env
// containing only `token` and `b64decode` — never the shared ctx/auth/flags/it env used by
// request_headers, so other spec expressions can't read the pipeline token.
func EvalHeaders(headers map[string]string, token string) map[string]string {
	if len(headers) == 0 {
		return nil
	}
	env := map[string]any{"token": token, "b64decode": exprfuncs.Base64Decode}
	out := make(map[string]string, len(headers))
	for k, v := range headers {
		out[k] = EvalExpr(env, v)
	}
	return out
}

// ResolvePath evaluates all {{expr}} segments in a path template using the given
// expr environment, replacing each with its string result.
func ResolvePath(env map[string]any, path string) (string, error) {
	var result strings.Builder
	for {
		start := strings.Index(path, "{{")
		if start == -1 {
			result.WriteString(path)
			break
		}
		end := strings.Index(path[start+2:], "}}")
		if end == -1 {
			return "", fmt.Errorf("unclosed '{{' in path %q", path)
		}
		end += start + 2
		result.WriteString(path[:start])
		exprStr := strings.TrimSpace(path[start+2 : end])
		val := EvalExpr(env, exprStr)
		result.WriteString(val)
		path = path[end+2:]
	}
	return result.String(), nil
}

// InjectUrlFn adds url(it) and url_link(it[, label]) functions to env.
//
// url(it) resolves the noun's url_path as a {{expr}} template with "it" bound to the argument,
// prepending the auth base URL. Returns "" when url_path is empty.
//
// url_link(it[, label]) returns an OSC 8 hyperlink when stdout is a PTY, or the raw
// URL otherwise. label defaults to "link" when omitted.
func injectUrlFn(env map[string]any, ctx *cmdctx.Ctx, noun *spec.NounDef) {
	var template string
	if noun != nil {
		template = noun.UrlPath
	}
	isPty := ctx.IsPty

	// Build a level-trimmed copy of the auth map so harScopeUrl produces the
	// correct UI path segment for the scope at which the item was queried.
	urlEnv := env
	if authMap, ok := env["auth"].(map[string]any); ok {
		trimmed := maps.Clone(authMap)
		switch ctx.Level {
		case "account":
			trimmed["org"] = ""
			trimmed["project"] = ""
			trimmed["scope"] = authMap["account"]
		case "org":
			trimmed["project"] = ""
			if acct, _ := authMap["account"].(string); acct != "" {
				if org, _ := authMap["org"].(string); org != "" {
					trimmed["scope"] = acct + "/" + org
				}
			}
		}
		urlEnv = maps.Clone(env)
		urlEnv["auth"] = trimmed
	}

	urlFn := func(it any) string {
		if template == "" || ctx.Auth == nil {
			return ""
		}
		result, _ := ResolvePath(WithIt(urlEnv, it), template)
		uiBase := ctx.Auth.UIUrl
		if uiBase == "" {
			uiBase = ctx.Auth.APIUrl
		}
		return strings.TrimRight(uiBase, "/") + result
	}
	env["url"] = urlFn

	env["url_link"] = func(it any, args ...string) string {
		u := urlFn(it)
		if u == "" {
			return ""
		}
		label := "link"
		if len(args) > 0 && args[0] != "" {
			label = args[0]
		}
		if !isPty {
			return u
		}
		// OSC 8 hyperlink: \x1b]8;;<url>\x1b\\<label>\x1b]8;;\x1b\\
		return fmt.Sprintf("\x1b]8;;%s\x1b\\%s\x1b]8;;\x1b\\", u, label)
	}
}
