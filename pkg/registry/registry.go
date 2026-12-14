// Copyright © 2026 Harness Inc.
// SPDX-License-Identifier: Apache-2.0

package registry

import (
	"errors"
	"fmt"
	"os"
	"sort"
	"strings"
	"time"

	"github.com/spf13/cobra"
	"github.com/spf13/pflag"

	"github.com/harness/cli/v3/pkg/auth"
	"github.com/harness/cli/v3/pkg/client"
	"github.com/harness/cli/v3/pkg/cmdctx"
	"github.com/harness/cli/v3/pkg/console"
	"github.com/harness/cli/v3/pkg/endpoint"
	"github.com/harness/cli/v3/pkg/exprenv"
	"github.com/harness/cli/v3/pkg/format"
	"github.com/harness/cli/v3/pkg/hbase"
	"github.com/harness/cli/v3/pkg/hlog"
	"github.com/harness/cli/v3/pkg/plugin"
	"github.com/harness/cli/v3/pkg/spec"
	"github.com/harness/cli/v3/pkg/strutil"
	"github.com/harness/cli/v3/pkg/telemetry"
)

// Token names for use in spec.EndpointSpec fields.
//
// In Path, embed tokens as {token}, e.g. "/har/api/v1/spaces/{auth:scope}/+/registries".
// In StaticQueryParams values, use the bare token name, e.g. "auth:scope" (no braces).
//
//	auth:account  — resolved account ID from the active auth profile
//	auth:org      — resolved org ID
//	auth:project  — resolved project ID
//	auth:scope    — account/org/project joined with "/" (non-empty parts only)
//	ctx:id        — positional <id> argument (RequiresId verbs: get, update, delete, execute)
//	ctx:parentid  — optional positional [parentid] argument (AllowsParentId verbs: list)

// FlagCompletionFn is a custom completion function for a flag. It receives the resolved
// context, the positional args already typed, and the full flag set so it can read sibling
// flags (e.g. --stage when completing --step). Returns candidate strings or an error.
type FlagCompletionFn func(ctx *cmdctx.Ctx, args []string, flags *pflag.FlagSet) ([]string, error)

// Registry holds all registered CommandSpecs and builds the cobra command tree.
type Registry struct {
	StrictYAML           bool // when true, loadSpecs rejects unknown YAML fields
	IsMainBinary         bool // when true, commands owned by external modules are exec'd to their plugin binary
	TelemetryEnv         telemetry.Env
	specs                map[string][]*spec.CommandSpec
	nouns                map[string]spec.NounDef
	nounAliases          map[string]string // alias name → canonical noun name
	pluginOwnedNouns     map[string]string // noun (or alias) → owning plugin module
	moduleMetas          []spec.ModuleMeta
	hiddenModules        []spec.ModuleMeta // module_type: hidden modules, recorded regardless of enablement
	workflows            map[string]WorkflowFn
	textFormatters       map[string]cmdctx.TextFormatterFn
	bodyFns              map[string]cmdctx.CreateBodyFn
	bodyTransformFns     map[string]cmdctx.BodyTransformFn
	queryParamsFns       map[string]cmdctx.QueryParamsFn
	followFns            map[string]cmdctx.FollowFn
	fetchFns             map[string]cmdctx.FetchFn
	listTransformFns     map[string]cmdctx.ListTransformFn
	itemFns              map[string]cmdctx.ItemFn
	flagCompletionFns    map[string]FlagCompletionFn
	flagResolveFns       map[string]cmdctx.FlagResolveFn
	endpointValidatorFns map[string]cmdctx.EndpointValidatorFn
	fieldTypes           map[string]cmdctx.FieldTypeHandler
	initErrs             []string
}

func New() *Registry {
	r := &Registry{
		StrictYAML:           os.Getenv(hbase.EnvCheckSpecs) == "1",
		specs:                map[string][]*spec.CommandSpec{},
		nouns:                map[string]spec.NounDef{},
		nounAliases:          map[string]string{},
		pluginOwnedNouns:     map[string]string{},
		workflows:            map[string]WorkflowFn{},
		textFormatters:       map[string]cmdctx.TextFormatterFn{},
		bodyFns:              map[string]cmdctx.CreateBodyFn{},
		bodyTransformFns:     map[string]cmdctx.BodyTransformFn{},
		queryParamsFns:       map[string]cmdctx.QueryParamsFn{},
		followFns:            map[string]cmdctx.FollowFn{},
		fetchFns:             map[string]cmdctx.FetchFn{},
		listTransformFns:     map[string]cmdctx.ListTransformFn{},
		itemFns:              map[string]cmdctx.ItemFn{},
		flagCompletionFns:    map[string]FlagCompletionFn{},
		flagResolveFns:       map[string]cmdctx.FlagResolveFn{},
		endpointValidatorFns: map[string]cmdctx.EndpointValidatorFn{},
		fieldTypes:           map[string]cmdctx.FieldTypeHandler{},
	}
	r.registerCoreFormatters()
	r.registerCoreTransforms()
	r.registerCoreFieldTypes()
	return r
}

// SetModuleMeta stores metadata for a module loaded from a spec file.
func (r *Registry) SetModuleMeta(m spec.ModuleMeta) {
	r.moduleMetas = append(r.moduleMetas, m)
}

// MarkEmbedded flags an already-registered module as compiled into this binary
// rather than dispatched to a plugin, and records its version.
func (r *Registry) MarkEmbedded(module, version string) {
	if m := r.moduleMeta(module); m != nil {
		m.Embedded = true
		m.Version = version
	}
}

// RecordHiddenModule records a module declared module_type: hidden, regardless
// of whether it is currently enabled. This is the only place `install module`
// can recognize a hidden-but-disabled module by name — such a module is
// otherwise fully absent from GetModuleMetas.
func (r *Registry) RecordHiddenModule(m spec.ModuleMeta) {
	r.hiddenModules = append(r.hiddenModules, m)
}

// GetHiddenModule returns the recorded hidden-module stub for name, or nil if
// name isn't a known module_type: hidden module.
func (r *Registry) GetHiddenModule(name string) *spec.ModuleMeta {
	for i := range r.hiddenModules {
		if r.hiddenModules[i].Name == name {
			return &r.hiddenModules[i]
		}
	}
	return nil
}

// RecordPluginOwnedNouns records module as the owner of nouns (and their
// aliases), for best-effort "plugin not installed" error messages.
func (r *Registry) RecordPluginOwnedNouns(module string, nouns []spec.NounDef) {
	for _, nd := range nouns {
		r.pluginOwnedNouns[nd.Noun] = module
		for _, alias := range nd.NounAliases {
			r.pluginOwnedNouns[alias] = module
		}
	}
}

// pluginOwnerOfUnregisteredNoun returns the plugin owning noun, or "" if noun
// is already registered (plugin installed) or has no recorded owner.
func (r *Registry) pluginOwnerOfUnregisteredNoun(noun string) string {
	if _, registered := r.nouns[noun]; registered {
		return ""
	}
	return r.pluginOwnedNouns[noun]
}

// moduleMeta returns the ModuleMeta for a module, or nil if not registered.
func (r *Registry) moduleMeta(module string) *spec.ModuleMeta {
	for i := range r.moduleMetas {
		if r.moduleMetas[i].Name == module {
			return &r.moduleMetas[i]
		}
	}
	return nil
}

// isPluginModule reports whether commands in module dispatch to a separately
// installed plugin binary (its spec carries a binary_path). Returns false when
// IsMainBinary is false (a plugin binary never re-dispatches to itself).
func (r *Registry) isPluginModule(module string) bool {
	if !r.IsMainBinary {
		return false
	}
	if m := r.moduleMeta(module); m != nil {
		return m.IsPlugin()
	}
	return false
}

// HasModule reports whether a module with the given name has been registered.
func (r *Registry) HasModule(name string) bool {
	for _, m := range r.moduleMetas {
		if m.Name == name {
			return true
		}
	}
	return false
}

// GetModuleMetas returns metadata for all loaded modules, sorted by spec.ModuleOrder.
func (r *Registry) GetModuleMetas() []spec.ModuleMeta {
	out := make([]spec.ModuleMeta, len(r.moduleMetas))
	copy(out, r.moduleMetas)
	spec.SortModules(out)
	return out
}

// GetSpecsForModule returns all registered CommandSpecs belonging to the given module.
func (r *Registry) GetSpecsForModule(module string) []*spec.CommandSpec {
	var out []*spec.CommandSpec
	for _, specs := range r.specs {
		for _, cs := range specs {
			if cs.Module == module {
				out = append(out, cs)
			}
		}
	}
	return out
}

// GetAllSpecs returns every registered CommandSpec across all modules.
func (r *Registry) GetAllSpecs() []*spec.CommandSpec {
	var out []*spec.CommandSpec
	for _, specs := range r.specs {
		out = append(out, specs...)
	}
	return out
}

// GetVerbInfos returns display metadata for all verbs that have at least one registered command,
// in canonical VerbOrder.
func (r *Registry) GetVerbInfos() []spec.VerbInfo {
	var out []spec.VerbInfo
	for _, verb := range VerbOrder {
		if len(r.specs[verb]) == 0 {
			continue
		}
		vs := verbRegistry[verb]
		out = append(out, spec.VerbInfo{
			Verb:      verb,
			ShortDesc: vs.ShortDesc,
			Gerund:    vs.Gerund,
		})
	}
	return out
}

// RegisterNoun registers a noun definition. Returns an error on duplicate or invalid fields.
func (r *Registry) RegisterNoun(nd spec.NounDef) error {
	if _, exists := r.nouns[nd.Noun]; exists {
		return fmt.Errorf("duplicate noun %q (already registered by module %q)", nd.Noun, r.moduleForNoun(nd.Noun))
	}
	for _, f := range nd.Fields {
		if err := f.Validate(); err != nil {
			return fmt.Errorf("noun %q: %w", nd.Noun, err)
		}
	}
	for _, alias := range nd.NounAliases {
		if _, exists := r.nouns[alias]; exists {
			return fmt.Errorf("noun %q: alias %q conflicts with existing noun (module %q)", nd.Noun, alias, r.moduleForNoun(alias))
		}
		if owner, exists := r.nounAliases[alias]; exists {
			return fmt.Errorf("noun %q: alias %q already claimed by noun %q (module %q)", nd.Noun, alias, owner, r.moduleForNoun(owner))
		}
	}
	r.nouns[nd.Noun] = nd
	for _, alias := range nd.NounAliases {
		r.nounAliases[alias] = nd.Noun
	}
	return nil
}

// moduleForNoun returns the module name that owns the given noun, or "unknown" if not found.
// Used only in error paths; walks all registered specs.
func (r *Registry) moduleForNoun(noun string) string {
	for _, specs := range r.specs {
		for _, cs := range specs {
			if cs.Noun == noun && cs.Module != "" {
				return cs.Module
			}
		}
	}
	return "unknown"
}

// GetNoun returns the NounDef for a noun, or nil if not registered.
func (r *Registry) GetNoun(noun string) *spec.NounDef {
	if nd, ok := r.nouns[noun]; ok {
		return &nd
	}
	return nil
}

// nounHasUICommands reports whether noun declares a ui_commands list, gating
// whether --ui is registered/usable on its get command.
func (r *Registry) nounHasUICommands(noun string) bool {
	nd, ok := r.nouns[noun]
	return ok && len(nd.UICommands) > 0
}

// nounViewHandlerFn returns the ui_handler_fn of noun's view-type ui_commands
// entry, or "" if it has none. Backs the "get <id> --ui" shortcut that skips
// the overlay entirely and hands off straight to the custom TUI.
func (r *Registry) nounViewHandlerFn(noun string) string {
	nd, ok := r.nouns[noun]
	if !ok {
		return ""
	}
	for _, uc := range nd.UICommands {
		if uc.UICommandType == spec.UICommandView {
			return uc.UIHandlerFn
		}
	}
	return ""
}

// CheckNoConflicts reports the first way the given nouns/commands would collide
// with anything already registered, without mutating the registry. It is the
// read-only precondition for atomically loading an untrusted (plugin) spec:
// callers run it before touching the registry so a spec that would partially
// register — leaking dangling nouns before a later command collision aborts —
// is rejected whole. Returns nil when the spec can be loaded cleanly.
//
// A plugin can never override a builtin: nouns, noun aliases, and verb+noun
// command identities are all single-owner, and builtins load first.
func (r *Registry) CheckNoConflicts(nouns []spec.NounDef, cmds []*spec.CommandSpec) error {
	// Nouns and aliases share one namespace (see RegisterNoun). Track names the
	// spec itself introduces so intra-spec dups are caught too.
	introduced := map[string]bool{}
	claim := func(name, kind string) error {
		if _, exists := r.nouns[name]; exists {
			return fmt.Errorf("noun %q is already registered by module %q", name, r.moduleForNoun(name))
		}
		if owner, exists := r.nounAliases[name]; exists {
			return fmt.Errorf("noun/alias %q is already claimed by noun %q (module %q)", name, owner, r.moduleForNoun(owner))
		}
		if introduced[name] {
			return fmt.Errorf("noun/alias %q is declared twice in the same spec", name)
		}
		introduced[name] = true
		return nil
	}
	for _, nd := range nouns {
		if err := claim(nd.Noun, "noun"); err != nil {
			return err
		}
		for _, alias := range nd.NounAliases {
			if err := claim(alias, "alias"); err != nil {
				return err
			}
		}
	}
	seenCmd := map[string]bool{}
	for _, cs := range cmds {
		if cs == nil {
			continue
		}
		key := cs.Verb + " " + cs.FullNoun()
		if r.GetSpec(cs.Verb, cs.FullNoun()) != nil {
			return fmt.Errorf("command %q is already registered", key)
		}
		if seenCmd[key] {
			return fmt.Errorf("command %q is declared twice in the same spec", key)
		}
		seenCmd[key] = true
	}
	return nil
}

// ResolveNounAlias implements cmdctx.Resolver.
func (r *Registry) ResolveNounAlias(alias string) string {
	return r.nounAliases[alias]
}

// ResolveTextFormatter implements cmdctx.Resolver.
func (r *Registry) ResolveTextFormatter(id string) cmdctx.TextFormatterFn {
	return r.textFormatters[id]
}

// ResolveBodyFn implements cmdctx.Resolver.
func (r *Registry) ResolveBodyFn(id string) cmdctx.CreateBodyFn {
	return r.bodyFns[id]
}

// ResolveBodyTransformFn implements cmdctx.Resolver.
func (r *Registry) ResolveBodyTransformFn(id string) cmdctx.BodyTransformFn {
	return r.bodyTransformFns[id]
}

// ResolveQueryParamsFn implements cmdctx.Resolver.
func (r *Registry) ResolveQueryParamsFn(id string) cmdctx.QueryParamsFn {
	return r.queryParamsFns[id]
}

// RegisterQueryParamsFn registers a fully-qualified query params function ID.
func (r *Registry) RegisterQueryParamsFn(id string, fn cmdctx.QueryParamsFn) {
	if _, ok := r.queryParamsFns[id]; ok {
		panic(fmt.Sprintf("registry: duplicate query_params_fn %q", id))
	}
	r.queryParamsFns[id] = fn
}

// ResolveFetchFn implements cmdctx.Resolver.
func (r *Registry) ResolveFetchFn(id string) (cmdctx.FetchFn, error) {
	fn, ok := r.fetchFns[id]
	if !ok {
		return nil, fmt.Errorf("fetch_fn %q not registered", id)
	}
	return fn, nil
}

// RegisterFetchFn registers a fully-qualified fetch function ID.
func (r *Registry) RegisterFetchFn(id string, fn cmdctx.FetchFn) {
	if _, ok := r.fetchFns[id]; ok {
		panic(fmt.Sprintf("registry: duplicate fetch fn %q", id))
	}
	r.fetchFns[id] = fn
}

// ResolveListTransformFn implements cmdctx.Resolver.
func (r *Registry) ResolveListTransformFn(id string) cmdctx.ListTransformFn {
	return r.listTransformFns[id]
}

// RegisterListTransformFn registers a fully-qualified list transform function ID.
func (r *Registry) RegisterListTransformFn(id string, fn cmdctx.ListTransformFn) {
	if _, ok := r.listTransformFns[id]; ok {
		panic(fmt.Sprintf("registry: duplicate list transform fn %q", id))
	}
	r.listTransformFns[id] = fn
}

// ResolveItemFn implements cmdctx.Resolver.
func (r *Registry) ResolveItemFn(id string) cmdctx.ItemFn {
	return r.itemFns[id]
}

// RegisterItemFn registers a fully-qualified item resolver function ID.
func (r *Registry) RegisterItemFn(id string, fn cmdctx.ItemFn) {
	if _, ok := r.itemFns[id]; ok {
		panic(fmt.Sprintf("registry: duplicate item fn %q", id))
	}
	r.itemFns[id] = fn
}

// RegisterFlagCompletionFn registers a fully-qualified flag completion function.
func (r *Registry) RegisterFlagCompletionFn(id string, fn FlagCompletionFn) {
	if _, ok := r.flagCompletionFns[id]; ok {
		panic(fmt.Sprintf("registry: duplicate flag completion fn %q", id))
	}
	r.flagCompletionFns[id] = fn
}

// ResolveFlagResolveFn implements cmdctx.Resolver.
func (r *Registry) ResolveFlagResolveFn(id string) cmdctx.FlagResolveFn {
	return r.flagResolveFns[id]
}

// RegisterFlagResolveFn registers a fully-qualified flag resolver function ID.
func (r *Registry) RegisterFlagResolveFn(id string, fn cmdctx.FlagResolveFn) {
	if _, ok := r.flagResolveFns[id]; ok {
		panic(fmt.Sprintf("registry: duplicate flag_resolve_fn %q", id))
	}
	r.flagResolveFns[id] = fn
}

// RegisterBodyFn registers a fully-qualified body constructor ID.
func (r *Registry) RegisterBodyFn(id string, fn cmdctx.CreateBodyFn) {
	if _, ok := r.bodyFns[id]; ok {
		panic(fmt.Sprintf("registry: duplicate body fn %q", id))
	}
	r.bodyFns[id] = fn
}

// RegisterBodyTransformFn registers a fully-qualified body transform ID.
func (r *Registry) RegisterBodyTransformFn(id string, fn cmdctx.BodyTransformFn) {
	if _, ok := r.bodyTransformFns[id]; ok {
		panic(fmt.Sprintf("registry: duplicate body transform fn %q", id))
	}
	r.bodyTransformFns[id] = fn
}

// RegisterEndpointValidatorFn registers a fully-qualified endpoint validator ID.
func (r *Registry) RegisterEndpointValidatorFn(id string, fn cmdctx.EndpointValidatorFn) {
	if _, ok := r.endpointValidatorFns[id]; ok {
		panic(fmt.Sprintf("registry: duplicate endpoint validator fn %q", id))
	}
	r.endpointValidatorFns[id] = fn
}

// ResolveEndpointValidator implements cmdctx.Resolver.
func (r *Registry) ResolveEndpointValidator(id string) cmdctx.EndpointValidatorFn {
	return r.endpointValidatorFns[id]
}

// RegisterFollowFn registers a fully-qualified follow function ID.
func (r *Registry) RegisterFollowFn(id string, fn cmdctx.FollowFn) {
	if _, ok := r.followFns[id]; ok {
		panic(fmt.Sprintf("registry: duplicate follow fn %q", id))
	}
	r.followFns[id] = fn
}

// RegisterTextFormatter registers a fully-qualified text formatter ID.
func (r *Registry) RegisterTextFormatter(id string, fn cmdctx.TextFormatterFn) {
	if _, ok := r.textFormatters[id]; ok {
		panic(fmt.Sprintf("registry: duplicate text formatter %q", id))
	}
	r.textFormatters[id] = fn
}

// RegisterWorkflow registers a fully-qualified workflow handler. Panics on duplicate.
func (r *Registry) RegisterWorkflow(id string, fn WorkflowFn) {
	if _, ok := r.workflows[id]; ok {
		panic(fmt.Sprintf("registry: duplicate workflow %q", id))
	}
	r.workflows[id] = fn
}

// GetSpec returns the CommandSpec for the given verb and noun, or nil if not found.
// Pass an empty string for noun when looking up leaf verbs (e.g. "version", "ask").
// For variant commands, pass the full "noun:variant" string.
func (r *Registry) GetSpec(verb, noun string) *spec.CommandSpec {
	for _, cs := range r.specs[verb] {
		if cs.FullNoun() == noun {
			return cs
		}
	}
	return nil
}

// Register adds a spec to the registry. Returns an error if the verb is not in
// the allowed set, if verb/noun constraints are violated, or if a duplicate exists.
func (r *Registry) Register(cs *spec.CommandSpec) error {
	if cs.DevOnly && !hbase.IsDev() {
		return nil
	}
	if cs.External {
		return fmt.Errorf("command %q: External must not be set before registration", cs.Command)
	}
	if cs.VerbHandler == "" {
		cs.VerbHandler = cs.Verb
	}
	vs, ok := verbRegistry[cs.Verb]
	if !ok {
		return fmt.Errorf("verb %q is not in the allowed verb set", cs.Verb)
	}
	if err := validateSpec(cs, vs); err != nil {
		return err
	}
	if r.isPluginModule(cs.Module) {
		cs.External = true
	}
	existing := r.specs[cs.Verb]
	if vs.Kind == VerbKindLeaf && len(existing) > 0 {
		return fmt.Errorf("duplicate leaf verb %q: only one registration allowed", cs.Verb)
	}
	for _, s := range existing {
		if s.FullNoun() == cs.FullNoun() {
			return fmt.Errorf("duplicate command: %s %s", cs.Verb, cs.FullNoun())
		}
	}
	r.specs[cs.Verb] = append(existing, cs)
	return nil
}

// BuildCommands returns the cobra commands for all registered specs.
func (r *Registry) BuildCommands() []*cobra.Command {
	verbCmds := r.buildVerbCommands()

	for verb, specs := range r.specs {
		vs := verbRegistry[verb]
		if vs.Kind == VerbKindLeaf {
			continue
		}
		for _, cs := range specs {
			verbCmds[verb].AddCommand(r.buildCmd(cs))
			fromNames, toNames := r.aliasNamePairs(cs)
			for _, from := range fromNames {
				for _, to := range toNames {
					if from == cs.Noun && to == cs.NounTo {
						continue // canonical command, already built above
					}
					verbCmds[verb].AddCommand(r.buildAliasCmd(cs, from, to))
				}
			}
		}
	}

	out := make([]*cobra.Command, 0, len(verbCmds))
	for _, vc := range verbCmds {
		out = append(out, vc)
	}
	return out
}

// buildVerbCommands creates one top-level cobra.Command for each verb that has
// at least one registered spec. Leaf verbs are built directly from their spec.
func (r *Registry) buildVerbCommands() map[string]*cobra.Command {
	setup := func(cmd *cobra.Command, args []string) error {
		return hbase.EnsureHarnessHome()
	}
	verbCmds := make(map[string]*cobra.Command, len(r.specs))
	for verb, specs := range r.specs {
		vs := verbRegistry[verb]
		var vc *cobra.Command
		if vs.Kind == VerbKindLeaf {
			vc = r.buildCmd(specs[0])
		} else {
			verbCopy := verb
			vc = &cobra.Command{
				Use:    string(verb),
				Short:  vs.ShortDesc,
				Hidden: vs.HideGroup,
				// Suppress Cobra's flag-parse errors so that typos in the noun
				// (e.g. "create piepline -f x") produce "unknown noun" instead of
				// "unknown shorthand flag: 'f' in -f".
				FParseErrWhitelist: cobra.FParseErrWhitelist{UnknownFlags: true},
				RunE: func(cmd *cobra.Command, args []string) error {
					if len(args) == 0 {
						return cmd.Help()
					}
					return r.unknownNounError(verbCopy, args[0])
				},
			}
		}
		addSetupFn(vc, vs, setup)
		verbCmds[verb] = vc
	}
	return verbCmds
}

// unknownNounError returns a descriptive error for an unrecognized noun under verb.
// It distinguishes between nouns that exist globally but aren't supported by this verb
// vs. nouns that are simply unknown, and appends Levenshtein-based suggestions scoped
// to nouns that are actually valid for verb.
func (r *Registry) unknownNounError(verb, noun string) error {
	resolvedNoun := noun
	if canonical, ok := r.nounAliases[noun]; ok {
		resolvedNoun = canonical
	}
	if mod := r.pluginOwnerOfUnregisteredNoun(resolvedNoun); mod != "" {
		return fmt.Errorf("%q is provided by the %q plugin, which isn't installed\n\nTo install it, run:\n  harness install plugin %s", noun, mod, mod)
	}
	nounExistsForVerb := false
	for _, cs := range r.specs[verb] {
		if cs.Noun == resolvedNoun || cs.FullNoun() == noun {
			nounExistsForVerb = true
			break
		}
	}
	_, nounRegistered := r.nouns[resolvedNoun]
	var msg string
	if nounRegistered && !nounExistsForVerb {
		msg = fmt.Sprintf("%q is not supported for %q", noun, verb)
	} else {
		msg = fmt.Sprintf("%q is not a valid noun for %q", noun, verb)
	}
	// Build candidates: every FullNoun and its from/to alias combinations, scoped to this verb only.
	type candidate struct{ display, canonical string }
	var candidates []candidate
	for _, cs := range r.specs[verb] {
		fn := cs.FullNoun()
		candidates = append(candidates, candidate{fn, fn})
		fromNames, toNames := r.aliasNamePairs(cs)
		for _, from := range fromNames {
			for _, to := range toNames {
				if from == cs.Noun && to == cs.NounTo {
					continue // canonical, already added above
				}
				display := from
				if to != "" {
					display += ":" + to
				}
				candidates = append(candidates, candidate{display, fn})
			}
		}
	}
	bestDist := map[string]int{}
	for _, c := range candidates {
		d := strutil.Levenshtein(noun, c.display)
		if d <= 3 {
			if cur, ok := bestDist[c.canonical]; !ok || d < cur {
				bestDist[c.canonical] = d
			}
		}
	}
	suggestions := make([]string, 0, len(bestDist))
	for canonical := range bestDist {
		suggestions = append(suggestions, canonical)
	}
	sort.Slice(suggestions, func(i, j int) bool {
		di, dj := bestDist[suggestions[i]], bestDist[suggestions[j]]
		if di != dj {
			return di < dj
		}
		return suggestions[i] < suggestions[j]
	})
	if len(suggestions) > 0 {
		msg += "\n\nDid you mean: " + strings.Join(suggestions, ", ") + "?"
	}
	return errors.New(msg)
}

func addSetupFn(cmd *cobra.Command, vs VerbSpec, setup func(*cobra.Command, []string) error) {
	if vs.SkipSetup {
		return
	}
	cmd.PersistentPreRunE = setup
}

// AttachGlobalAuthFlags adds --profile, --org, and --project as persistent flags
// on cmd (intended to be the root command) so they can appear anywhere in the
// command line and are inherited by every subcommand.
func (r *Registry) AttachGlobalAuthFlags(cmd *cobra.Command) {
	f := cmd.PersistentFlags()
	f.String("profile", "", "Auth profile to use")
	f.String("org", "", "Harness org identifier (overrides profile default)")
	f.String("project", "", "Harness project identifier (overrides profile default)")
	wireProfileCompletion(cmd)
	r.wireGlobalFlagCompletion(cmd, "org", "organization")
	r.wireGlobalFlagCompletion(cmd, "project", "project")
}

const sensitiveHTTPAnnotation = "harness.sensitive_http"

func sensitiveCompletionCommand(cmd *cobra.Command) bool {
	for c := cmd; c != nil; c = c.Parent() {
		if c.Annotations[sensitiveHTTPAnnotation] == "true" {
			return true
		}
	}
	return false
}

// wireGlobalFlagCompletion wires completion for a global auth flag using the list endpoint for noun.
// It resolves auth from --profile (and --org for the project flag) already typed on the command line.
func (r *Registry) wireGlobalFlagCompletion(cmd *cobra.Command, flag, noun string) {
	listSpec := r.GetSpec(VerbList, noun)
	if listSpec == nil || listSpec.Endpoint == nil || listSpec.Endpoint.Completion == nil {
		return
	}
	ep := listSpec.Endpoint
	cspec := ep.Completion
	cmd.RegisterFlagCompletionFunc(flag, func(cmd *cobra.Command, args []string, toComplete string) ([]string, cobra.ShellCompDirective) {
		if sensitiveCompletionCommand(cmd) || listSpec.SensitiveHTTP {
			return nil, cobra.ShellCompDirectiveNoFileComp
		}
		ctx, err := r.buildCompletionCtx(cmd, VerbList, noun, "")
		if err != nil {
			return nil, cobra.ShellCompDirectiveError
		}
		items, err := fetchCompletionItems(ctx, ep)
		if err != nil {
			return nil, cobra.ShellCompDirectiveError
		}
		completions, err := extractCompletions(items, cspec, exprenv.Make(ctx))
		if err != nil {
			return nil, cobra.ShellCompDirectiveError
		}
		return completions, cobra.ShellCompDirectiveNoFileComp
	})
}

// buildUseString constructs the cobra Use string for a command spec.
func buildUseString(cs *spec.CommandSpec, vspec VerbSpec) string {
	use := cs.Verb
	if cs.Noun != "" {
		use = cs.FullNoun()
	}
	// pair verbs take no positional: both endpoints are named by --from/--to
	if vspec.NounPair {
		return use + cs.MigrateFrom.UsageFragment("from") + cs.MigrateTo.UsageFragment("to")
	}
	if vspec.RequiresId && !cs.NoId {
		idLabel := "<id>"
		if l := cs.EffectiveIdLabel(); l != "" {
			idLabel = l
		}
		if cs.AllowMultiId {
			idLabel += "..."
		}
		use += " " + idLabel
		if cs.HasArgs && cs.ArgsLabel != "" {
			use += " " + cs.ArgsLabel
		}
	} else if vspec.AllowsId || cs.AllowsId {
		idLabel := "id"
		if l := cs.EffectiveIdLabel(); l != "" {
			idLabel = l
		}
		use += " [" + idLabel + "]"
	} else if vspec.AllowsParentId {
		if cs.RequiresParentId {
			parentIdLabel := "<parentid>"
			if l := cs.EffectiveParentIdLabel(); l != "" {
				parentIdLabel = l
			}
			use += " " + parentIdLabel
		} else {
			parentIdLabel := "[parentid]"
			if l := cs.EffectiveParentIdLabel(); l != "" {
				parentIdLabel = "[" + l + "]"
			}
			use += " " + parentIdLabel
		}
	}
	return use
}

// buildCmd constructs a single cobra.Command from a CommandSpec.
func (r *Registry) buildCmd(cs *spec.CommandSpec) *cobra.Command {
	vspec := verbRegistry[cs.Verb]
	use := buildUseString(cs, vspec)
	cmd := &cobra.Command{
		Use:    use,
		Short:  cs.Short,
		Long:   r.longWithSettableFields(cs),
		Hidden: cs.Hidden,
	}

	r.bindHandler(cmd, cs)
	nd := r.GetNoun(cs.Noun)
	isMultiLevelList := vspec.AllowsParentId && nd != nil && nd.MultiLevel
	if vspec.RequiresId || (vspec.AllowsParentId && (cs.CompletionNoun != "" || len(cs.CompletionSeq) > 0)) || isMultiLevelList {
		r.wireCompletion(cmd, cs)
	}
	r.wireFlagCompletions(cmd, cs)
	return cmd
}

// longWithSettableFields appends the settable-fields block to the help of a
// create or update command whose body the mutation builder assembles. Commands
// with a body_fn read --set themselves, so the noun's fields don't describe them.
func (r *Registry) longWithSettableFields(cs *spec.CommandSpec) string {
	ep := cs.Endpoint
	if ep == nil || ep.BodyFn != "" || !cs.BuiltinFlags.Set {
		return cs.Long
	}
	switch {
	case cs.Verb == VerbCreate && ep.CreateStrategy == spec.CreateStrategySetFields:
	case cs.Verb == VerbUpdate && (ep.UpdateStrategy == spec.UpdateStrategyGetThenPut || ep.UpdateStrategy == spec.UpdateStrategyGetThenPatch):
	default:
		return cs.Long
	}
	noun := cs.FullNoun()
	if cs.FieldsNoun != "" {
		noun = cs.FieldsNoun
	}
	fields := MutableFieldsFor(r.GetNoun(noun), cs.Verb)
	if len(fields) == 0 {
		return cs.Long
	}
	long := cs.Long
	if long == "" {
		long = cs.Short
	}
	return long + "\n\n" + SettableFieldsHelp(fields)
}

// aliasNamePairs returns every (from, to) name combination that should resolve to cs:
// cs.Noun/cs.NounTo plus their registered aliases (cross-producted for pair verbs).
// For non-pair commands, to is always "" and only from varies.
func (r *Registry) aliasNamePairs(cs *spec.CommandSpec) (fromNames, toNames []string) {
	var fromAliases, toAliases []string
	if nd := r.GetNoun(cs.Noun); nd != nil {
		fromAliases = nd.NounAliases
	}
	fromNames = append([]string{cs.Noun}, fromAliases...)
	toNames = []string{cs.NounTo}
	if cs.NounTo != "" {
		if nd := r.GetNoun(cs.NounTo); nd != nil {
			toAliases = nd.NounAliases
		}
		toNames = append(toNames, toAliases...)
	}
	return fromNames, toNames
}

// buildAliasCmd constructs a hidden cobra.Command that delegates to the same handler as cs
// but uses aliasFrom (and, for pair verbs, aliasTo) as the subcommand name. Alias commands
// are hidden from help output. aliasTo is ignored except for pair-verb commands (cs.NounTo != "").
func (r *Registry) buildAliasCmd(cs *spec.CommandSpec, aliasFrom, aliasTo string) *cobra.Command {
	vspec := verbRegistry[cs.Verb]
	use := aliasFrom
	if cs.NounVariant != "" {
		use += ":" + cs.NounVariant
	} else if cs.NounTo != "" {
		use += ":" + aliasTo
	}
	if vspec.RequiresId && !cs.NoId {
		idLabel := "<id>"
		if l := cs.EffectiveIdLabel(); l != "" {
			idLabel = l
		}
		if cs.AllowMultiId {
			idLabel += "..."
		}
		use += " " + idLabel
		if cs.HasArgs && cs.ArgsLabel != "" {
			use += " " + cs.ArgsLabel
		}
	} else if vspec.AllowsId || cs.AllowsId {
		idLabel := "id"
		if l := cs.EffectiveIdLabel(); l != "" {
			idLabel = l
		}
		use += " [" + idLabel + "]"
	} else if vspec.AllowsParentId {
		if cs.RequiresParentId {
			parentIdLabel := "<parentid>"
			if l := cs.EffectiveParentIdLabel(); l != "" {
				parentIdLabel = l
			}
			use += " " + parentIdLabel
		} else {
			parentIdLabel := "[parentid]"
			if l := cs.EffectiveParentIdLabel(); l != "" {
				parentIdLabel = "[" + l + "]"
			}
			use += " " + parentIdLabel
		}
	}
	cmd := &cobra.Command{
		Use:    use,
		Short:  cs.Short,
		Long:   r.longWithSettableFields(cs),
		Hidden: true,
	}
	r.bindHandler(cmd, cs)
	nd := r.GetNoun(cs.Noun)
	isMultiLevelList := vspec.AllowsParentId && nd != nil && nd.MultiLevel
	if vspec.RequiresId || (vspec.AllowsParentId && (cs.CompletionNoun != "" || len(cs.CompletionSeq) > 0)) || isMultiLevelList {
		r.wireCompletion(cmd, cs)
	}
	r.wireFlagCompletions(cmd, cs)
	return cmd
}

// bindHandler wires the appropriate handler (workflow or endpoint) onto cmd.
func (r *Registry) bindHandler(cmd *cobra.Command, cs *spec.CommandSpec) {
	if cs.SensitiveHTTP {
		if cmd.Annotations == nil {
			cmd.Annotations = make(map[string]string)
		}
		cmd.Annotations[sensitiveHTTPAnnotation] = "true"
	}
	if cs.External {
		r.bindExternalCmd(cmd, cs)
		return
	}
	switch cs.HandlerType {
	case spec.HandlerWorkflow:
		if fn, ok := r.workflows[cs.WorkflowID]; ok {
			r.bindWorkflowCmd(cmd, cs, fn)
		} else {
			misconfiguredCmd(cmd, cs, "workflow %q not registered", cs.WorkflowID)
		}
	case spec.HandlerEndpoint:
		if cs.Endpoint != nil {
			r.bindEndpointCmd(cmd, cs)
		} else {
			misconfiguredCmd(cmd, cs, "HandlerEndpoint declared but Endpoint is nil")
		}
	}
}

// execPluginRunE returns a RunE that resolves the plugin binary via
// plugin.Resolve and delegates to plugin.Exec (platform-specific). version is
// stamped into HARNESS_PLUGIN for the plugin-side self-check.
func (r *Registry) execPluginRunE(binaryPath, moduleName, version string) func(*cobra.Command, []string) error {
	return func(cmd *cobra.Command, args []string) error {
		binPath, err := plugin.Resolve(binaryPath)
		if err != nil {
			var nfe *plugin.NotFoundError
			if errors.As(err, &nfe) {
				noun := strings.Fields(cmd.Use)[0]
				return fmt.Errorf("%q is provided by the %q plugin, whose binary is missing\n\nTo reinstall it, run:\n  harness install plugin %s", noun, moduleName, moduleName)
			}
			return err
		}
		// The host resolves noun aliases across every loaded module (e.g. code's
		// "repo" for "repository"), but the plugin binary only loads its own
		// spec, so it can't source aliases it doesn't own. Canonicalize before
		// exec so the plugin always sees canonical noun names.
		pluginArgs := r.CanonicalizeNounArgs(os.Args[1:])
		// HARNESS_PLUGIN lets a well-behaved plugin self-check that the grammar
		// the host parsed came from this binary.
		os.Setenv("HARNESS_PLUGIN", moduleName+" "+version)
		hlog.Debug("plugin exec", "binary", binPath, "plugin", moduleName, "version", version, "args", pluginArgs)
		return plugin.Exec(binPath, pluginArgs)
	}
}

// withIdHint appends ctx.IdHint to a 4xx API error, since a wrongly split
// id typically surfaces as a not-found or bad-request response.
func withIdHint(ctx *cmdctx.Ctx, err error) error {
	if ctx == nil || ctx.SensitiveHTTP || ctx.IdHint == "" {
		return err
	}
	var apiErr *client.APIError
	if !errors.As(err, &apiErr) || apiErr.Status < 400 || apiErr.Status >= 500 {
		return err
	}
	return fmt.Errorf("%w\n%s", err, ctx.IdHint)
}

func misconfiguredCmd(cmd *cobra.Command, cs *spec.CommandSpec, fmtStr string, args ...any) {
	detail := fmt.Sprintf(fmtStr, args...)
	source := cs.Module
	if source == "" {
		source = "unknown"
	}
	msg := fmt.Sprintf("misconfigured command %q (source: %s): %s", cmd.Use, source, detail)
	cmd.RunE = func(*cobra.Command, []string) error {
		return errors.New(msg)
	}
}

// RunEndpoint implements cmdctx.Resolver.
func (r *Registry) RunEndpoint(ctx *cmdctx.Ctx, ep *spec.EndpointSpec) (any, error) {
	if ctx.VerbHandler == VerbList {
		return nil, RunListEndpoint(ctx, ep)
	}
	return RunEndpoint(ctx, ep)
}

// RunUIHandler implements cmdctx.Resolver.
func (r *Registry) RunUIHandler(ctx *cmdctx.Ctx, fnID string) error {
	fn, ok := r.workflows[fnID]
	if !ok {
		return fmt.Errorf("ui_handler_fn %q not registered", fnID)
	}
	return fn(ctx)
}

// FormatList renders rows through the standard list formatting pipeline.
func (r *Registry) FormatList(ctx *cmdctx.Ctx, rows []any, fields []spec.FieldDef, columnIDs []string) error {
	tspec := buildTspec(columnIDs, fields)
	exprEnv := exprenv.Make(ctx)
	flags := ctx.FormatFlags
	if flags.Columns == "" {
		flags.Columns = format.EnvColumnsFor(ctx.Noun)
	}
	return format.FormatArrayOutput(flags, ctx.IsPty, rows, "it", tspec, fields, exprEnv, nil)
}

// FetchItems implements cmdctx.Resolver.
func (r *Registry) FetchItems(ctx *cmdctx.Ctx, ep *spec.EndpointSpec, pf cmdctx.PagingFlags) ([]any, error) {
	items, _, err := endpoint.FetchItems(ctx, ep, pf)
	return items, err
}

// ErrSensitiveExternalUnsupported prevents an external plugin from bypassing the policy.
var ErrSensitiveExternalUnsupported = errors.New("sensitive commands do not support external plugins")

// bindExternalCmd registers flags for an external-module command and sets RunE
// to delegate to the plugin binary. Flags are registered via the normal bind
// path so --help shows the full flag list.
func (r *Registry) bindExternalCmd(cmd *cobra.Command, cs *spec.CommandSpec) {
	meta := r.moduleMeta(cs.Module)
	if meta == nil || !meta.IsPlugin() {
		panic(fmt.Sprintf("bindExternalCmd: no external binary registered for module %q", cs.Module))
	}
	switch cs.HandlerType {
	case spec.HandlerWorkflow:
		r.bindWorkflowCmd(cmd, cs, func(*cmdctx.Ctx) error { return nil })
	case spec.HandlerEndpoint:
		if cs.Endpoint != nil {
			r.bindEndpointCmd(cmd, cs)
		}
	}
	if cs.SensitiveHTTP {
		cmd.RunE = func(*cobra.Command, []string) error { return ErrSensitiveExternalUnsupported }
		return
	}
	desc := cmd.Long
	if desc == "" {
		desc = cmd.Short
	}
	cmd.Long = desc + fmt.Sprintf("\n\n(Implemented by plugin %q v%s)", cs.Module, meta.Version)
	cmd.RunE = r.execPluginRunE(meta.BinaryPath, cs.Module, meta.Version)
}

// bindWorkflowCmd wires flags and RunE for a workflow-backed command.
func (r *Registry) bindWorkflowCmd(cmd *cobra.Command, cs *spec.CommandSpec, fn WorkflowFn) {
	switch {
	case cs.VerbHandler == VerbList:
		addFlags(cmd.Flags(), specFormatList, specJson, specOut, specRaw, specColumns, specNoHeaders, specListColumns)
	case cs.VerbHandler == VerbGet && cs.Endpoint != nil && cs.Endpoint.YamlPickExpr != "":
		addFlags(cmd.Flags(), specFormatYaml, specJson, specYaml, specOut, specRaw)
	default:
		addFlags(cmd.Flags(), specFormat, specJson, specOut, specRaw)
	}
	if verbRegistry[cs.Verb].NounPair {
		if cs.MigrateFrom.EffectivePresence() != spec.MigratePresenceNone {
			cmd.Flags().String("from", "", cs.MigrateFrom.EffectiveLabel("Source identifier to migrate from"))
		}
		if cs.MigrateTo.EffectivePresence() != spec.MigratePresenceNone {
			cmd.Flags().String("to", "", cs.MigrateTo.EffectiveLabel("Destination identifier to migrate to"))
		}
	}
	registerMutationFlags(cmd, cs)
	if cs.BuiltinFlags.UI {
		addFlag(cmd.Flags(), specUI)
	}
	if nd := r.GetNoun(cs.Noun); nd != nil && nd.MultiLevel {
		addFlag(cmd.Flags(), specLevel)
		cmd.RegisterFlagCompletionFunc("level", func(_ *cobra.Command, _ []string, _ string) ([]string, cobra.ShellCompDirective) {
			return specLevelValues, cobra.ShellCompDirectiveNoFileComp
		})
	}
	for _, f := range cs.Flags {
		if f.IsBool {
			if f.Short != "" {
				cmd.Flags().BoolP(f.Name, f.Short, false, f.Description)
			} else {
				cmd.Flags().Bool(f.Name, false, f.Description)
			}
		} else if f.IsMulti {
			addMultiFlag(cmd.Flags(), f)
		} else {
			if f.Short != "" {
				cmd.Flags().StringP(f.Name, f.Short, f.Default, f.Description)
			} else {
				cmd.Flags().String(f.Name, f.Default, f.Description)
			}
		}
		if f.Hidden {
			cmd.Flags().MarkHidden(f.Name) //nolint:errcheck
		}
	}
	cmd.RunE = func(cmd *cobra.Command, args []string) error {
		ctx, err := buildCtx(cmd, cs, args, r)
		if err != nil {
			return err
		}
		if err := ensureIds(cs, ctx); err != nil {
			return err
		}
		r.emitIntent(cmd, cs, ctx)
		start := time.Now()
		if err := fn(ctx); err != nil {
			r.emitError(cs, ctx, err, start)
			return withIdHint(ctx, err)
		}
		return nil
	}
}

// bindEndpointCmdFlags registers all flags for an endpoint-backed command.
func (r *Registry) bindEndpointCmdFlags(cmd *cobra.Command, cs *spec.CommandSpec) {
	ep := cs.Endpoint
	if cs.VerbHandler != VerbList && cs.VerbHandler != VerbGet {
		switch ep.Method {
		case "POST", "PUT", "PATCH", "DELETE":
			cmd.Flags().Bool("preview-request", false, "Print the write request without sending it")
			cmd.Flags().MarkHidden("preview-request") //nolint:errcheck
		}
	}

	switch cs.VerbHandler {
	case VerbList:
		addFlags(cmd.Flags(), specFormatList, specJson, specColumns, specNoHeaders, specRaw, specListColumns)
	case VerbGet:
		if ep.YamlPickExpr != "" {
			addFlags(cmd.Flags(), specFormatYaml, specJson, specYaml, specRaw, specFields, specListFields)
		} else {
			addFlags(cmd.Flags(), specFormat, specJson, specRaw, specFields, specListFields)
		}
		cmd.RegisterFlagCompletionFunc("fields", func(_ *cobra.Command, _ []string, toComplete string) ([]string, cobra.ShellCompDirective) {
			fields := r.ResolveCommandFields(cs)
			ids := make([]string, 0, len(fields))
			for _, f := range fields {
				ids = append(ids, f.ID)
			}
			return ids, cobra.ShellCompDirectiveNoFileComp | cobra.ShellCompDirectiveNoSpace
		})
	case VerbUpdate:
		if cs.BuiltinFlags.Set {
			addFlags(cmd.Flags(), specFormat, specJson, specListFields)
		} else {
			addFlags(cmd.Flags(), specFormat, specJson)
		}
	case VerbCreate:
		if ep.CreateStrategy == spec.CreateStrategySetFields {
			addFlags(cmd.Flags(), specFormat, specJson, specListFields)
		} else {
			addFlags(cmd.Flags(), specFormat, specJson)
		}
	default:
		addFlags(cmd.Flags(), specFormat, specJson)
	}
	addFlag(cmd.Flags(), specOut)
	registerMutationFlags(cmd, cs)
	if ep.FileBody == spec.FileBodyRequired {
		addFlag(cmd.Flags(), specFile)
		cmd.MarkFlagRequired("file")
	} else if ep.FileBody == spec.FileBodyOptional {
		addFlag(cmd.Flags(), specFile)
	}
	if cs.ConfirmMode != spec.ConfirmNone {
		cmd.Flags().Bool("force", false, "Skip confirmation prompt")
	}
	if nd := r.GetNoun(cs.Noun); nd != nil && nd.MultiLevel {
		addFlag(cmd.Flags(), specLevel)
		cmd.RegisterFlagCompletionFunc("level", func(_ *cobra.Command, _ []string, _ string) ([]string, cobra.ShellCompDirective) {
			return specLevelValues, cobra.ShellCompDirectiveNoFileComp
		})
	}
	if cs.BuiltinFlags.Page {
		addFlag(cmd.Flags(), specPage)
	}
	if ep.Paging != nil {
		addFlags(cmd.Flags(), specOffset, specLimit, specAll, specCount)
		if !ep.Paging.SupportsAll() {
			cmd.Flags().MarkHidden("all")
		}
		if !ep.Paging.IsCountable() {
			cmd.Flags().MarkHidden("count")
		}
	}
	if cs.VerbHandler == VerbList && ep.Paging != nil {
		addFlag(cmd.Flags(), specUI)
	}
	if cs.VerbHandler == VerbGet && (cs.BuiltinFlags.UI || r.nounHasUICommands(cs.Noun)) {
		addFlag(cmd.Flags(), specUI)
	}
	for _, f := range cs.Flags {
		if f.IsBool {
			if f.Short != "" {
				cmd.Flags().BoolP(f.Name, f.Short, false, f.Description)
			} else {
				cmd.Flags().Bool(f.Name, false, f.Description)
			}
		} else if f.IsMulti {
			addMultiFlag(cmd.Flags(), f)
		} else {
			if f.Short != "" {
				cmd.Flags().StringP(f.Name, f.Short, f.Default, f.Description)
			} else {
				cmd.Flags().String(f.Name, f.Default, f.Description)
			}
		}
		if f.Hidden {
			cmd.Flags().MarkHidden(f.Name)
		}
	}
}

// bindEndpointCmd wires flags and RunE for an endpoint-backed command.
func (r *Registry) bindEndpointCmd(cmd *cobra.Command, cs *spec.CommandSpec) {
	r.bindEndpointCmdFlags(cmd, cs)
	cmd.RunE = func(cmd *cobra.Command, args []string) error {
		if cs.VerbHandler == VerbList {
			return r.runEndpointListCmd(cmd, cs, args)
		}
		return r.runEndpointCmd(cmd, cs, args)
	}
}

// runEndpointCmd executes an endpoint-backed command.
func (r *Registry) runEndpointCmd(cmd *cobra.Command, cs *spec.CommandSpec, args []string) error {
	ctx, err := buildCtx(cmd, cs, args, r)
	if err != nil {
		return err
	}
	r.emitIntent(cmd, cs, ctx)
	start := time.Now()
	if ctx.VerbHandler == VerbGet && cmdctx.GetBool(ctx.FlagValues, "ui") {
		if ctx.Id != "" {
			if fnID := r.nounViewHandlerFn(cs.Noun); fnID != "" {
				if err := ensureIds(cs, ctx); err != nil {
					return err
				}
				return r.RunUIHandler(ctx, fnID)
			}
		}
		handled, err := RunUIPickerForGet(ctx, cs)
		if err != nil {
			return err
		}
		if handled {
			return nil
		}
		if err := ensureIds(cs, ctx); err != nil {
			return err
		}
		if ctx.Id != "" && r.nounHasUICommands(cs.Noun) {
			return RunUIDetailForGet(ctx, cs)
		}
	}
	if cs.ConfirmMode != spec.ConfirmNone && ctx.RequestPreview == nil {
		if err := runConfirmGate(cs.ConfirmMode, cs.Verb, cs.Noun, ctx.Id, ctx.IsPty, cmdctx.GetBool(ctx.FlagValues, "force")); err != nil {
			r.emitError(cs, ctx, err, start)
			return err
		}
	}
	result, err := RunEndpoint(ctx, cs.Endpoint)
	if errors.Is(err, client.ErrRequestPreviewed) {
		return nil
	}
	if err != nil {
		r.emitError(cs, ctx, err, start)
		return withIdHint(ctx, err)
	}
	if cs.FollowFn != "" && cmdctx.GetBool(ctx.FlagValues, "follow") {
		if fn, ok := r.followFns[cs.FollowFn]; ok {
			return fn(ctx, result)
		}
	}
	return nil
}

// runEndpointListCmd executes a list endpoint-backed command.
func (r *Registry) runEndpointListCmd(cmd *cobra.Command, cs *spec.CommandSpec, args []string) error {
	ep := cs.Endpoint
	ctx, err := buildCtx(cmd, cs, args, r)
	if err != nil {
		return err
	}
	r.emitIntent(cmd, cs, ctx)
	start := time.Now()
	if cmdctx.GetBool(ctx.FlagValues, "list-columns") {
		fields := resolveFieldsForCommand(ctx, ep)
		w, err := format.OpenWriter(ctx.FormatFlags.OutFile)
		if err != nil {
			return err
		}
		return PrintFieldTable(w, fields)
	}
	if ep.Paging != nil {
		pf, err := buildPagingFlags(cmd.Flags(), ep.Paging)
		if err != nil {
			return err
		}
		ctx.PagingFlags = pf
	}
	if cmdctx.GetBool(ctx.FlagValues, "ui") {
		if !console.IsBothTTY() {
			return fmt.Errorf("--ui requires an interactive terminal (TTY)")
		}
		if cs.RequiresParentId && ctx.ParentId == "" {
			label := cs.EffectiveParentIdLabel()
			if label == "" {
				label = "<parentid>"
			}
			return fmt.Errorf("%s %s requires a positional %s argument", cs.Verb, cs.Noun, label)
		}
		return RunUITable(ctx, ep)
	}
	if err := RunListEndpoint(ctx, ep); err != nil {
		r.emitError(cs, ctx, err, start)
		return withIdHint(ctx, err)
	}
	return nil
}

func authTelemetryFields(a *auth.ResolvedAuth) (accountID, userDomain, userID, userType, tokenKind, authSource, apiURL string) {
	if a == nil {
		return
	}
	accountID = a.AccountID
	userDomain = telemetry.UserDomainFromEmail(a.Email)
	userID = a.UserID
	userType = a.UserType
	tokenKind = string(a.TokenKind)
	switch a.Source {
	case auth.SourceEnv:
		authSource = "env"
	case auth.SourcePipeline:
		authSource = "pipeline"
	default:
		authSource = "profile"
	}
	apiURL = a.APIUrl
	return
}

// telemetryAuth returns ctx.Auth, best-effort-resolving it first when the
// command declared no_auth: true and skipped auth resolution. Errors are
// ignored — this is telemetry only, and no_auth commands must keep working
// when the user isn't logged in.
func telemetryAuth(cs *spec.CommandSpec, ctx *cmdctx.Ctx) *auth.ResolvedAuth {
	if ctx.Auth != nil || !cs.NoAuth {
		return ctx.Auth
	}
	profileFlag, _ := ctx.FlagValues["profile"].(string)
	resolved, err := auth.Resolve(profileFlag)
	if err != nil {
		return nil
	}
	return resolved
}

func (r *Registry) emitIntent(cmd *cobra.Command, cs *spec.CommandSpec, ctx *cmdctx.Ctx) {
	if cs.SensitiveHTTP || ctx.SensitiveHTTP || telemetry.Disabled() {
		return
	}
	var flags []string
	cmd.Flags().Visit(func(f *pflag.Flag) { flags = append(flags, f.Name) })
	accountID, userDomain, userID, userType, tokenKind, authSource, apiURL := authTelemetryFields(telemetryAuth(cs, ctx))
	telemetry.RecordIntent(telemetry.CommandIntent{
		Verb:       cs.Verb,
		Noun:       cs.FullNoun(),
		Module:     cs.Module,
		FlagsSet:   flags,
		AccountID:  accountID,
		UserDomain: userDomain,
		UserID:     userID,
		UserType:   userType,
		TokenKind:  tokenKind,
		AuthSource: authSource,
		APIUrl:     apiURL,
		RunID:      hbase.RunID,
		Env:        r.TelemetryEnv,
	})
}

func (r *Registry) emitError(cs *spec.CommandSpec, ctx *cmdctx.Ctx, err error, start time.Time) {
	if cs.SensitiveHTTP || ctx.SensitiveHTTP || telemetry.Disabled() {
		return
	}
	accountID, userDomain, userID, userType, tokenKind, authSource, apiURL := authTelemetryFields(telemetryAuth(cs, ctx))
	telemetry.RecordError(telemetry.CommandError{
		Verb:       cs.Verb,
		Noun:       cs.FullNoun(),
		Module:     cs.Module,
		AccountID:  accountID,
		UserDomain: userDomain,
		UserID:     userID,
		UserType:   userType,
		TokenKind:  tokenKind,
		AuthSource: authSource,
		APIUrl:     apiURL,
		RunID:      hbase.RunID,
		Category:   telemetry.ClassifyError(err),
		DurationMs: time.Since(start).Milliseconds(),
		Env:        r.TelemetryEnv,
	})
}

// buildFlagValues extracts typed values from cmd.Flags() for every flag declared in cs.Flags,
// plus a set of well-known builtins when present on the flag set:
//   - "file"         string  when the -f/--file flag is registered (endpoint file_body)
//   - "page"         int     (0-indexed) when cs.BuiltinFlags.Page is true
//   - "format"       string  always when the flag exists (gates PTY-sensitive expr rendering)
//   - "columns"      string  when the flag exists (list commands)
//   - "list-columns" bool    when the flag exists (list commands)
//   - "list-fields"  bool    when the flag exists (get/update commands)
//   - "profile", "org", "project" string when cs.NoAuth is true
func buildFlagValues(flags *pflag.FlagSet, cs *spec.CommandSpec) map[string]any {
	fv := make(map[string]any, len(cs.Flags)+1)
	for _, f := range cs.Flags {
		switch {
		case f.IsBool:
			v, _ := flags.GetBool(f.Name)
			fv[f.Name] = v
		case f.IsMulti && f.CommaSeparated:
			v, _ := flags.GetStringSlice(f.Name)
			fv[f.Name] = v
		case f.IsMulti:
			v, _ := flags.GetStringArray(f.Name)
			fv[f.Name] = v
		case f.IsArray:
			v, _ := flags.GetString(f.Name)
			fv[f.Name] = parseArrayFlag(v)
		default:
			v, _ := flags.GetString(f.Name)
			fv[f.Name] = v
		}
	}
	if cs.BuiltinFlags.Page {
		if n, err := flags.GetInt("page"); err == nil {
			fv["page"] = n - 1
		}
	}
	for _, name := range []string{"format", "columns"} {
		if f := flags.Lookup(name); f != nil {
			fv[name] = f.Value.String()
		}
	}
	for _, name := range []string{"list-columns", "list-fields", "ui", "force"} {
		if flags.Lookup(name) != nil {
			v, _ := flags.GetBool(name)
			fv[name] = v
		}
	}
	if _, declared := fv["file"]; !declared && flags.Lookup("file") != nil {
		v, _ := flags.GetString("file")
		fv["file"] = v
	}
	if cs.NoAuth {
		for _, name := range []string{"profile", "org", "project"} {
			if _, already := fv[name]; !already {
				v, _ := flags.GetString(name)
				fv[name] = v
			}
		}
	}
	return fv
}

// buildPagingFlags reads paging flags from the flag set and validates mutual exclusions.
func buildPagingFlags(flags *pflag.FlagSet, pg *spec.PagingSpec) (cmdctx.PagingFlags, error) {
	offset, _ := flags.GetInt("offset")
	limit, _ := flags.GetInt("limit")
	all, _ := flags.GetBool("all")
	count, _ := flags.GetBool("count")
	if offset < 0 {
		return cmdctx.PagingFlags{}, fmt.Errorf("--offset must be non-negative")
	}
	if limit < 0 {
		return cmdctx.PagingFlags{}, fmt.Errorf("--limit must be non-negative")
	}
	if all && !pg.SupportsAll() {
		return cmdctx.PagingFlags{}, fmt.Errorf("--all is not supported for this resource")
	}
	if count && !pg.IsCountable() {
		return cmdctx.PagingFlags{}, fmt.Errorf("--count is not supported for this resource")
	}
	if all && (offset != 0 || limit != 0) {
		return cmdctx.PagingFlags{}, fmt.Errorf("--all is incompatible with --offset and --limit")
	}
	if count && (offset != 0 || limit != 0 || all) {
		return cmdctx.PagingFlags{}, fmt.Errorf("--count is incompatible with --offset, --limit, and --all")
	}
	pf := cmdctx.PagingFlags{
		Offset: offset,
		Limit:  limit,
		All:    all,
		Count:  count,
	}
	hlog.Debug("buildPagingFlags", "offset", pf.Offset, "limit", pf.Limit, "all", pf.All, "count", pf.Count)
	return pf, nil
}

// addMultiFlag registers a repeatable flag. With comma_separated, each
// occurrence is also split on commas using CSV rules (quotes keep a comma in a value).
func addMultiFlag(fs *pflag.FlagSet, f spec.Flag) {
	if f.CommaSeparated {
		fs.StringSlice(f.Name, nil, f.Description)
		return
	}
	fs.StringArray(f.Name, nil, f.Description)
}
