# Auth & Config

## Four Modes

The modes target different primary use cases:

- **Profile mode** is for interactive use — a developer on their workstation, managing multiple accounts or environments.
- **Env var mode** is for scripting and CI/CD — credentials injected by the runner, no config file on disk.
- **SSO mode** is for interactive use when you sign in to Harness through your browser (SSO) instead of using an API token.
- **Pipeline mode** is for commands run inside a Harness pipeline step — credentials come from the pipeline runtime, not a profile or `HARNESS_API_KEY`.

### Resolution Order

Auth is resolved in this order (first match wins):

1. `--profile <name>` flag — explicit profile or sentinel, env vars ignored entirely
2. `HARNESS_PROFILE` env var — named profile or sentinel from config file
3. `HARNESS_API_KEY` set — env var mode, no config file read
4. `default` profile in config file

If `--profile` is given and the named profile does not exist, it is an error.  
If `--profile` or `HARNESS_PROFILE` is given, all auth-related env vars (`HARNESS_API_KEY`, `HARNESS_ACCOUNT`, `HARNESS_API_URL`, `HARNESS_ORG`, `HARNESS_PROJECT`, `HARNESS_REGISTRY_URL`) are ignored entirely — no blending between modes. The one exception is `HARNESS_PROFILE_<NAME>_API_KEY`, which supplies the token for that named profile (see [Profile Mode](#profile-mode)).  
If no auth is resolved by any method, error with: `"not logged in — run 'harness auth login' to get started"`.

### Reserved profile names

`env` and `pipeline` are reserved — they can't be used as a config-file profile name (`auth login`/`logout`/`setscope` reject them), and passing either as `--profile`/`HARNESS_PROFILE` forces that specific auth mode instead of looking up a profile, hard-erroring if the mode isn't actually satisfiable:

- `--profile env` forces env var mode — errors if `HARNESS_API_KEY` is unset.
- `--profile pipeline` forces pipeline mode (see [Pipeline Mode](#pipeline-mode)) — errors if not actually running inside a pipeline, or if the command doesn't support pipeline auth.

Without either sentinel, pipeline mode is still auto-detected whenever `HARNESS_PIPELINE_ID` is set and no `--profile`/`HARNESS_PROFILE` was given — the sentinel just makes it explicit and turns a silent fallback into a hard error.

### Scope Overrides

`--org` and `--project` are global flags available on every command. They override the org/project from the active profile or env vars for that invocation only. Account and token are always fixed by the profile or env vars — they cannot be overridden per-command.

```
harness pipeline list --org myorg --project myproject
harness pipeline list --profile staging --project other-project
```

### Profile Mode

Credentials are stored across two files in `~/.harness/`. Primary use case is interactive local development.

#### Supplying a profile's token from the environment

For PAT/SAT profiles, `HARNESS_PROFILE_<NAME>_API_KEY` overrides the token in the credentials file. `<NAME>` is the profile name uppercased with every non-alphanumeric character replaced by `_` (`my-prod` → `HARNESS_PROFILE_MY_PROD_API_KEY`). Everything else (URL, account, org, project) still comes from the config file. This lets users on a shared machine bring their own key, and lets CI ship a config without writing credentials to disk. Pair it with `harness auth logout --credentials-only`. Names that differ only by case or `-` vs `_` map to the same variable, so `auth login` warns (and asks to confirm on a terminal) when a new profile name would share its variable with an existing PAT/SAT profile. SSO profiles do not use this variable. `auth status` shows a `TokenSource` row when it is in effect.

### Env Var Mode

When `HARNESS_API_KEY` is set (and `--profile` is not), env var mode is active. No config file is read.

Required:

- `HARNESS_API_KEY` — PAT token
- `HARNESS_ACCOUNT` — Harness account identifier (inferred from token if not set)

Optional:

- `HARNESS_API_URL` — defaults to `https://app.harness.io` (override for self-hosted)
- `HARNESS_ORG` — org context
- `HARNESS_PROJECT` — project context
- `HARNESS_REGISTRY_URL` — defaults to `https://pkg.harness.io` (override for self-hosted)

### Pipeline Mode

Active whenever `HARNESS_PIPELINE_ID` is set — i.e. the command is running inside a Harness pipeline step — and no `--profile`/`HARNESS_PROFILE` names a real profile. No config file is read and there is no PAT to validate; credentials come from the pipeline runtime's env vars.

Required:

- `HARNESS_PIPELINE_ID` — presence alone triggers pipeline mode
- `HARNESS_ACCOUNT_ID`, `HARNESS_ORG_ID`, `HARNESS_PROJECT_ID` — fixed scope for the run; `--org`/`--project` are rejected in this mode since scope can't be overridden

Pipeline mode is infra-agnostic: it reads whatever `HARNESS_INFRA` happens to be, but doesn't gate on its value. If the token/URL vars a command's `pipeline_auth` block names aren't actually injected on a given infra, resolution fails with the normal "`<var>` is required in pipeline mode" error rather than an infra-specific one.

Only commands whose spec declares a `pipeline_auth` block participate — for everything else pipeline mode is not applicable and auth falls through to profile/env var resolution as usual. Check `harness auth status` to see pipeline scope at a glance.

### SSO Mode

Sign in through your browser instead of creating a token:

```
harness auth login --sso
```

When you run `harness auth login` interactively, "Login with SSO" is also one of the options in the menu; picking it does the same thing as `--sso`.

**How it works:** the CLI opens your browser at `id.harness.io`, where you sign in and, if you belong to several accounts, choose which one to log into. When the browser login completes, the CLI discovers the registry URL from `GET /gateway/har/api/v3/system/info` using the new SSO identity and saves it as that profile's `registry_url`. If discovery fails, returns malformed data, or omits the registry URL, login still succeeds and prints a sanitized warning (run with `--debug` to see the cause). It keeps the `registry_url` already saved for the same account and application URL, and otherwise saves none: HAR commands then look the host up when they run, and the Docker credential helper asks you to log in again. Your Harness account must be enabled for SSO access.

**Limitations:**

- **SaaS only.** Login goes through `id.harness.io`, so SSO does not work with self-managed (SMP) installs. Use a PAT/SAT instead.
- **Needs a local browser.** The CLI must stay running until the browser login finishes (don't `Ctrl-C` it), and the browser must be on the same machine. SSO login does not work from a remote machine, e.g. over SSH.
- **Saved profiles only.** There is no env var equivalent. For CI, use `HARNESS_API_KEY`.

**Using SSO with AI agents:** on your own machine, a coding agent (e.g. Claude Code) that finds the CLI not logged in can run `harness auth login --sso` itself. Agents can't drive the interactive menu, so they need the `--sso` flag. A browser window opens for you to sign in, and the agent carries on once you finish. This doesn't work for cloud sessions, VMs, or SSH sessions (see limitations above); use `HARNESS_API_KEY` there.

**Sessions:** tokens are short-lived and refreshed automatically. If your session eventually expires, re-run `harness auth login --sso`. Check your session with `harness auth sso_status`; force a refresh with `harness auth sso_refresh`.

### Docker credential helper (SSO)

`harness install cli` installs or refreshes `docker-credential-harness` next to the installed `harness` binary. This happens for new installs, upgrades, already-current installs, and `--core-only`; the default directory and a custom `--install-dir` are both supported. The `install.sh` and `install.ps1` scripts create it too, and the Homebrew cask links `docker-credential-harness` to the `harness` binary. A `--core-only` upgrade from a release that predates the helper creates it on the next `harness install cli`. Unix installs use a small shell launcher. Windows installs use `docker-credential-harness.exe`, a directly executable hard link to the adjacent `harness.exe` that dispatches by executable name, so Docker can start it without a command interpreter, batch script, or second physical binary. The two directory entries reference the same underlying binary and require a filesystem with hard-link support. The installer stages and atomically renames the replacement link whenever it refreshes the helper, including after the staged binary replacement performed by an upgrade; link or rename failures preserve any previously working helper and clean the new staging artifact. Unsupported hard links produce an error rather than a copied-binary fallback. Both forms preserve the credential protocol's operation, standard input, standard output, and exit status. `--check` remains read-only. Installation never edits Docker's configuration file.

After signing in with SSO and installing the helper, register it for the selected profile's registry host:

```sh
harness configure registry:docker
```

This HAR plugin command takes no registry ID. It resolves the active profile with the normal CLI precedence, reads that profile's explicitly saved `registry_url` normalizes the host for Docker, and writes it to `$DOCKER_CONFIG/config.json` when `DOCKER_CONFIG` is nonempty, or `~/.docker/config.json` otherwise, matching Docker's config-directory selection. It does not call `system/info` or substitute an implicit production registry. A legacy profile with no saved URL, or an unusable saved URL, fails with a profile-specific `harness --profile <name> auth login --sso --overwrite` recovery command.

Ensure `docker-credential-harness` is available on Docker's `PATH`; the install directory must be on `PATH` in the environment where Docker runs. Before changing an existing Docker config, the command copies its exact contents to a new, non-overwriting `~/.harness/docker-config-backup-<timestamp>` file. It preserves unrelated top-level fields, `auths`, other `credHelpers`, JSON values, and the original config file mode, while replacing only the selected host's stale entry. Running it again when the entry is already correct does not rewrite the config or create another backup. Missing config files and the selected config parent are created with restrictive permissions. Malformed JSON, a non-object config or `credHelpers` value, duplicate keys, and non-string helper entries fail before backup or mutation.

The manual alternative is to merge the following entry into `$DOCKER_CONFIG/config.json` when `DOCKER_CONFIG` is nonempty, or `~/.docker/config.json` otherwise, replacing the example host with the normalized host from the selected profile's saved `registry_url` (without a scheme and with an explicit nondefault port when required):

```json
{
  "credHelpers": {
    "registry.example.com": "harness"
  }
}
```

Preserve any existing fields when editing manually. The explicit configure command is the only new Docker-config writer; installing or upgrading the CLI never edits Docker config.

The public protocol entry point is:

```sh
harness auth docker-helper get    # read one registry host from stdin
harness auth docker-helper store  # no-op
harness auth docker-helper erase  # no-op
harness auth docker-helper list   # list the configured registry and helper username, never a secret
```

For `get`, a matching host produces only the Docker credential JSON object on stdout:

```json
{"ServerURL":"registry.example.com","Username":"_harness_sso_token","Secret":"<sso-access-token>"}
```

Diagnostics and failures go to stderr with a nonzero exit status. Expiring access tokens are refreshed through the same policy and credential persistence used by other CLI commands. `store` and `erase` do not save or delete anything because the existing Harness SSO credential store remains authoritative.

**Profile selection:** the helper and `configure registry:docker` use normal CLI profile resolution: `--profile`, then `HARNESS_PROFILE`, then the default resolution. Docker runs the helper without `--profile`, so to use a non-default profile, set `HARNESS_PROFILE` in the environment where Docker runs; `configure registry:docker` warns when the helper would otherwise pick a different profile. The selected credentials must come from a saved SSO profile with an explicitly saved `registry_url`. SSO login discovers and saves this value; the helper reads the saved value and does not call `system/info` on each request. An SSO profile with no `registry_url` (a legacy profile, or one whose discovery failed) fails with a profile-aware reauthentication hint instead of substituting `https://pkg.harness.io` or sending credentials to a default host. PAT/SAT profiles, `HARNESS_API_KEY` environment auth, and pipeline auth are rejected; there is no PAT or service-token fallback. If login or refresh fails, use the selected profile named in the error, for example `harness --profile <name> auth login --sso --overwrite`.

**Host restrictions:** Docker may send the host with or without an `http(s)` scheme. The helper compares the normalized hostname and numeric effective port with the active profile's `registry_url`; explicit default ports and equivalent numeric spellings with leading zeroes are equivalent, and URL paths do not change registry host identity. An explicit scheme must match the profile scheme, so plaintext HTTP cannot obtain credentials for an HTTPS profile even when it names the same host and port. User information, nonempty query strings, fragments, multiple hosts, lookalike hosts, and unexpected ports are not accepted. IPv6 hosts are normalized with brackets when required. An unknown or rejected host returns Docker's standard `credentials not found in native keychain` error, and no token is emitted or refreshed for that request.

A missing, malformed, typed-invalid, or otherwise unusable profile fails closed with the same standard not-found message and no token refresh. As Docker's credential-helper protocol requires, that message is written to stdout with a non-zero exit, so Docker carries on without credentials. This narrow malformed-configuration tolerance applies only to an actual direct or multicall-helper `auth docker-helper` invocation; unaffected commands retain their strict configuration errors.

**Environment issuer trust:** the Artifact Registry environment must trust the issuer of the CLI's SSO access token. SSO discovery starts at the published `id.harness.io` authorization server by default. QA and other separately configured environments must establish trust for their actual issuer; when `HARNESS_SSO_AUTH_SERVER_URL` is used, its discovered issuer must match the issuer trusted by that registry. The helper does not translate tokens between issuers or environments.

**Troubleshooting:**

- `exec: "docker-credential-harness": executable file not found`: put the CLI install directory on Docker's `PATH`, then rerun `harness install cli --core-only` to refresh the launcher. Homebrew installs get the helper from the cask: run `brew upgrade --cask harness/tap/harness-cli`.
- `credentials not found in native keychain`: check that Docker's configured registry hostname and port exactly match the active profile's `registry_url`, and check the selected profile with `harness auth status`.
- `has no saved registry_url`: reauthenticate with the profile-aware SSO overwrite command in the error so the discovered URL can be saved. If your environment's `system/info` never returns one, set `registry_url` for the profile in `~/.harness/config.yaml`; the helper never uses the implicit production registry default for SSO credentials.
- SSO-only, expired-session, or refresh errors: sign in again with the profile-aware command in the error. The helper intentionally does not use a PAT/SAT.
- Empty or malformed protocol input: invoke `get` with exactly one registry host on stdin, not a credential JSON document. Only `store` receives Docker's credential JSON, and it intentionally ignores it.

**OCI client coverage:** local verification covers the helper protocol and Docker configuration; it does not claim remote Docker push/pull, Windows Docker runtime, Helm OCI, or generic OCI-client verification. Helm and other OCI clients have their own credential discovery behavior and may require explicit Docker credential-helper wiring or separate registry authentication configuration. Installing this launcher alone does not establish their compatibility.

---

## Config Files

Credentials are split across two files for security — profile metadata is separate from tokens.

**`~/.harness/config.yaml`** (permissions `0600`) — profile metadata, no tokens:

```yaml
profiles:
  default:
    api_url: https://app.harness.io
    account_id: AccountID
    org_id: myorg
    project_id: myproject
    registry_url: https://pkg.harness.io

  staging:
    api_url: https://staging.harness.io
    account_id: AccountID
    org_id: myorg
    project_id: myproject
    registry_url: https://pkg.harness.io
```

`org_id`, `project_id`, and `registry_url` are omitted from the file when not set (`omitempty`).

**`~/.harness/credentials`** (permissions `0600`) — tokens only, in a minimal TOML-like format:

```toml
[default]
token = "pat.AccountID.xxx.yyy"

[staging]
token = "pat.AccountID.aaa.bbb"
```

Both files live in `~/.harness/` which is created with `0700` permissions. No "active profile" field exists in either file — the active profile is always resolved at runtime per the rules above.

---

## Token Format

Four token types are supported:

- **PAT** (Personal Access Token) — `pat.{AccountID}.{tokenID}.{secret}`
- **SAT** (Service Account Token) — `sat.{AccountID}.{tokenID}.{secret}`
- **ST** (Scoped Token) — `st.{AccountID}.{tokenID}.{secret}`. A PAT or SAT narrowed to an explicit set of permissions; its effective access is the intersection of those permissions and its parent's.
- **SSO token** — a JWT (JSON Web Token) issued when you log in with `harness auth login --sso`. It is short-lived and refreshed automatically (see [SSO Mode](#sso-mode)).

PATs, SATs and STs follow the same 4-segment dot-separated format. The account ID is extracted from the token at login and stored explicitly in `config.yaml` — it is not re-parsed at runtime.

### SAT tokens and scope

SATs are often scoped to specific resources and may not have permission to list organizations or projects. If `auth login` is run with a SAT, the org/project picker in the interactive wizard may fail. In that case, set scope manually after login:

```
harness auth login --api-token sat.xxx.yyy.zzz --overwrite
harness auth setscope --org myorg --project myproject
```

`auth status` handles SATs differently: instead of calling `GET /ng/api/user/currentUser`, it calls `POST /ng/api/token/validate` and shows the service account identity. 403 responses on the Account/Org/Project checks are shown as warnings (not errors) since the SA may have resource-level access without enumeration permissions.

`auth login` validates SATs the same way. PATs are verified with `GET /ng/api/accounts/{accountID}`, but that endpoint needs account-view permission, which service accounts are rarely granted — so for SATs login calls `POST /ng/api/token/validate` instead. A 403 from that endpoint means the service account is disabled or has no access to the account at all; `--no-validate` writes the profile without the check.

### Scoped tokens

Scoped tokens (`st.`) hold only the permissions listed when they were created, so account, org and project lookups usually return 403 or an empty list even though the token works for the resources it was granted. The CLI treats them like SATs for validation: `auth login` calls `POST /ng/api/token/validate`, and 403s on the `auth status` Account/Org/Project checks show as warnings. `auth status` reports the token type as `ST`. Set the default scope with `harness auth setscope` if the wizard's org/project picker is empty. Requests the token isn't permitted to make fail with the API's own permission error.

---

## Commands

All auth commands are under `harness auth`. They all set `no_auth: true` — they do not require prior authentication.

### `harness auth login`

Saves credentials to a profile. Writes to both `~/.harness/config.yaml` and `~/.harness/credentials`.

```
harness auth login
harness auth login --profile staging
harness auth login --api-url https://staging.harness.io --api-token pat.xxx.yyy.zzz --overwrite
harness auth login --sso
```

**Flags:**

| Flag | Description |
|---|---|
| `--profile` | Global flag — selects which profile to write (default: `"default"`). Must match `^[a-zA-Z0-9][a-zA-Z0-9_-]{0,63}$`. |
| `--api-url` | Harness API base URL (default: `https://app.harness.io`) |
| `--api-token` | PAT, SAT or scoped token. Required in non-interactive mode. |
| `--account` | Account ID. Inferred from token if not provided; must match token if provided. |
| `--org` | Default org ID to store in profile |
| `--project` | Default project ID to store in profile |
| `--overwrite` | Overwrite existing profile without prompting |
| `--no-validate` | Skip token validation against the API |
| `--sso` | Log in through the browser instead of a token. Cannot be combined with `--api-url` or `--api-token`. |
| `--force-save` | With `--sso`, save the profile even if the org/project picker fails |

**Interactive flow** (stdin and stdout are TTYs and `--api-url` or `--api-token` is not provided):

Runs a bubbletea TUI wizard. If the profile already exists and `--overwrite` is not passed, prompts to confirm overwrite before launching the wizard. The wizard handles URL entry, PAT entry, validation, and org/project pickers. The URL picker also offers "Login with SSO" (same as `--sso`, see [SSO Mode](#sso-mode)).

**Non-interactive flow** (all required values provided via flags, or not a TTY):

If the profile already exists, `--overwrite` is required (errors otherwise). Validates the PAT format, then verifies the token (skipped with `--no-validate`): `GET /ng/api/accounts/{accountID}` for PATs, `POST /ng/api/token/validate` for SATs and scoped tokens. PAT/SAT and SSO login attempt to fetch `registry_url` from `GET /gateway/har/api/v3/system/info`. PAT/SAT login retains its warning-and-continue behavior with an empty value if discovery fails. SSO login does the same, except that it keeps a value already saved for the same account and application URL; the helper consumes the saved value without rediscovery.

After writing, runs `auth status` to display the result.

### `harness auth logout`

Removes a profile from both config files.

```
harness auth logout
harness auth logout --profile staging
harness auth logout --profile staging --credentials-only
```

Defaults to the `"default"` profile. With `--credentials-only`, only the stored credentials are removed and the profile stays in the config file, so a token can be supplied via `HARNESS_PROFILE_<NAME>_API_KEY` instead (see [Profile Mode](#profile-mode)).

### `harness auth status`

Shows current auth context and validates credentials against the API. Returns non-zero on any failure.

```
harness auth status
harness auth status --profile staging
harness auth status --format json
```

Performs these checks in sequence (stops on first failure):

1. **Profile** — loads credentials from config/credentials files
2. **API** — TCP dial to port 443 on the API host
3. **User** — PAT format check, then `GET /ng/api/user/currentUser` (shows email and UUID on success)
4. **Account** — `GET /ng/api/accounts/{accountID}` (shows account name on success)
5. **Org** — `GET /ng/api/organizations/{orgID}` (skipped if org not set; shows org name on success)
6. **Project** — `GET /ng/api/projects/{projectID}` (skipped if project not set; shows project name on success)

Token is never printed. Supports `--format json` for structured output.

### `harness auth sso_status` / `harness auth sso_refresh`

For SSO profiles only.

```
harness auth sso_status    # show when your SSO session expires
harness auth sso_refresh   # refresh your SSO session now
```

Commands refresh your session automatically, so you rarely need `sso_refresh`.

### `harness auth docker-helper`

Implements Docker's `get`, `store`, `erase`, and `list` credential-helper operations for a saved SSO profile. See [Docker credential helper (SSO)](#docker-credential-helper-sso) for installation, host matching, and troubleshooting.

### `harness auth profiles`

Lists all profiles in the config file.

```
harness auth profiles
harness auth profiles --search staging
```

`--search` filters by substring match on profile name.

### `harness auth setscope`

Sets the default org and/or project on a profile.

```
harness auth setscope --org myorg --project myproject
harness auth setscope --profile staging --org otherorg
harness auth setscope   # interactive picker if both --org and --project are omitted
```

When neither `--org` nor `--project` is provided and stdin/stdout are TTYs, launches an interactive org/project picker. Errors if nothing to set in non-interactive mode. After updating, runs `auth status` to display the result.

### `harness auth env`

Prints env vars for the current auth context (includes auth tokens). Useful for scripting.

```
harness auth env
harness auth env --profile staging
harness auth env --export   # prefix each line with "export "
```

Always outputs `HARNESS_API_KEY`, `HARNESS_ACCOUNT`, `HARNESS_API_URL`. For SSO profiles, `HARNESS_API_JWT` is printed instead of `HARNESS_API_KEY`. Outputs `HARNESS_ORG`, `HARNESS_PROJECT`, and `HARNESS_REGISTRY_URL` only when they are set in the resolved profile.

### `harness auth fields`

Prints one field of the active profile, for scripting: `token`, `email`, `user_id`, `user_type`, `api_url`, `account`, `org`, `project`.

```
harness auth fields token
harness auth fields email --profile staging
git config user.email "$(harness auth fields email)"
```

`harness auth token` is shorthand for `harness auth fields token`. Prints the raw value only. `token` is the PAT/SAT, never an SSO JWT (use `auth env` for an SSO token). A missing, unknown or unset field is an error. Does not require org/project to be configured.
