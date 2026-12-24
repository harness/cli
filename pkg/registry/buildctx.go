// Copyright © 2026 Harness Inc.
// SPDX-License-Identifier: Apache-2.0

package registry

import (
	"context"
	"fmt"
	"maps"
	"os"
	"slices"
	"strings"
	"time"

	"github.com/spf13/cobra"
	"github.com/spf13/pflag"
	"golang.org/x/term"

	"github.com/harness/cli/v3/pkg/auth"
	"github.com/harness/cli/v3/pkg/cmdctx"
	"github.com/harness/cli/v3/pkg/exprenv"
	"github.com/harness/cli/v3/pkg/hbase"
	"github.com/harness/cli/v3/pkg/spec"
)

// timeoutGracePeriod is the window given for in-flight work to finish after
// the timeout fires before the process is hard-killed with exit code 124.
const timeoutGracePeriod = time.Second

// completionTimeout is the default timeout for completion requests.
const completionTimeout = 5.0

// runTimeout sleeps for secs seconds, cancels the context with a timeout cause,
// then hard-exits with code 124 after timeoutGracePeriod. Intended to run in a goroutine.
func runTimeout(secs float64, cancel context.CancelCauseFunc) {
	time.Sleep(time.Duration(float64(time.Second) * secs))
	cancel(&cmdctx.TimeoutError{Secs: secs})
	time.Sleep(timeoutGracePeriod)
	hbase.Exit(hbase.TimeoutExitCode)
}

// parseScopePrefix inspects a raw id/parentId arg and returns the stripped value
// and the detected scope level. For list verbs, bare "account" / "org" are valid
// sentinels (returns "", level). For all other verbs a prefix is required to set
// a non-default level — bare "account"/"org" are treated as literal ids.
func parseScopePrefix(raw string, isList bool) (stripped string, level string) {
	if strings.HasPrefix(raw, "account.") {
		return strings.TrimPrefix(raw, "account."), "account"
	}
	if strings.HasPrefix(raw, "org.") {
		return strings.TrimPrefix(raw, "org."), "org"
	}
	if isList && raw == "account" {
		return "", "account"
	}
	if isList && raw == "org" {
		return "", "org"
	}
	return raw, "project"
}

// buildCompletionCtx constructs the Ctx needed for completion handlers.
// It resolves auth from the command's --profile/--org/--project flags.
// parentId is optional — pass "" when not applicable.
func (r *Registry) buildCompletionCtx(cmd *cobra.Command, verb, noun, parentId string) (*cmdctx.Ctx, error) {
	profileFlag, _ := cmd.Flags().GetString("profile")
	orgFlag, _ := cmd.Flags().GetString("org")
	projectFlag, _ := cmd.Flags().GetString("project")
	var pa *spec.PipelineAuthSpec
	if cs := r.GetSpec(verb, noun); cs != nil {
		pa = cs.PipelineAuth
	}
	resolved, err := resolveAuthForCommand(pa, profileFlag, orgFlag, projectFlag)
	if err != nil {
		return nil, err
	}
	ctx, cancel := context.WithCancelCause(context.Background())
	go runTimeout(completionTimeout, cancel)

	level := ""
	nd := r.GetNoun(noun)
	if nd != nil && nd.MultiLevel {
		if parentId != "" && !usesScopePart(nd, r.GetSpec(verb, noun)) {
			parentId, level = parseScopePrefix(parentId, true)
		}
		if levelFlag, _ := cmd.Flags().GetString("level"); levelFlag != "" {
			if level != "" && level != "project" && level != levelFlag {
				// prefix and --level disagree — return an error so callers can bail on completions
				return nil, fmt.Errorf("--level %q conflicts with %q prefix", levelFlag, level)
			}
			level = levelFlag
		}
	}

	cctx := &cmdctx.Ctx{
		Context:      ctx,
		CancelFn:     cancel,
		Verb:         verb,
		Noun:         noun,
		ParentId:     parentId,
		Level:        level,
		Auth:         resolved,
		Resolver:     r,
		IsCompletion: true,
	}
	// parentId may be a partial word being completed, so a format mismatch leaves Ids unset.
	if cs := r.GetSpec(verb, noun); cs != nil && len(cs.IdFormats) > 0 && parentId != "" {
		_ = applyIdFormats(cs, cctx, parentId)
	}
	return cctx, nil
}

func toPipelineAuthConfig(s *spec.PipelineAuthSpec) *auth.PipelineAuthConfig {
	if s == nil {
		return nil
	}
	return &auth.PipelineAuthConfig{
		TokenEnvVar:       s.TokenEnvVar,
		APIURLEnvVar:      s.APIURLEnvVar,
		RegistryURLEnvVar: s.RegistryURLEnvVar,
		Headers:           s.Headers,
	}
}

// resolveAuthForCommand is the one auth-resolution path shared by every real
// or simulated command invocation (execution, completion, --ui replay,
// telemetry tagging). An explicit selector — --profile or HARNESS_PROFILE,
// sentinel or named — always wins and skips implicit pipeline auto-detection;
// the "pipeline" sentinel forces pipeline mode (hard error if not applicable).
// Otherwise pipeline auth is attempted first and, once triggered,
// --org/--project are rejected since pipeline scope is fixed.
func resolveAuthForCommand(pa *spec.PipelineAuthSpec, profileFlag, orgFlag, projectFlag string) (*auth.ResolvedAuth, error) {
	selector := auth.EffectiveProfileSelector(profileFlag)
	if selector == auth.ProfileSentinelPipeline {
		if orgFlag != "" || projectFlag != "" {
			return nil, fmt.Errorf("--org/--project are not allowed in pipeline mode (scope is fixed by the pipeline)")
		}
		resolved, _, err := auth.ResolvePipelineAuth(toPipelineAuthConfig(pa), true, exprenv.EvalHeaders)
		return resolved, err
	}
	if selector == "" {
		pipelineResolved, triggered, err := auth.ResolvePipelineAuth(toPipelineAuthConfig(pa), false, exprenv.EvalHeaders)
		if err != nil {
			return nil, err
		}
		if triggered {
			if orgFlag != "" || projectFlag != "" {
				return nil, fmt.Errorf("--org/--project are not allowed in pipeline mode (scope is fixed by the pipeline)")
			}
			return pipelineResolved, nil
		}
	}
	return auth.ResolveWithOverrides(profileFlag, orgFlag, projectFlag)
}

// buildCtx constructs a Ctx from a cobra command, resolving auth and global flags.
func buildCtx(cmd *cobra.Command, cs *spec.CommandSpec, args []string, r *Registry) (*cmdctx.Ctx, error) {
	return buildCtxWithPreResolve(cmd, cs, args, r, nil)
}

func buildCtxWithPreResolve(cmd *cobra.Command, cs *spec.CommandSpec, args []string, r *Registry, preResolve func(*cmdctx.Ctx) error) (result *cmdctx.Ctx, resultErr error) {
	formatFlag, _ := cmd.Flags().GetString("format")
	jsonFlag, _ := cmd.Flags().GetBool("json")
	yamlFlag, _ := cmd.Flags().GetBool("yaml")
	if jsonFlag && yamlFlag {
		return nil, fmt.Errorf("--json and --yaml are mutually exclusive")
	}
	if (jsonFlag || yamlFlag) && formatFlag != "" {
		return nil, fmt.Errorf("--json/--yaml and --format are mutually exclusive")
	}
	if jsonFlag {
		formatFlag = "json"
	}
	if yamlFlag {
		formatFlag = "yaml"
	}
	columnsFlag, _ := cmd.Flags().GetString("columns")
	fieldsFlag, _ := cmd.Flags().GetString("fields")
	if fieldsFlag != "" && (jsonFlag || yamlFlag) {
		return nil, fmt.Errorf("--fields and --json/--yaml are mutually exclusive")
	}
	if fieldsFlag != "" && formatFlag != "" {
		return nil, fmt.Errorf("--fields and --format are mutually exclusive")
	}
	noHeaders, _ := cmd.Flags().GetBool("no-headers")
	outFile, _ := cmd.Flags().GetString("out")
	rawFlag, _ := cmd.Flags().GetBool("raw")

	timeoutSecs, _ := cmd.Flags().GetFloat64("timeout")
	if timeoutSecs < 0 {
		return nil, fmt.Errorf("--timeout must be >= 0 (got %g)", timeoutSecs)
	}

	goCtx, cancel := context.WithCancelCause(context.Background())
	defer func() {
		if resultErr != nil {
			cancel(resultErr)
		}
	}()
	if timeoutSecs > 0 {
		go runTimeout(timeoutSecs, cancel)
	}
	ctx := &cmdctx.Ctx{
		Context:     goCtx,
		CancelFn:    cancel,
		Resolver:    r,
		Verb:        cs.Verb,
		VerbHandler: cs.VerbHandler,
		Noun:        cs.Noun,
		FieldsNoun:  cs.FieldsNoun,
		IsPty:       term.IsTerminal(int(os.Stdout.Fd())),
		FormatFlags: cmdctx.FormatFlags{
			Format:    formatFlag,
			Columns:   columnsFlag,
			Fields:    fieldsFlag,
			NoHeaders: noHeaders,
			OutFile:   outFile,
			Raw:       rawFlag,
		},
	}
	if cmd.Flags().Lookup("preview-request") != nil {
		if preview, _ := cmd.Flags().GetBool("preview-request"); preview {
			ctx.RequestPreview = cmd.OutOrStdout()
		}
	}
	listFields, _ := cmd.Flags().GetBool("list-fields")
	listColumns, _ := cmd.Flags().GetBool("list-columns")
	uiFlag, _ := cmd.Flags().GetBool("ui")
	skipIdCheck := listFields || listColumns || uiFlag

	idLabel := cs.EffectiveIdLabel()
	if idLabel == "" {
		idLabel = "<id>"
	}
	vspec := verbRegistry[cs.Verb]
	if (cs.Verb == VerbGet || cs.Verb == VerbList) && len(args) > 1 {
		return nil, fmt.Errorf("unexpected argument %q%s", args[1], cs.UsageLine())
	}
	nd := r.GetNoun(cs.Noun)
	// consumedIdArg tracks whether args[0] was actually assigned to ctx.Id
	// below, so the HasArgs/Set stripping logic further down only strips it
	// when it's truly a leftover id, not a native/passthrough arg.
	consumedIdArg := false
	if vspec.NounPair {
		if len(args) > 0 {
			return nil, fmt.Errorf("%s %s does not take a positional argument; use --from/--to%s", cs.Verb, cs.FullNoun(), cs.UsageLine())
		}
		ctx.MigrateFrom, _ = cmd.Flags().GetString("from")
		ctx.MigrateTo, _ = cmd.Flags().GetString("to")
		if cs.MigrateFrom.EffectivePresence() == spec.MigratePresenceRequired && ctx.MigrateFrom == "" {
			return nil, fmt.Errorf("flag --from is required")
		}
		if cs.MigrateTo.EffectivePresence() == spec.MigratePresenceRequired && ctx.MigrateTo == "" {
			return nil, fmt.Errorf("flag --to is required")
		}
	} else if vspec.RequiresId && !cs.NoId {
		if len(args) == 0 && !skipIdCheck {
			return nil, fmt.Errorf("%s %s requires a positional %s argument%s", cs.Verb, cs.Noun, idLabel, cs.UsageLine())
		}
		if len(args) > 0 {
			ctx.Id = args[0]
			consumedIdArg = true
			if cs.AllowMultiId {
				if slices.Contains(args, "") {
					return nil, fmt.Errorf("%s %s: ids must not be empty%s", cs.Verb, cs.Noun, cs.UsageLine())
				}
				ctx.IdList = args
				ctx.Id = strings.Join(args, ",")
			}
		}
	} else if vspec.AllowsId || cs.AllowsId {
		// The id is optional here, so args[0] is only really the id if it
		// precedes a "--" (or there's no "--" at all) — cs.HasArgs commands
		// pass native/passthrough tokens after "--", which can look like a
		// flag (e.g. "-r") without being one. ArgsLenAtDash is 0 when "--" is
		// the very first token (no id given) and -1 when there's no "--".
		idGiven := len(args) > 0 && cmd.Flags().ArgsLenAtDash() != 0
		if cs.RequiresId && !idGiven && !skipIdCheck {
			return nil, fmt.Errorf("%s %s requires a positional %s argument%s", cs.Verb, cs.Noun, idLabel, cs.UsageLine())
		}
		if idGiven {
			ctx.Id = args[0]
			consumedIdArg = true
		}
	} else if vspec.AllowsParentId {
		if len(args) > 0 {
			ctx.ParentId = args[0]
		} else if cs.RequiresParentId && !skipIdCheck {
			label := cs.EffectiveParentIdLabel()
			if label == "" {
				label = "<parentid>"
			}
			return nil, fmt.Errorf("%s %s requires a positional %s argument%s", cs.Verb, cs.Noun, label, cs.UsageLine())
		}
	}
	if nd != nil && nd.MultiLevel {
		if usesScopePart(nd, cs) {
			ctx.Level = "project"
		} else if vspec.AllowsParentId && ctx.ParentId != "" {
			ctx.ParentId, ctx.Level = parseScopePrefix(ctx.ParentId, true)
		} else if ctx.Id != "" {
			ctx.Id, ctx.Level = parseScopePrefix(ctx.Id, false)
		}
		if levelFlag, _ := cmd.Flags().GetString("level"); levelFlag != "" {
			valid := false
			for _, v := range specLevelValues {
				if levelFlag == v {
					valid = true
					break
				}
			}
			if !valid {
				return nil, fmt.Errorf("invalid --level %q: must be one of %s", levelFlag, strings.Join(specLevelValues, ", "))
			}
			if ctx.Level != "" && ctx.Level != "project" && ctx.Level != levelFlag {
				return nil, fmt.Errorf("--level %q conflicts with %q prefix on id", levelFlag, ctx.Level)
			}
			ctx.Level = levelFlag
		}
	}
	// --ui accepts a partial "a/" prefix that runSeqPicker completes; ensureIds parses afterwards.
	deferIdFormats := uiFlag && cs.VerbHandler == VerbGet && len(cs.IdFormats) > 0
	if !deferIdFormats && !cs.AllowMultiId {
		if err := validateIdParts(cs, vspec, ctx); err != nil {
			return nil, err
		}
	}
	if !cs.NoAuth {
		profileFlag, _ := cmd.Flags().GetString("profile")
		orgFlag, _ := cmd.Flags().GetString("org")
		projectFlag, _ := cmd.Flags().GetString("project")
		resolved, err := resolveAuthForCommand(cs.PipelineAuth, profileFlag, orgFlag, projectFlag)
		if err != nil {
			return nil, err
		}
		ctx.Auth = resolved
	}
	if cs.HasArgs {
		extra := args
		if consumedIdArg {
			extra = args[1:]
		}
		ctx.Args = extra
	}
	if cs.BuiltinFlags.Set || cs.BuiltinFlags.Del {
		ctx.MutationOrderCaptured = true
		for _, op := range capturedMutationFlags(cmd) {
			op.Key, op.Value, op.HasValue = strings.Cut(op.Raw, "=")
			switch op.Kind {
			case cmdctx.MutationSet:
				if !op.HasValue && !isBareSetField(op.Key, cs, r) {
					return nil, fmt.Errorf("invalid value %q: expected key=value format", op.Raw)
				}
				if ctx.SetArgs == nil {
					ctx.SetArgs = map[string]string{}
				}
				ctx.SetArgs[op.Key] = op.Value
			case cmdctx.MutationDelete:
				ctx.DelArgs = append(ctx.DelArgs, op.Raw)
			}
			ctx.MutationFlags = append(ctx.MutationFlags, op)
		}
		if cs.BuiltinFlags.Set {
			positional := args
			if consumedIdArg {
				positional = args[1:]
			}
			for _, raw := range positional {
				key, value, hasValue := strings.Cut(raw, "=")
				if !hasValue && !isBareSetField(key, cs, r) {
					return nil, fmt.Errorf("invalid value %q: expected key=value format", raw)
				}
				if ctx.SetArgs == nil {
					ctx.SetArgs = map[string]string{}
				}
				ctx.SetArgs[key] = value
				ctx.MutationFlags = append(ctx.MutationFlags, cmdctx.FieldMutation{
					Kind: cmdctx.MutationSet, Raw: raw, Key: key, Value: value, HasValue: hasValue,
				})
			}
		}
	}
	ctx.FlagValues = buildFlagValues(cmd.Flags(), cs)
	ctx.ProvidedFlags = map[string]bool{}
	cmd.Flags().VisitAll(func(f *pflag.Flag) { ctx.ProvidedFlags[f.Name] = f.Changed })
	if preResolve != nil {
		if err := preResolve(ctx); err != nil {
			return nil, err
		}
	}
	if err := resolveFlagValues(ctx, cs); err != nil {
		return nil, err
	}
	for _, f := range cs.Flags {
		if vals := cmdctx.GetStringSlice(ctx.FlagValues, f.Name); f.IsMulti && !f.IsArray && len(vals) > 1 && slices.Contains(vals, "") {
			return nil, fmt.Errorf("--%s must not contain empty values", f.Name)
		}
		if !f.Required {
			continue
		}
		var missing bool
		switch {
		case f.IsArray || f.IsMulti:
			missing = len(cmdctx.GetStringSlice(ctx.FlagValues, f.Name)) == 0
		default:
			missing = cmdctx.GetString(ctx.FlagValues, f.Name) == ""
		}
		if missing {
			if len(f.CompletionValues) > 0 {
				return nil, fmt.Errorf("flag --%s is required (%s)", f.Name, strings.Join(f.CompletionValues, ", "))
			}
			return nil, fmt.Errorf("flag --%s is required", f.Name)
		}
	}
	return ctx, nil
}

func isBareSetField(target string, cs *spec.CommandSpec, r *Registry) bool {
	fieldID, _, _ := strings.Cut(target, ".")
	noun := cs.Noun
	if cs.FieldsNoun != "" {
		noun = cs.FieldsNoun
	}
	for _, field := range MutableFields(r.GetNoun(noun)) {
		if field.ID == fieldID {
			return field.FieldType == "set"
		}
	}
	return false
}

// buildDetailCtx constructs a minimal Ctx for a get-by-id drilldown from inside
// the TUI. It copies auth and scope from the parent list ctx, overrides the verb/noun
// to "get", and injects the resolved id.
func buildDetailCtx(parent *cmdctx.Ctx, cs *spec.CommandSpec, id string) (*cmdctx.Ctx, error) {
	goCtx, cancel := context.WithCancelCause(parent.Context)
	provided := make(map[string]bool, len(cs.Flags))
	for _, flag := range cs.Flags {
		provided[flag.Name] = false
	}
	ctx := &cmdctx.Ctx{
		Context:       goCtx,
		CancelFn:      cancel,
		Auth:          parent.Auth,
		Verb:          cs.Verb,
		VerbHandler:   cs.VerbHandler,
		Noun:          cs.Noun,
		FieldsNoun:    cs.FieldsNoun,
		Id:            id,
		Level:         parent.Level,
		IsPty:         parent.IsPty,
		Resolver:      parent.Resolver,
		FormatFlags:   cmdctx.FormatFlags{Format: "text"},
		FlagValues:    map[string]any{},
		ProvidedFlags: provided,
		UIHistory:     parent.UIHistory,
	}
	// Endpoint path templates split ctx.Id into idParts on the fly (see exprenv.Make), but
	// workflow handlers that read the ctx.IdParts struct field directly (e.g. a multi-part
	// id_parts target resolved via item_fn) need it populated here too.
	if len(cs.IdFormats) > 0 {
		if err := applyIdFormats(cs, ctx, id); err != nil {
			return nil, err
		}
	} else if cs.IdParts > 1 {
		ctx.IdParts = strings.SplitN(id, "/", cs.IdParts)
	}
	return ctx, nil
}

// buildLinkCtx constructs the Ctx for a replayed UILink — either a forward hop
// (link/up/view) or a popped History entry. Unlike buildDetailCtx/buildPickerCtx, which
// inherit the caller's already-resolved Auth verbatim, this re-resolves auth from the
// Link's raw profile/org/project strings, so a Link that captured a different scope
// replays with that scope instead of whatever happens to be live in the caller's ctx.
func buildLinkCtx(ctx *cmdctx.Ctx, link *cmdctx.UILink, targetCs *spec.CommandSpec) (*cmdctx.Ctx, error) {
	var resolved *auth.ResolvedAuth
	if !targetCs.NoAuth {
		var err error
		resolved, err = resolveAuthForCommand(targetCs.PipelineAuth, link.Profile, link.Org, link.Project)
		if err != nil {
			return nil, err
		}
	}
	fv := link.FlagValues
	if fv == nil {
		fv = map[string]any{}
	}
	provided := maps.Clone(link.ProvidedFlags)
	if provided == nil {
		provided = make(map[string]bool, len(targetCs.Flags))
	}
	for _, flag := range targetCs.Flags {
		if _, exists := provided[flag.Name]; !exists {
			provided[flag.Name] = false
		}
	}
	goCtx, cancel := context.WithCancelCause(ctx.Context)
	newCtx := &cmdctx.Ctx{
		Context:       goCtx,
		CancelFn:      cancel,
		Auth:          resolved,
		Verb:          targetCs.Verb,
		VerbHandler:   targetCs.VerbHandler,
		Noun:          targetCs.Noun,
		FieldsNoun:    targetCs.FieldsNoun,
		Level:         link.Level,
		IsPty:         ctx.IsPty,
		Resolver:      ctx.Resolver,
		FormatFlags:   cmdctx.FormatFlags{Format: "text"},
		FlagValues:    fv,
		ProvidedFlags: provided,
		UIHistory:     ctx.UIHistory,
	}
	if link.Screen == cmdctx.ScreenDetailForGet {
		newCtx.Id = link.Id
		if targetCs.IdParts > 1 {
			newCtx.IdParts = strings.SplitN(link.Id, "/", targetCs.IdParts)
		}
	} else {
		newCtx.ParentId = link.Id
		newCtx.RestoreOffset = link.Offset
	}
	if len(targetCs.IdFormats) > 0 && link.Id != "" {
		if err := applyIdFormats(targetCs, newCtx, link.Id); err != nil {
			return nil, err
		}
	}
	return newCtx, nil
}

// resolveFlagValues runs any flag_resolve_fn declared on spec flags, overwriting
// the raw string value in ctx.FlagValues with the resolved result. Skips flags
// whose value is empty. Called after buildFlagValues and auth resolution.
//
// A resolver may also return Defaults for sibling flags; each is applied only
// if that flag is currently unset, so an explicitly-set flag always wins.
func resolveFlagValues(ctx *cmdctx.Ctx, cs *spec.CommandSpec) error {
	for _, f := range cs.Flags {
		if f.FlagResolveFn == "" {
			continue
		}
		raw, _ := ctx.FlagValues[f.Name].(string)
		if raw == "" {
			continue
		}
		fn := ctx.Resolver.ResolveFlagResolveFn(f.FlagResolveFn)
		if fn == nil {
			return fmt.Errorf("flag_resolve_fn %q not registered", f.FlagResolveFn)
		}
		result, err := fn(ctx, raw)
		if err != nil {
			return fmt.Errorf("--%s: %w", f.Name, err)
		}
		ctx.FlagValues[f.Name] = result.Value
		for name, def := range result.Defaults {
			if existing, _ := ctx.FlagValues[name].(string); existing == "" {
				ctx.FlagValues[name] = def
			}
		}
	}
	return nil
}

func validateIdParts(cs *spec.CommandSpec, vspec VerbSpec, ctx *cmdctx.Ctx) error {
	val, label := ctx.Id, cs.IdLabel
	if vspec.AllowsParentId {
		val = ctx.ParentId
		if cs.ParentIdLabel != "" {
			label = "<" + cs.ParentIdLabel + ">"
		}
	}
	if label == "" {
		label = "<id>"
	}
	if len(cs.IdFormats) > 0 && val != "" {
		return applyIdFormats(cs, ctx, val)
	}
	if val == "" || cs.IdAllowSlash {
		return nil
	}
	if cs.IdParts > 1 {
		parts := strings.Split(val, "/")
		if len(parts) != cs.IdParts || slices.Contains(parts, "") {
			return fmt.Errorf("expected %s with exactly %d non-empty parts separated by '/', got %q", label, cs.IdParts, val)
		}
	} else if strings.Contains(val, "/") {
		return fmt.Errorf("%s %s: %s must not contain '/' (got %q)", cs.Verb, cs.Noun, label, val)
	}
	if cs.IdParts > 1 {
		ctx.IdParts = strings.SplitN(val, "/", cs.IdParts)
	}
	return nil
}

// ensureIds parses ctx.Id against id_formats when buildCtx deferred it (--ui get).
func ensureIds(cs *spec.CommandSpec, ctx *cmdctx.Ctx) error {
	if len(cs.IdFormats) == 0 || ctx.Id == "" || ctx.Ids != nil {
		return nil
	}
	return applyIdFormats(cs, ctx, ctx.Id)
}

// applyIdFormats parses val (the positional id or list/create scope) against
// cs.IdFormats and fills ctx.Ids, ctx.IdParts, and ctx.IdHint from the match.
func applyIdFormats(cs *spec.CommandSpec, ctx *cmdctx.Ctx, val string) error {
	p, err := spec.ParseId(cs.IdFormatList(), val)
	if err != nil {
		return fmt.Errorf("%s %s: %w", cs.Verb, cs.FullNoun(), err)
	}
	ctx.Ids = p.Ids
	ctx.IdParts = p.Values
	ctx.IdHint = p.AmbiguityHint(val)
	if nd := ctx.Resolver.GetNoun(cs.Noun); usesScopePart(nd, cs) {
		return applyScopePart(nd.ScopePart, p, ctx)
	}
	return nil
}

// usesScopePart reports whether ids for cs are scope-stripped by part name rather than as a whole.
func usesScopePart(nd *spec.NounDef, cs *spec.CommandSpec) bool {
	return nd != nil && nd.MultiLevel && nd.ScopePart != "" && cs != nil && len(cs.IdFormats) > 0
}

// applyScopePart strips the account./org. prefix from the named part and sets ctx.Level from it.
func applyScopePart(name string, p *spec.ParsedId, ctx *cmdctx.Ctx) error {
	stripped, level := parseScopePrefix(p.Ids[name], false)
	if level == "project" {
		return nil
	}
	if ctx.Level != "" && ctx.Level != "project" && ctx.Level != level {
		return fmt.Errorf("--level %q conflicts with %q prefix on id", ctx.Level, level)
	}
	p.Ids[name] = stripped
	for i, part := range p.Format.Parts {
		if part.Name == name {
			p.Values[i] = stripped
		}
	}
	ctx.Level = level
	return nil
}
