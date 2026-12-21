# Final operation/config JSON live verification

## Scope and result

- Immutable binary: `/tmp/harness-dev-output-audit-0aa1d51`, SHA-256 `2be68dd55c6d496dce8f6ed99908f02337bfc685ac7a056a6ee29e38d98b3ce8`.
- Environment: `HARNESS_CLI_HOME=$HOME/.harness-dev`, `HARNESS_PROFILE=qa`.
- No rebuild, checkout, code edit, commit/push in any existing repository, or PR-description update was performed.
- Created one uniquely named disposable app, `pl78549-opcfg-final-0aa1d51`, from a fresh local git copy of `vibe-cli-demo`; excluded `.git`, `node_modules`, `.next`, and the old `.harness` link. The local-only identity was `PL78549 QA <qa@example.invalid>`.
- Protected `vibe-cli-demo` and `vibe-cli-sample` apps/sources were not modified. The demo source's pre-existing `.gitignore` modification remained unchanged.
- First command started at 2026-12-21T15:46:51Z; cleanup completed at 2026-12-21T17:23:53Z (97m02s wall clock, including approvals, retries, and reconciliation waits).
- **All required successful text and JSON invocations passed. Every required successful `--format json` stdout is exactly one structured document. One reproducible output defect remains: malformed secret-reference masking.**

## Two successful initial versions

| Step | Evidence | Exit | Elapsed | Result |
|---|---|---:|---:|---|
| v1 deploy | [01-v1-deploy-text.txt](01-v1-deploy-text.txt) | 0 | 440s | Reached publish gate with readable approve/reject commands. |
| v1 approve | [03-v1-approve-text.txt](03-v1-approve-text.txt) | 0 | 144s | Published successfully. |
| v2 deploy | [05-v2-deploy-text.txt](05-v2-deploy-text.txt) | 0 | 319s | Reached publish gate. |
| v2 approve | [06-v2-approve-json.txt](06-v2-approve-json.txt) | 0 | 143s | Strict JSON; published successfully. |
| Settled version history | [09-two-versions-settled-json.txt](09-two-versions-settled-json.txt) | 0 | 1s | Strict JSON; v1 and v2 both `SUCCEEDED`, v2 live. |

## Required per-command text/JSON results

Timings below are for the command in that evidence file. Approval and settling commands are listed separately where applicable.

| Operation | Default text | `--format json` | Settlement / behavioral verification |
|---|---|---|---|
| `execute vibeapp:redeploy` | [10-redeploy-text.txt](10-redeploy-text.txt): PASS, exit 0, 2s; followed the existing successful run. | [11-redeploy-json.txt](11-redeploy-json.txt): PASS, exit 0, 3s; one object with `status:SUCCESS`, `started:false`, `existingRun:true`. | Existing-run behavior explicitly accepted and verified. |
| `execute vibeapp:rollback` | [12-rollback-text.txt](12-rollback-text.txt): PASS, exit 0, 155s; transient-settling retry was readable and the run reached the gate. | [23-rollback-json-no-follow.txt](23-rollback-json-no-follow.txt): PASS, exit 0, 8s; one object with `runId` and exact `followCommand`. | Text run rejected with [13-rollback-text-reject-json.txt](13-rollback-text-reject-json.txt): exit 1 as required for failed follow, 3s, structured `FAILED/REJECTED`. No-follow run reached `WAITING` in [24-rollback-json-run-waiting-json.txt](24-rollback-json-run-waiting-json.txt), then rejected in [25-rollback-json-run-reject-text.txt](25-rollback-json-run-reject-text.txt): exit 1, 2s. |
| `execute vibeapp_version:deploy <app>/<version>` | [17-version-deploy-v1-text.txt](17-version-deploy-v1-text.txt): PASS, exit 0, 188s; v1 reached the gate. | [21-version-deploy-v1-json.txt](21-version-deploy-v1-json.txt): PASS, exit 0, 165s; one `WAITING` object with nested stages and approve/reject `nextCommands`. | Text approval [18-version-deploy-v1-text-approve.txt](18-version-deploy-v1-text-approve.txt): exit 0, 146s. JSON-run approval [22-version-deploy-v1-json-approve.txt](22-version-deploy-v1-json-approve.txt): exit 0, 162s. |
| `execute vibeapp:pause` | [28-pause-text-retry.txt](28-pause-text-retry.txt): PASS, exit 0, 151s; preview and production succeeded. | [30-pause-json.txt](30-pause-json.txt): PASS, exit 0, 147s; one object with both stages `SUCCESS`. | Observed app state `STOPPED` before the opposite operation. |
| `execute vibeapp:resume` | [31-resume-text.txt](31-resume-text.txt): PASS, exit 0, 142s; preview and production succeeded. | [29b-resume-json-success.txt](29b-resume-json-success.txt): PASS, exit 0, 156s; one object with both stages `SUCCESS`. | Observed app state `ACTIVE` before continuing. |
| `execute vibeapp:scale --size SMALL` | [32-scale-small-text.txt](32-scale-small-text.txt): PASS, exit 0, 158s. | [33-scale-small-json.txt](33-scale-small-json.txt): PASS, exit 0, 154s; one object, both stages `SUCCESS`. | Both repeated SMALL workflows completed. |
| `update vibeapp:subdomain` | [34-subdomain-text.txt](34-subdomain-text.txt): PASS, exit 0, 150s; new preview/production URLs printed. | [35-subdomain-json.txt](35-subdomain-json.txt): PASS, exit 0, 144s; one object with workflow stages and both URLs. | Used distinct valid labels `opcfgfinal0aa1d51a` and `opcfgfinal0aa1d51b`. |
| `pull vibeapp` | [36-pull-text.txt](36-pull-text.txt): PASS, exit 0, 5s; clone summary, link-file message, and next deploy command. | [37-pull-json.txt](37-pull-json.txt): PASS, exit 0, 4s; one object with destination, link file, and `nextDeployCommand`. | [38-pull-verification.txt](38-pull-verification.txt): both fresh destinations had seven tracked files, a git worktree, and the three-field link. |
| `update vibeapp_config` without `--apply` | [41b-config-save-text.txt](41b-config-save-text.txt): PASS, exit 0, 3s; saved revision 7 and printed apply/redeploy instructions. | [42-config-save-json.txt](42-config-save-json.txt): PASS, exit 0, 4s; one object with env, revision 8, app/runtime/secret blocks, message, live version, apply command, and note. | [43-config-saved-readback-json.txt](43-config-saved-readback-json.txt) matched. [44-config-save-noapply-runtime.txt](44-config-save-noapply-runtime.txt) proved no runtime change and no secret injection before apply. |
| `update vibeapp_config --apply` | [45-config-apply-text.txt](45-config-apply-text.txt): PASS, exit 0, 180s; saved revision 9 and reached the gate. | [48-config-apply-json.txt](48-config-apply-json.txt): PASS, exit 0, 145s; saved revision 10 plus nested deployment/run, stages, and `nextCommands`. | Text approval [46-config-apply-text-approve.txt](46-config-apply-text-approve.txt): exit 0, 139s. JSON approval [49-config-apply-json-approve.txt](49-config-apply-json-approve.txt): exit 0, 136s, strict JSON. Final [51-config-apply-final-runtime.txt](51-config-apply-final-runtime.txt): preview and production both served `final_apply_json`, `hello_apply_json`, `warn`, and secret presence `true`; no secret value exposed. |

## Output and exit-semantics audit

[58-output-validation.txt](58-output-validation.txt) reparsed every required redacted JSON transcript and checked the command-specific structures.

- No raw `map[...]`, `<nil>`, or blank field labels were observed.
- No human text prefixed or polluted required successful JSON stdout. `using space` and git's `Cloning into` diagnostics were on stderr.
- Follow output contained the correct approve/reject commands. No-follow rollback JSON contained the correct `get vibeapp_deployment:log ... --follow` command.
- Config-save JSON contained `env`, `revision`, `appConfigs`, `runtimeConfigs`, `runtimeSecrets`, `message`, `applyCommand`, and `note`; config-apply JSON nested the deployment/run.
- Rejected rollbacks exited 1. JSON rejection returned one structured failure document; default text printed the rejection and failure summary.
- Successful operations exited 0. Expected deleted-app reads exited 1 with 404.

## Actual CLI output defect

1. **Malformed secret-reference mask in text and JSON.** Built-in and test secret entries render as `[redacted]]` (extra closing bracket), rather than a clean Harness reference or correctly formed mask. Examples: [39-config-initial-text.txt](39-config-initial-text.txt), [40-config-initial-json.txt](40-config-initial-json.txt), [42-config-save-json.txt](42-config-save-json.txt), and [48-config-apply-json.txt](48-config-apply-json.txt). Secret values were never returned or written to evidence; runtime verification observed only `demoSecretPresent:true`.

No other reproducible output-format defect was found in the required successful command surface.

## Backend and transport observations (not counted as CLI output defects)

- Version/live/status fields reconciled shortly after approvals. Immediate retries could fail before the backend marked the version successful/live; [20-version-state-settled-json.txt](20-version-state-settled-json.txt) records the settled state and [21-version-deploy-v1-json.txt](21-version-deploy-v1-json.txt) the subsequent success. The early rejected attempt is retained as [19-version-deploy-v1-json.txt](19-version-deploy-v1-json.txt).
- A rollback attempt after a rejected rollback returned `no_rollback_target`; after explicit v1 deployment restored a valid target, JSON rollback succeeded. The earlier expected error is [14-rollback-json-no-follow.txt](14-rollback-json-no-follow.txt).
- The first pause poll hit a transport timeout after 339s although the backend reached `STOPPED`; a resume POST later timed out after 210s but was also applied. Immediate opposite operations could see stale app state and return `app_already_in_state`. Clean success retries are the table entries above; original transport evidence is retained in [26-pause-text.txt](26-pause-text.txt) and [27-resume-json.txt](27-resume-json.txt).
- Config apply used the saved live version. The backend labeled these runs `DEPLOY_VERSION`; top-level deployment status briefly remained `RUNNING` while `progressStatus` and stages were already `SUCCESS`, then settled to `SUCCESS` in [47b-config-apply-text-deployment-settled-json.txt](47b-config-apply-text-deployment-settled-json.txt) and [50-config-apply-json-deployment-settled-json.txt](50-config-apply-json-deployment-settled-json.txt).
- Framework error JSON was explicitly out of scope. The required JSON-mode 404 check therefore records exit/404 behavior only; its human framework error is on stderr in [54-get-deleted-404-json.txt](54-get-deleted-404-json.txt).

## Cleanup

- [52-delete-app-text.txt](52-delete-app-text.txt): owned app deleted, exit 0, 1s.
- [53-get-deleted-404-text.txt](53-get-deleted-404-text.txt): 404, exit 1, 2s.
- [54-get-deleted-404-json.txt](54-get-deleted-404-json.txt): 404, exit 1, 1s; framework error JSON excluded as requested.
- [55-delete-test-secret-text.txt](55-delete-test-secret-text.txt): project-level dummy secret deleted, exit 0, 1s.
- [56-cleanup-pre-removal.txt](56-cleanup-pre-removal.txt): disposable git status/unpushed checks before removal.
- [57-cleanup.txt](57-cleanup.txt): source repo, both fresh pulls, raw unredacted captures, and local state removed; temporary root absent.

## Parent adjudication: `[redacted]]` is not a CLI defect

A direct read of `GET /vibe-mode/v2/vibe-spaces/<space>/apps/<app>/workloads/<workload>/config/default` with the QA PAT returns `runtimeSecrets: {"VIBE_SAT_SECRET":"[redacted]]"}`. The extra bracket is present in the backend's stored redaction sentinel; the CLI preserves it unchanged in text and JSON. No secret value is exposed. Do not "fix" it in the CLI.
