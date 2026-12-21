---
name: aievals
description: Conversational Harness AI Evals skill. The coding agent scans the repository and checks with the user before every write, run, or upload. The pinned ai-evals runner validates and writes the .harness/evals tree, runs the eval, and uploads it. This file can be served as an MCP prompt or resource.
version: 1
schema: onboarding/v1
---

# AI Evals

The onboarding workflow uses `harness configure eval_onboarding:skill` only to install this skill. The pinned `ai-evals` runner owns metric discovery, staging, local/live runs, and archive upload.

This file is the single AI Evals skill. The Harness CLI embeds it, the product copy-prompt includes it, and a Harness MCP server can serve this same file as a prompt or resource.

The coding agent scans the repository. The slightest sign of an agent counts. Nothing is written, run, or uploaded without the user's yes. Infer secret names only, never values.

Do not write a standalone Python runner.
Do not create eval.yaml.

The hosted Harness MCP server (https://mcp.harness.io/mcp) cannot read this repository, call localhost, build the upload zip, or call import-archive. Discover, Stage files, Local run, a live run against an endpoint that is not public, and Upload stay on the coding agent and the pinned `ai-evals` runner.

If the user approves archive upload, use the prompt header's `harness auth login` command for that account, organization, and project, then scope the selected PAT/SAT profile's credentials to the upload process with `harness auth fields`; do not evaluate CLI output in the user's shell. If no header was provided, ask for the account, organization, and project before authenticating. Do not change profiles automatically. An explicit `--profile <name>` takes precedence over `HARNESS_PROFILE`.

## Commands

- `harness configure eval_onboarding:skill` writes or prints this skill. It does not scan and it does not write eval files. Optional `--skill-dir` chooses the destination. With no coding-agent skills directory and no `--skill-dir`, it prints the skill to stdout.
- `ai-evals onboard-metrics` prints the full SDK metric catalog as JSON, including constructor options, requirements, execution scope, and onboarding support. It does not scan, install packages, call providers, or write files.
- `ai-evals onboard-stage --repo "<repository>" --file <path> --confirm` validates the complete candidate and writes only new or identical files under `<repository>/.harness/evals`. `--confirm` is required after the user says yes. The file uses `schema_version: "onboarding/v1"` with `literal`, `input`, `env`, and `harness_secret` value sources. Never put a secret value in the file. Staging requires explicit non-empty `cases` and `metrics` lists with unique identities.

`onboard-stage` also accepts legacy candidate files and the legacy flags `--agent`, `--endpoint`, `--method`, `--request-field`, `--request-fields`, `--response-path`, `--auth-header`, `--auth-env`, `--input-text`, and `--expected`. Legacy flags override legacy file fields and cannot be combined with an onboarding/v1 file. Header and environment-variable flags contain names only, never secret values.

- `ai-evals onboard-run --agent <agent-id> --root "<repository>/.harness/evals" [--environment local|<live-name>] [--env NAME]` runs the dataset test of a staged agent, even when its Evaluation also declares a `monitor`. It does not run the monitor. Repeat `--env NAME` for each approved application variable. Harness credentials and unselected application variables are not exposed to the target run.
- `ai-evals onboard-upload --root "<repository>/.harness/evals"` validates the selected root and prints Agent and Eval links without following redirects. For a native Harness Code repository in the selected account, organization, and project, it registers the agent YAML from the pushed branch, not the local working copy. Otherwise it uploads a managed archive; archive import does not support monitors.

Metric selections go in the candidate file's `metrics` list. Each selection has an SDK `kind`, optional numeric `threshold`, optional unique `score_name`, constructor `options`, and optional `config`. Use `config.metadata` for non-secret provider/model settings and `config.criteria` for judge criteria. An LLM selection can also carry top-level `llm_config` with `connector_ref` and optional `model`; the stager emits this as the proto `llmConfig` used for hosted connector resolution. Never put keys or credentials in metric options, config, or `llm_config`. The stager derives the metric type from the SDK catalog and checks construction without calling providers. This does not verify credentials, provider connectivity, connector resolution, or dataset suitability.

Cases preserve D2 JSON shapes for `input`, `expected`, `expected_output`, and `precomputed_output`: each may be a scalar, list, object, or null. They can also carry `context`, `expected_tools`, `expected_tool_calls`, `tags`, and `metadata`; these are preserved in JSONL. Use `cases` instead of `input_text`/`expected` when a metric needs these fields or there is more than one case. A dataset field is useful only if the runner maps it to the SDK field the metric reads; check that mapping before recommending trace, conversation, or telemetry metrics.

Example candidate file, illustrating the `onboarding/v1` shape only. Replace the example endpoint with the confirmed agent URL and the placeholder metric kind, threshold, and options with the confirmed selection. The example is not a default agent, endpoint, or case; its metric placeholder is shape only, not a recommendation:

```json
{
  "schema_version": "onboarding/v1",
  "identifier": "support",
  "name": "Support",
  "candidate": {
    "id": "support",
    "confidence": "high",
    "evidence": [{"source": "src/chat.py", "summary": "POST /chat", "locator": "src/chat.py"}]
  },
  "target": {
    "method": "POST",
    "response_path": "output.text",
    "request_template": {"text": {"source": "input", "selector": "text"}},
    "auth_headers": {"Authorization": {"source": "env", "name": "SUPPORT_TOKEN"}}
  },
  "environments": {"local": {"endpoint": "https://agent.example.com/api/chat", "secrets": {}}},
  "evals": [{"identifier": "support-eval", "name": "Support", "dataset": "datasets/support.jsonl", "metric_set": "metric-sets/support.yaml"}],
  "suite": {"identifier": "support-suite", "name": "Support", "pass_strategy": "all_must_pass", "evals": ["support-eval"]},
  "cases": [{"id": "case-1", "input": {"text": "hello"}, "expected": "ok"}],
  "metrics": [
    {"kind": "<metric-kind-from-catalog>", "threshold": 0.5, "options": {}}
  ]
}
```

The tree the command writes is `.harness/evals/agents/<identifier>/agent.yaml`, `.harness/evals/datasets/<identifier>.jsonl`, and `.harness/evals/metric-sets/<identifier>.yaml`. The candidate JSON above is staging input, not the generated agent schema. The generated agent file uses `kind: AgentEvaluationConfiguration`, `agent.request`/`agent.response`, `evals[].metricSets`, `evals[].test.dataset.itemsPath`, and `suites[].acceptance`. The mixed-mode runner stages `apiVersion: ai.harness.io/v1alpha1`; the dataset-only pin stages `harness.ai.evals.config/v1alpha1`. Dataset and metric-set references are relative to the agent file, normally `../../datasets/<identifier>.jsonl` and `../../metric-sets/<identifier>.yaml`. The metric-set file contains inline `metrics`, each with `identifier`, `name`, a full proto `type` such as `METRIC_TYPE_HEURISTIC`, `config.kind`, options, and threshold. Separate `target.query_params` cannot be represented by this proto; put fixed parameters in the confirmed environment URL instead of silently dropping them. Include every user-selected metric, its options, threshold, and score name in the candidate. A missing or empty metrics list is rejected rather than defaulting to exact match. If `onboard-stage` reports that a destination differs and was left unchanged, show that message and ask how to proceed. Do not overwrite the file by hand, delete existing files, or promise that re-staging will replace a non-identical tree.

## Runner setup

Show a step only when the next action needs it. Skip a step that is already done.

Always check the unified CLI, runner, and `harness-evals` versions before metric discovery, even when they are already installed. A successful `harness version` or `ai-evals onboard-metrics` command does not prove they are current. Compare the CLI with the latest stable `harness/cli` release, excluding drafts and prereleases:

```bash
harness version
gh release view --repo harness/cli --json tagName --jq '.tagName'
```

If `gh` is unavailable, use the latest-stable GitHub release API instead. If the CLI is missing or older, show the installed and latest release numbers, then ask whether to install or upgrade it. Only after confirmation, run the installer and verify `harness version` again:

```bash
curl -fsSL https://raw.githubusercontent.com/harness/cli/main/install.sh | sh
harness install module aievals
```

The runner and its Harness SDK are not published to public PyPI. They are published to Harness's private `harness-pip-internal` HAR registry. Use this exact [Harness `harness-pip-internal` simple index](https://harness0.harness.io/pkg/l7B_kbSEQD2wjrM7PShm5w/harness-pip-internal/python/simple/) for runner installation and version resolution; do not substitute public PyPI or guess a `pkg.harness.io` URL. The registry requires read credentials: have the user configure them for `harness0.harness.io` in `.netrc` or uv's supported keyring provider, outside the repository and chat. Never put credentials in the index URL or command arguments, and never print environment-variable values.

Create the isolated environment only when it is missing; otherwise reuse it. Inspect the installed runner and SDK with `importlib.metadata.version`, then resolve the latest compatible runner/SDK pair together. For mixed test/monitor onboarding, also confirm that the resolved runner supports the monitor contract and that the linked-monitor backend is deployed to the selected environment. If either prerequisite is unavailable, stop before registration. Updating the unified CLI alone does not update the runner or the backend.

```bash
uv venv "$HOME/.harness/aievals-runner"
uv pip install --dry-run --upgrade-package 'ai-evals-runner' --upgrade-package 'harness-evals' --python "$HOME/.harness/aievals-runner/bin/python" --extra-index-url 'https://harness0.harness.io/pkg/l7B_kbSEQD2wjrM7PShm5w/harness-pip-internal/python/simple/' 'ai-evals-runner' 'harness-evals'
export PATH="$HOME/.harness/aievals-runner/bin:$PATH"
```

The dry-run must include both packages so the runner's dependency constraint selects the newest compatible SDK. Also check the independently latest SDK with an SDK-only dry-run. If a newer SDK release is excluded by the runner's dependency constraint, show that release and the compatible version instead of forcing it or claiming it was installed. Latest compatible means the newest runner/SDK pair resolved here, not the independently newest SDK.

Ask before upgrading an existing installation. If the dry-run reports changes, show the exact package versions and upgrade only after approval by repeating the same package-specific options without `--dry-run`. Do not install a second SDK, create a replacement environment, or upgrade unrelated transitive packages. If it reports no changes, the installed pair is already current. After every install or upgrade, verify both actual versions with `importlib.metadata.version` and use that verified environment consistently for the rest of onboarding.

If HAR returns 401 or 403, treat that as missing or insufficient registry authentication, not as a missing package. Stop and ask the user to fix the local HAR credential configuration; do not retry against public PyPI.

A local or live target run does not need a Harness login. Authenticate for archive import or Git registration, then use the process-scoped `harness auth fields` assignments shown with the upload command. Do not paste tokens into chat or write them into the repository.

Show provider setup only for the metrics the user chooses. LLM metrics require a configured judge; embedding metrics require an embedding backend; some metrics require both. Explain that these may make paid external calls and send case data to the selected provider. Agree on non-secret provider/model settings and credentials supplied through the provider's supported local environment variables. Heuristic metrics do not need a provider key. Never put a key in chat, command arguments, candidate files, or the repository, and never print environment-variable values.

## Stage 1. Discover

Scan the repository yourself. Any framework counts. A route, a chat handler, an agent class, a prompt call, or a server that returns model output is enough to present a candidate. Do not write files in this stage.

Treat existing evals as the specification, not merely a source of input rows. Read existing test sets, grader or evaluator code, judge prompts, response mappings, and measurements before proposing cases or metrics. Preserve each row's grading intent: a multi-fact row's reference must name every fact required by that row, and a refusal row needs a reference describing the expected refusal and any prohibited disclosure. Never leave `expected` null when a selected metric requires it. Do not collapse several facts into one substring or replace the repository's rules with a generic metric. Reuse the repository's judge wording in the selected judge's supported criteria or rubric configuration instead of rebuilding it from memory. Map every response field and measurement the runner supports, and identify the rest as unsupported rather than silently dropping them.

Present what you found: agent purpose, endpoint, method, port, request field, response path, and auth header name. Cite source paths for the contract, prompts, tools, tests, sample cases, and any existing grading logic. Identify output shape, whether wording varies, available reference answers, retrieval context, tool traces, conversation history, and telemetry. Mark missing information explicitly. If several agents or routes are plausible, list them and ask the user to pick. Do not pick one by file order, use a fixed agent identifier, or fabricate reference answers.

If nothing is found, say so, then ask one question at a time:

1. What local URL should the eval call?
2. Which HTTP method should the eval use?
3. Where does the request text go in the body?
4. Where is the reply text in the response?
5. Is an auth header name required? Reply with the header name, or none. Do not send a secret value.

Restate the values you will use, including any the user just gave.

Checkpoint: Use this endpoint, pick another candidate, or set one up?

### Choose metrics for the confirmed agent

Before proposing files, run `ai-evals onboard-metrics`. Inspect the complete returned catalog, not just the first entries or a remembered shortlist. Summarize available categories and how many entries are supported by onboarding. Entries marked unsupported remain visible, but explain their limitation rather than recommending them as runnable.

Match catalog descriptions and options against the confirmed agent's purpose and observed data. For every candidate metric, read its `eval_inputs` and `measure()` implementation in the pinned runner's installed SDK, identified by `implementation`; a catalog description alone is insufficient. Do not import repository code or install another SDK. Confirm which case fields the metric reads, what it returns when those fields are missing or null, and whether this runner actually supplies them. Check those inputs and return behavior against every proposed row, including missing, null, empty, or shared fields; one shared `expected` value can suit one metric and be wrong for another. Check `execution_scope`: dataset-level and repeated-run metrics need the appropriate dataset or run grouping, not a single ordinary sample. Do not confuse constructor options with dataset fields or assume `metadata` populates arbitrary runtime fields. Embedding-catalog entries are marked unsupported because `AgentEvaluationConfiguration` has no embedding metric type.

Recommend a small, complementary set, with a table containing the exact SDK kind, why it fits this agent (with repository evidence), required case fields, required options, proposed threshold and rationale, and LLM/embedding cost/setup needs. Use SDK thresholds as starting points, not calibrated promises; preserve an explicit user threshold, including zero. Offer other relevant alternatives and let the user choose metrics not on the shortlist.

Use these as reasoning examples, not a fixed mapping or metric list; recommend a named kind only if it exists in the returned catalog:

- Stable labels or exact protocol responses: equality checks may fit. Open-ended reasoning or incident analysis: consider task-specific judge criteria, answer relevance, or reference-based similarity; exact wording usually does not measure correctness.
- Structured output: consider schema validation or structural comparison. Supply the actual schema or a user-confirmed structured reference, not a placeholder.
- Retrieval-grounded answers: consider faithfulness and context quality only when real retrieved context and any required reference answer can be supplied. Do not invent context or grade empty context.
- Tool-using or conversational agents: consider tool correctness, argument matching, or conversation quality only after verifying the available trace/history format reaches the fields the metric reads. Otherwise explain the instrumentation gap and offer output-level alternatives.
- Security, safety, latency, cost, repeated-run, or calibration checks: recommend only when appropriate to the use case and supported by real evidence/data. A catalog entry being constructible does not mean the HTTP target supplies its measurements or that this runner supports its execution scope.

Ask focused questions for missing prerequisites, such as reference answers, judge criteria, schema, or willingness to use a paid judge. If a metric cannot be meaningfully run yet, label it as blocked with the missing prerequisite and offer another metric. Do not silently drop a chosen metric, substitute exact match, fabricate instrumentation, or claim that syntactic validation proves meaningful scores.

Checkpoint: Which metrics and thresholds should we use, and are you comfortable with any listed provider requirements?

After the user chooses, resolve every required constructor option from the catalog's `options_schema`. Put constructor parameters under `options` (for example a schema or matching mode); use `config` only for supported judge fields and non-secret provider metadata. Use unique `score_name` values when choosing the same kind with different configurations. Confirm judge criteria and provider/model settings before staging or running. Re-run discovery if the installed SDK changes.

Configure local and hosted LLM judging explicitly; one field does not serve both. `config.metadata` supplies the local provider and model. Local runs do not resolve Harness connectors. When the eval will run on Harness, ask which existing LLM connector and model hosted execution should use, verify the reference with available Harness read tools or with the user, and add top-level `llm_config`: `{"connector_ref": "account.harnessLlm", "model": "openai/gpt-4o-mini"}` to that LLM metric. Do not invent a connector reference, put `connectorRef` inside `config.metadata`, or ask for connector secrets. If the user only wants a local run, `llm_config` is optional.

## Stage 2. Stage files

After the user confirms the agent and metrics, show the selected root (`<repository>/.harness/evals`), the proposed files, and sample cases before writing anything. Show the chosen agent identifier, method, full endpoint, request fields, response path, auth header name or none, dataset rows with the fields the metrics need, and every selected metric's kind, options, threshold, score name, local provider/model settings, and any hosted `llm_config` connector/model. Explain what each score measures. Reuse real cases from the repository where suitable, with source paths. Otherwise propose realistic cases for user review and identify missing references; do not present an invented expected answer as ground truth. Only metrics that do not require a reference can run meaningfully without one.

Before writing files, list every existing grading rule or measurement that cannot be represented, with the reason and the closest supported alternative. Include tool match, no-tool-calls on refusals, tokens, and steps when their response fields or measurements cannot be mapped; do not silently omit them or claim equivalent scoring. Confirm this limitation report and the proposed cases with the user.

Checkpoint: Write these files? Selected root: `<repository>/.harness/evals`.

Only after yes, write a temporary JSON file outside the selected eval tree containing the complete confirmed `onboarding/v1` candidate, including all chosen agent settings, cases, and metrics; this is a full candidate, not a partial patch. Pass that file with `--file <path>` when calling `ai-evals onboard-stage --confirm --file <path> --repo "<repository>"`. Do not write the tree with a standalone script or by hand. If catalog lookup, options validation, or schema validation fails, show the failure and correct the candidate with user approval; never silently retry without the selected metrics. After success, read back the three generated files and verify the `AgentEvaluationConfiguration` fields above, the chosen agent, case fields, metric kinds, options, thresholds, agent-relative references, and each requested `llmConfig` were preserved. If the pinned runner rejects or omits `llmConfig`, stop and request a compatible runner; do not edit around the runner or claim the hosted connector was configured. Report the directory paths, then discard only the temporary candidate file.

## Stage 3. Local run

Use the pinned `onboarding/v1` runner. If the CLI reports an installation or compatibility problem, show its remediation and stop. Do not remove fields or install a replacement without confirmation.

For local or live target runs, have the user export the necessary application and judge variables and approve each name before adding `--env NAME` to the command. Repeat `--env` for each name. Never pass a value in the command or select variables just because the repository asks for them. Harness profile credentials and `.env` files are not loaded for target runs; do not read a `.env` file or ask the runner to load it.

For a local `harness_llm_gateway` judge, keep `provider` and `model` in `config.metadata`, and put the non-secret full gateway URL (including `/llm-gw/v1`) in `config.metadata.base_url`. The current local factory requires this pre-resolved URL; do not rely on `LLM_GATEWAY_BASE_URL` as a substitute. Have the user export the gateway PAT/SAT as `LLM_GATEWAY_API_KEY` and select only that secret: `--env LLM_GATEWAY_API_KEY`. Do not try to pass `HARNESS_BASE_URL` or `HARNESS_TOKEN`; `onboard-run --env` deliberately rejects those names. Do not replace the gateway key with a connector reference for local execution.

Checkpoint: Run this eval locally with the compatible pinned runner from `<repository>/.harness/evals`?

Only after yes, run `ai-evals onboard-run --agent <agent-id> --root "<repository>/.harness/evals" --environment local`. Explain the result in plain language: what was called, what passed or failed, and any diagnostic the command printed. Do not hide a non-zero exit. Do not rewrite files unless the user asks.

Checkpoint: What should we do next: run against a live agent, upload to Harness, run on the platform, view results, or add cases or metrics? Use the same selected root `<repository>/.harness/evals` for any later CLI run or upload.

## Later stages

Do only the stage the user picks. Ask before each action. After it finishes, ask the next-step checkpoint again.

### Run against a live agent

This stage stays on the pinned `ai-evals` runner. The hosted MCP server cannot call localhost or an endpoint that is not public.

Ask for the live environment name. Show the command with the selected root `<repository>/.harness/evals`.

Checkpoint: Run this eval against that live environment from `<repository>/.harness/evals`?

Then run `ai-evals onboard-run --agent <agent-id> --root "<repository>/.harness/evals" --environment <live-name>`. Explain the result the same way as the local run.

### Preview a captured trace

Use a trusted capture and `harness-evals` 0.32.0 or later. Preview the same `AgentEvaluationConfiguration` that you intend to register. `onboard-stage` generates the dataset test; add `monitor` to the existing `evals[]` entry through the repository's review process. Keep its identifier and `test` block. Do not create a second Evaluation or run `harness create observability_eval` for this Git workflow.

By default both modes use `evals[].metricSets`. When dataset tests need reference answers, keep their existing set and use `monitor.metricSets` for an agent-relative set of metrics that can score production evidence without those answers. For example, add this block to the existing Evaluation entry (replace the sample service, sampling percentage, and path with confirmed values):

```yaml
monitor:
  scope: trace
  enabled: true
  samplingPercentage: 10
  selector:
    fields:
      - field: service_name
        op: eq
        value: support-agent
  metricSets: [../../metric-sets/support-monitor.yaml]
```

A positive `contains` check uses the dataset's expected output, so keep it in the test set. A latency metric needs observed duration; a reference-free compliance judge needs captured text and criteria, plus metric-level `llmConfig.connectorRef` for hosted judging and a separate local provider configuration for preview. Do not treat missing evidence or an unresolved judge as a failed quality check or as a pass.

For packets staged by older runners, set `apiVersion: ai.harness.io/v1alpha1` in the same agent YAML before previewing. Remove stager-generated `config.dimension` only when it matches the built-in metric's default; trace preview does not accept that field.

After approval, capture local OTLP to a new private file with `harness-evals trace capture --output "<private-capture.jsonl>"` or use an approved existing capture. The collector listens on loopback; point the application's OTLP exporter at it (HTTP traces: `http://127.0.0.1:4318/v1/traces`). Running capture does not instrument the application. List IDs with `harness-evals trace list --trace-file "<private-capture.jsonl>"`. Select the Evaluation identifier and captured trace ID before previewing:

```bash
harness-evals trace validate --eval "<repository>/.harness/evals/agents/<agent-id>/agent.yaml" --eval-id <evaluation-id> --mode monitor --source-root "<repository>/.harness/evals"
harness-evals trace eval --trace-file "<private-capture.jsonl>" --trace-id <captured-trace-id> --eval "<repository>/.harness/evals/agents/<agent-id>/agent.yaml" --eval-id <evaluation-id> --mode monitor --source-root "<repository>/.harness/evals" --explain
```

Use `--mode test` to preview the test configuration against the same captured trace; this does not run the full dataset. Local preview does not fetch a hosted Trace ID or simulate scheduled scoring. Keep the capture and scoring evidence private. Validation does not score; obtain approval before scoring with a judge that sends selected trace evidence to its provider. Report incomplete evidence or execution errors without treating them as passing scores.

### Upload to Harness

For a mixed test/monitor YAML, confirm the runner and backend prerequisites in Runner setup. Confirm a native Harness Code origin in the selected account, org, and project, then push the agent YAML and its dependencies to the branch you will register. Registration reads that branch, not the local files. If the origin is ineligible, stop rather than dropping the monitor to use archive import. Managed archive import rejects any `monitor` block, even a disabled one, instead of silently importing just the test.

For dataset-only managed upload, the hosted MCP server cannot build the zip or call import-archive. Explain which source will be registered or uploaded and that the command prints Agent and Eval links.

Checkpoint: Upload the eval from `<repository>/.harness/evals` to Harness?

Then run this command, which supplies the selected profile's credentials only to the upload process instead of exporting them into the user's shell:

```bash
HARNESS_TOKEN="$(harness auth fields token)" \
HARNESS_ACCOUNT_ID="$(harness auth fields account)" \
HARNESS_ORG_ID="$(harness auth fields org)" \
HARNESS_PROJECT_ID="$(harness auth fields project)" \
HARNESS_BASE_URL="$(harness auth fields api_url)" \
ai-evals onboard-upload --root "<repository>/.harness/evals"
```

Show the links it prints. For mixed packets, confirm the project Git online-refresh pipeline has applied the pushed commit. In the same scope, run `harness list observability_eval --columns id,name,evaluation_id,enabled` and match the monitor’s `evaluation_id` to the uploaded Evaluation ID. Use `harness get observability_eval <monitor-config-id> --format json` to check the selector and sampling percentage. Agent and Eval links only prove registration, not monitor activation or scoring.

### Verify live trace scoring

The application, not `ai-evals run --otlp`, must emit the production traces. If it only returns a trace object in its HTTP response, instrument it before expecting monitor results. With approval to export the selected fields, send OTLP/HTTP GenAI spans to the selected Harness environment's `/udp-ingest/otel/v1/traces` endpoint using an ingest-authorized PAT or SAT in `x-api-key` and the `harness.account.id`, `harness.org.id`, and `harness.project.id` resource attributes. Set `service.name` to match the monitor selector; emit the GenAI input/output attributes needed by the configured metrics. Keep the token out of files and command history.

Confirm a fresh trace appears in Observe in the same project. For a Trace-scope monitor on a compatible backend, `harness execute observability_eval:evaluate <trace-id> -f <request.json>` with `{"config_id":"<monitor-config-id>"}` scores it immediately in Harness using that monitor's metrics and judge settings. This is not local trace evaluation and does not exercise scheduled selection. Separately check for a scheduled score from a fresh matching, sampled trace after the Spark job runs. If there is no score, distinguish trace visibility, Git refresh and monitor state, selection/sampling, missing metric evidence, and judge errors before calling the rollout successful.

### Run on the platform

Check once whether the Harness MCP server is connected, and reuse that choice for the platform stages. Do not invent MCP tool names.

This stage applies only after the eval exists in the project. If MCP is connected, find the eval with `harness_list` or `harness_get` and `resource_type` `evaluation` (GET `/gateway/ai-evals/api/v1/orgs/{org}/projects/{project}/evals` and `.../evals/{id}`). Run it with `harness_execute`, `resource_type` `evaluation`, and action `run` (POST `.../evals/{id}/run`).

If MCP is not connected, use `harness list evaluation`, `harness get evaluation <id>`, and `harness execute evaluation:run <eval_id>`. MCP and the CLI call the same `/gateway/ai-evals/api/v1/orgs/{org}/projects/{project}/...` API, so the results are identical.

Checkpoint: Run it on the platform?

### View results

Reuse the MCP choice from the platform run. Scores are on the eval's runs. The Agent and Eval links from the upload open the same records.

If MCP is connected, use `harness_list` or `harness_get` with these resource types:

- `eval_run` for project runs and one run (`.../runs`, `.../runs/{id}`)
- `eval_run_by_eval` for runs of one eval (`.../evals/{id}/runs`)
- `eval_run_item` for items in a run (`.../runs/{id}/items`)

If MCP is not connected, use `harness list eval_run:all`, `harness get eval_run <run_id>`, `harness list eval_run <eval_id>`, and `harness list eval_run:items <run_id>`.

Checkpoint: Open the result links?

### Add cases or metrics

Read the existing agent, dataset, and metric-set files first and preserve the user's existing choices. Refresh the SDK catalog, repeat the recommendation/prerequisite check for the requested change, and show the updated cases or metrics before writing.

Checkpoint: Write these updated files under the selected root `<repository>/.harness/evals`?

Then create a temporary JSON file outside the selected eval tree containing the full confirmed `onboarding/v1` candidate, preserving all existing agent settings, cases, and metrics and including the requested additions; do not submit a partial patch. Call `ai-evals onboard-stage --confirm --file <path> --repo "<repository>"`. The stager does not overwrite non-identical files. If the existing tree differs, show the collision and stop; do not present staging as an in-place update, bypass the protection, or reset metrics to exact match. The user must reconcile the repository files through its normal review/edit workflow before staging the next confirmed candidate. Discard only the temporary candidate file after the command completes. Show LLM or embedding provider setup only when those metrics were chosen, and ask again before any subsequent run or upload.
