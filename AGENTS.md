# harness/cli — Agent Guide

## What this repo is

A spec-driven Go CLI for Harness. Commands are declared in YAML spec files; the framework wires them into Cobra subcommands at startup. Agents rarely need to touch Go code — most work is adding or editing spec files.

## Using the CLI

**Grammar: `harness <verb> <noun> [id] [flags]`** — verb always comes first.

```sh
harness create pr
harness list pipeline
harness get pr <repo_id>/<pr_number>
harness execute pr:merge <repo_id>/<pr_number>
```

### Discovery

```sh
harness get module <name>      # domain model and noun list for a module (e.g. "code", "pipeline")
harness get noun <noun>        # fields and available verbs for a specific noun
harness list noun --matrix     # all nouns × verbs at a glance
harness <verb> <noun> --help   # flags for a specific command
```

### Common verbs

| Verb | Purpose |
|------|---------|
| `list` | Return zero or more resources of one type, optionally scoped to a parent. |
| `get` | Retrieve one resource by its identifier. |
| `create` | Bring a new Harness resource into existence. |
| `update` | Write a resource's fields — reversible by writing the old value back. |
| `delete` | Destroy a server-side Harness resource. |
| `execute` | Initiate work that yields a run or result. |
| `push` | Upload raw file bytes to Harness; the CLI sends them as an opaque payload. |
| `pull` | Download stored content to the local filesystem (artifacts, repositories, PR branches). |

Unsure which verb an operation belongs to (e.g. `import` vs `create`, `execute` vs `update`)? See [docs/verbs.md](docs/verbs.md) for the full classification rules.

### Output & formatting

Before reaching for `--format json` + `jq` by default, see [docs/format.md](docs/format.md) — covers when to use `table`/`csv`/`tsv`/`json`/`jsonl`/`yaml`/`markdown`, `--columns`/`--fields` (including ad-hoc `id:expr` columns and helper functions like `truncate`/`duration`/`epochMs`), `--list-columns`/`--list-fields`, and paging (`--offset`/`--limit`/`--all`/`--count`).

### Auth

See [docs/auth.md](docs/auth.md) for how auth is resolved (profile vs env var mode), config file locations, and the `harness auth` subcommands (`login`, `status`, `setscope`, `env`, `token`).

### Qualified nouns (`noun:variant`)

Some commands use a variant suffix to distinguish sub-operations on the same noun:

```sh
harness list pr:mine                        # PRs authored by you
harness execute pr:merge <repo_id>/<pr_number>  # merge a PR
harness execute pr:close <repo_id>/<pr_number>  # close a PR
harness get pipeline:summary <pipeline_id>
```

### Scope flags

Most commands accept `--org` and `--project` to override the profile defaults:

```sh
harness list pipeline --org my-org --project my-project
```

---

## Build & install

```sh
# Build (requires Task: brew install go-task)
task build                    # outputs bin/harness and bin/harness-har

# Faster build when only touching core (not HAR) — HAR pulls in large libraries and is slow
task build:main               # builds bin/harness only, skips HAR

# Install to GOPATH
go install ./cmd/harness/...

# IMPORTANT: active binary lives at ~/.local/bin/harness, not ~/go/bin/harness
cp $(go env GOPATH)/bin/harness ~/.local/bin/harness
```

## Repository layout

```
cmd/harness/          # main entry point
pkg/
  spec/               # ← primary work area: *.spec.yaml + Go struct types
  registry/           # spec → Cobra command wiring (endpoint.go, verb.go, etc.)
  endpoint/           # HTTP execution: BuildRequest, HTTPFetchFn, paging strategies
  exprenv/            # expr-lang evaluation (flags.*, ctx.*, auth.*, it.*)
  client/             # HTTP client (DoRequest, auth injection)
  cmdctx/             # Ctx struct threaded through all handlers
  format/             # Table/field rendering
  tui/                # Interactive UI picker
modules/har/          # External HAR module (separate go.mod)
```

## PR scope: core vs module

- **Module files:** `modules/<module>/**` and `pkg/spec/<module>.spec.yaml`. **Core files:** everything else, including `modules/core/`, `pkg/spec/core.spec.yaml`, `pkg/spec/spec.go`, and `cmd/harness/harnessapp/harnessapp.go`. `CODEOWNERS` encodes this split.
- A PR is either a module PR (module files only) or a core PR. Core PRs get a stricter review and need core CLI team approval.
- Don't bundle a new core feature with module changes that adopt it — land the core PR first, then adopt it in a module PR.
- Exception: a core PR may edit module files when required for compatibility (e.g. renaming a spec YAML key across all specs).
- Adding a new module is a core change (it wires into `harnessapp.go`).
- Module tests cover module-owned logic only; never test that the spec framework honors a declaration (e.g. a `body_params` entry reaches the request).

See [docs/contributing.md](docs/contributing.md) for details.

## How specs work

Each `*.spec.yaml` declares:
1. **`nouns`** — entity types with their `fields` (id, expr, label, field_type, mutable_path, width_max, align).
2. **`commands`** — `verb noun[:variant]` pairs wired to `handler_type: endpoint`.

### Noun variant → Cobra subcommand name

```yaml
noun: kg
noun_variant: type      # → cobra command "kg:type"
```

`FullNoun()` returns `"noun:variant"` when variant is set, `"noun"` otherwise.

### Field rendering rules

| Field | When it applies |
|-------|----------------|
| `columns: [...]` | Which fields show in `list` output |
| `fields_subset: [...]` | Which fields show in `get` output (on endpoint, not noun) |
| All noun fields | Available to `get` unless `fields_subset` limits them |

### Mutable fields and update commands

For custom field types, ordered `--set`/`--add`/`--del`, and sparse PATCH versus full PUT bodies, see [docs/mutation.md](docs/mutation.md). Read it before adding FME collection handlers or changing mutation specs.

Fields with `mutable_path` are writable via `--set`/`--del` on update commands. `mutable_path` is a dot-path **relative to the `update_body_pick` subtree** — never starts with `it.`:

```yaml
# noun field
- id: name
  expr: it.project.name      # display expression
  mutable_path: name         # relative path within the picked subtree

# update command endpoint
update_strategy: get-then-put
update_body_pick: it.data.project   # evaluated against root GET response
update_body_wrap: project           # re-wraps the mutated object in PUT body
```

Rules:
- `update_body_pick` should match `yaml_pick_expr` on the corresponding `get` command — they describe the same subtree.
- For get-then-PUT, pick the full resource subtree rather than enumerating today's fields: a positive field list can silently drop new API fields on PUT. PATCH may intentionally select only fields it sends.
- Fields without `mutable_path` are read-only and do not appear in `--list-fields`.
- `mutable_path` must not start with `it.` — the spec validator will reject it.

### Path templating

Paths use Go template syntax evaluated by `exprenv`:

```yaml
path: /code/api/v1/repos/{{ctx.parentId}}/branches
```

Available variables: `ctx.id`, `ctx.idParts[N]`, `ctx.parentId`, `auth.account`, `auth.org`, `auth.project`, `flags.*`.

### Confirmation scope

`confirm_scope` is an optional expr-lang expression that adds its nonempty result to `prompt`, `confirm_id`, and TUI confirmation text. It requires `confirm_mode`; unset, `nil`, or empty-string results leave the original text unchanged.

```yaml
confirm_mode: prompt
confirm_scope: '"environment " + flags.env'
```

Expressions use the same `ctx`/`auth`/`flags` environment as endpoint expressions, with fully resolved `auth` scoped by `--level`. Flags are raw values evaluated before `flag_resolve_fn`, so `confirm_scope` cannot depend on resolver output. Evaluation failures stop before resolvers, prompting, or endpoint requests. `--force` skips both confirmation and scope evaluation.

### id_parts vs requires_parentid

- `id_parts: 2` → user passes `<a>/<b>`; available as `ctx.idParts[0]` and `ctx.idParts[1]`. Works for `get`/`update`/`execute`/`delete`.
- `requires_parentid: true` → user passes the parent as a positional arg; available as `ctx.parentId`. Used for `list`/`create` where the sub-resource doesn't have its own id yet.
- For a `list`/`create` with a composite parent (e.g. `<repo_id>/<pr_number>`), combine them: `requires_parentid: true` + `id_parts: N`; the parent is split into `ctx.parentIdParts[0..N-1]` (see `list pr_reviewer` in `code.spec.yaml`).
- `id_formats: ["<repo>/<branch...>"]` names the parts of whichever positional the verb takes (the id, or the list/create scope); read them as `ctx.ids.<name>` (Go: `ctx.Ids`). `<name...>` may contain `/` (at most one per format); list several formats for optional leading parts (`["<pipeline>/<execution>", "<execution>"]`). Users can pass a JSON array (`'["a","b/c"]'`) to give parts exactly. Usage text is generated from the formats unless `id_label`/`parentid_label` is set. Don't combine with `id_parts`/`id_allow_slash`.
- Plain ids reject empty parts (`repo/`, `a//b`) for `id_formats` and `id_parts`, and multi flags reject empty elements (`a,,b`). `id_formats` still accepts them via the JSON-array form.
- `allow_multi_id: true` (delete/execute only) takes one or more space-separated positional ids: read them as `ctx.idList`; `ctx.id` is the comma-joined list. Ids are passed through unparsed, empty ones are rejected. Don't combine with `no_id`, `id_parts`, `id_allow_slash`, `id_formats`, `has_args`, `flags_builtin.set` or `confirm_mode: confirm_id`.
- Build ids for output with `idjoin(a, b, ...)` (Go: `spec.IdJoin`), which falls back to the JSON form when the plain form wouldn't parse back. Use `pathEscape(...)` for APIs that expect `%2F` instead of a raw `/`.

### expr-lang tips

- `nil` from an expression causes `buildBody` to skip the key entirely (use for optional params).
- `??` is null-coalescing: `it.a ?? it.b ?? {}` resolves the first non-null.
- Array concat: `concat(it.entity_types ?? [], it.event_types ?? [])`.
- Epoch formatting: `epochMs(it.created)` → human-readable timestamp.
- Repeated query keys: `query_params: {kind: 'multiparam(flags.kinds)'}` sends `kind=a&kind=b`; an empty list omits the key.

### Testing expr-lang expressions in isolation

```sh
task testexpr -- '<expression>' '<envJSON>'   # or @file.json, or - for stdin
```

Evaluates against the same helper functions (`truncate`, `coalesce`, `epochMs`, ...) as real spec expressions, via `exprenv.BaseFuncs`. Useful for checking a `columns:`/`body_params:` expression before wiring it into a spec.

### Body params (dotted paths)

```yaml
body_params:
  options.timeout_ms: 'flags.timeout != "" ? flags.timeout : nil'
```

Dots are expanded into nested objects by `setDotPath`.

### Paging strategies

| Strategy | Use case |
|----------|---------|
| `page_header` | Harness v1 REST APIs (total in `X-Total` header) |
| `flat_list` | gRPC-gateway endpoints that return everything at once |
| `page_index` | Older Harness APIs with `pageIndex`/`pageSize` |

### gRPC-gateway endpoints

POST to `/schema-service/grpc/...` or `/query-service/grpc/...`. Always need:

```yaml
method: POST
request_headers:
  x-tenant-id: auth.account
```

An empty `body_params` still sends `{}` (required by gRPC-gateway for POST/PATCH/PUT).

## Adding a new spec file

Adding a module is a core change (step 7 edits `harnessapp.go`); see [PR scope](#pr-scope-core-vs-module).

1. Create `pkg/spec/<module>.spec.yaml`.
2. It is automatically embedded via `//go:embed *.spec.yaml` in `spec.go`.
3. Set `module_type: builtin` and `module_desc: ...`.
4. Add `noun_aliases` (at minimum the plural form) to every noun in the spec.
5. Create `modules/<module>/<module>.help.txt` — see `modules/platform/platform.help.txt` for the format. Include a domain-model section and a `{{nouns}}` placeholder.
6. Create `modules/<module>/<module>.go` — embed the help.txt and call `reg.SetHelpText(helpText)` in `ModuleInit`. See `modules/kg/kg.go` for the minimal pattern.
7. Wire it into `cmd/harness/harnessapp/harnessapp.go`: add the import and call `<module>.ModuleInit(reg.Module("<module>"))`.
8. Run `task build && cp $(go env GOPATH)/bin/harness ~/.local/bin/harness` to test.

## Testing commands

```sh
# Always copy after build
task build && cp $(go env GOPATH)/bin/harness ~/.local/bin/harness

# Faster: use task build:main when only core (non-HAR) code changed
task build:main && cp $(go env GOPATH)/bin/harness ~/.local/bin/harness

# Verify a command
harness list kg:type
harness get kg:type <id>
harness list branch <repo_id>
harness list pr_activity <repo_id>/<pr_number>
```

The CLI reads auth from the active profile (typically `~/.harness/profiles.yaml`).
For endpoint-backed create/update/execute commands, append the hidden `--preview-request` flag to inspect the assembled URL and body without sending the write (an update may still perform a preparatory GET).

## Test selection

Add tests for behavior with a plausible, non-obvious failure mode: interacting operations, ordering, branching rules, boundary cases, error handling, and exact request-body transformations. Prefer compact direct/table tests at the layer that owns that logic; run existing suites for the rest.

Do not add tests for mechanical pass-through or framework guarantees (e.g. Cobra accepting a registered flag, a loop forwarding an element, or a handler receiving an operation explicitly supplied by the test). Do not build mock commands or HTTP servers just to reassert a body shape already covered by a direct mutation test. If you cannot name a realistic mistake the test would catch, omit it; redundant tests add maintenance and context cost.

## Current spec files

| File | Commands |
|------|---------|
| `aievals.spec.yaml` | list/get/create/delete for eval_dataset, evaluation, eval_run, eval_metric, eval_metric_set, eval_target, eval_suite; execute evaluation:run, execute eval_suite:run |
| `code.spec.yaml` | list/get/create/update/delete repository; list/get/create/update/execute pr (pr:merge, pr:close); list/get/create/delete branch; list/get commit; list/create/delete tag; list pr_activity |
| `kg.spec.yaml` | list/get kg:type; list kg:queryable_type, kg:related_type, kg:connection; execute hql:grammar, hql:validate, hql:run, hql:explain |
| `platform.spec.yaml` | Platform resources (projects, orgs, etc.) |
| `pipeline.spec.yaml` | CI/CD pipelines |
| `core.spec.yaml` | Core resources |
| `ci.spec.yaml` | execute local_annotation; execute error:validate, error:evaluate; execute coverage:analyze, coverage:wait_until; push coverage; push pipeline_artifact; pull pipeline_artifact |

## Security — never put real credentials in code or comments

Do not hardcode into source files, comments, or documentation:
- Account IDs, org IDs, project IDs
- API tokens, OAuth tokens, client secrets
- User emails, UUIDs, or any other PII
- Real hostnames or URLs from live environments (unless they are published public endpoints like `id.harness.io`)

Use placeholder text like `<accountId>`, `<token>`, `<email>` in examples.

## Comments

Write a comment only for a non-obvious WHY: a hidden constraint, an invariant, a gotcha ("if you change X, also update Y"), or a workaround. Don't write a comment that:
- Restates what the code already says — in its name, its type, or (for a function that rejects/validates specific cases) the error message it returns. A comment that duplicates a value found elsewhere in the function drifts the moment one side is edited and the other isn't, leaving a reader to reconcile two sources instead of trusting one.
- Explains a design decision or naming choice ("we did X instead of Y because...").
- Recounts history ("this used to be Z", "added for the W feature", "changed after bug #123").
- Walks through what the code does step by step — a good name already carries that.

Default to zero comments; most functions need none. If one is warranted, keep it to 1-2 lines — reaching for 4-5 lines above a small function is a sign it needs a clearer name or shape, not a bigger comment.

## Common pitfalls

- Use `hbase.Exit()` rather than `os.Exit()` so shutdown cleanup hooks run.
- **Binary not updated**: `task build` alone isn't enough — must `cp` to `~/.local/bin/harness`.
- **`list` with composite parent ids**: use `requires_parentid: true` with `id_parts: N` and read `ctx.parentIdParts[N]`, not `ctx.idParts`.
- **Code API paths**: Use bare repo identifier in path (e.g. `/code/api/v1/repos/{{ctx.parentId}}/branches`). org/project go as query params automatically — do NOT prefix paths with `{{auth.account}}/{{auth.org}}/{{auth.project}}`.
- **`columns` on `get`**: Ignored. Use `fields_subset` on the endpoint to filter `get` output.
- **gRPC oneof fields**: Include all variants in `??` chain (entity_type, event_type, metric_type, view_type, relationship_type, config_type).
- **Adding a core flag** (a root flag or a built-in flag wired per verb/endpoint, not a per-command spec flag): also add it to `coreFlagTable` in `pkg/registry/flag.go`, marking `Bool: true` if it takes no value argument. That table is the single source of truth for recognizing core flags and their shape when scanning raw args (e.g. `SuggestRootCommand`).
