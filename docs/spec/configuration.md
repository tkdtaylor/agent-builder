# Configuration

**Project:** agent-builder
**Last updated:** 2026-12-30 (task 197: AGENT_BUILDER_INTAKE documented, retired srt deployment row removed, and grammars reconciled)

Every knob the system exposes — env vars, config files, runtime parameters, deployment settings. Each entry is a public contract: changes to defaults or accepted values are observable.

Not in this file:
- What gets configured (the behaviors live in [behaviors.md](behaviors.md))
- How values get into the process (the parsing is in code; the *contract* is here)

---

## Configuration files

### File: `containment/execution-box/Containerfile`

- **Location:** `containment/execution-box/Containerfile`
- **Format:** OCI image build file consumed by Podman
- **Required vs optional:** required for the execution-box launcher
- **Reload behavior:** read when `containment/execution-box/run.sh` builds the local execution-box image

The image supplies the Go toolchain, `/work`, `/scratch`, and the in-box probe binary. Runtime security and quota settings live in the launcher, not in the image file, because they are host/container run arguments.

### File: `containment/execution-box/gate-toolchain.manifest`

- **Location:** `containment/execution-box/gate-toolchain.manifest`
- **Format:** plain UTF-8 key/value manifest
- **Required vs optional:** required documentation for the execution-box Gate toolchain contract
- **Reload behavior:** read by contributors/operators as the version/source contract; runtime validation is performed by `containment/execution-box/run.sh`

The manifest records that `go` and `gofmt` are supplied by the execution-box base image. The production Gate scanner/linter tools, `golangci-lint`, `dep-scan`, and `code-scanner`, are supplied by a read-only artifact directory mounted at `/opt/agent-builder/gate-tools`. Those mounted artifacts are version-reported rather than fetched during task execution: `containment/execution-box/run.sh --print-toolchain-plan` validates the host-side directory and prints each mounted executable path plus the first `--version` line when available, and `--probe` repeats path/version reporting from inside the box.

The default host-side artifact directory is `containment/execution-box/gate-tools`; override it with `EXEC_BOX_GATE_TOOLS` or `--gate-tools`. The directory must contain executable files named exactly `golangci-lint`, `dep-scan`, and `code-scanner`. Missing directories or missing executables fail closed before Podman starts. The workload container mounts the directory read-only and prepends it to `PATH`, so the Gate does not need broad network egress to fetch tools during task execution.

### File: `containment/execution-box/egress.allowlist`

- **Location:** `containment/execution-box/egress.allowlist`
- **Format:** plain UTF-8 text; one exact hostname plus explicit TCP port per non-comment line, followed by an inline `#` justification comment
- **Required vs optional:** required by the execution-box launcher; override with `EXEC_BOX_EGRESS_ALLOWLIST` or `--egress-allowlist`
- **Reload behavior:** read and validated on every `containment/execution-box/run.sh` invocation before Podman is required

Example:

```text
api.github.com:443 # GitHub API for branch and PR automation
```

Rules:

- Blank lines and lines beginning with `#` are ignored.
- Hostnames are exact matches after lowercase normalization. Wildcards, IP literals, CIDR blocks, URL schemes, paths, and query strings are not accepted by this bootstrap contract.
- Ports are mandatory decimal TCP ports from `1` through `65535`.
- Duplicate `host:port` entries are de-duplicated after parsing.
- Empty allowlist means total egress deny.
- Malformed entries fail closed before Podman starts; the launcher exits non-zero and names the bad line.

The launcher resolves allowlisted hostnames to IPv4 addresses before the workload starts, adds only those host records to the workload container, starts an egress sidecar, waits for the sidecar readiness marker, and only then starts the workload. The sidecar installs an nftables output policy with default drop and explicit allow rules for the resolved allowlisted IP-and-port pairs. The workload container keeps `--cap-drop=all`, `--security-opt=no-new-privileges`, and no `CAP_NET_ADMIN`; network-administration authority is isolated to the sidecar.

---

## Environment variables

| Variable | Type | Default | Required | Effect |
|----------|------|---------|----------|--------|
| `EXEC_BOX_IMAGE` | string | `localhost/agent-builder/execution-box:033` | no | Image tag built and run by the execution-box launcher |
| `EXEC_BOX_WORKLOAD` | enum: `agent`, `dev` | `agent` | no | Workload tier used to choose the default OCI runtime: `agent` -> `runsc`, `dev` -> `runc` |
| `EXEC_BOX_RUNTIME` | enum: `runc`, `runsc`, `kata` | workload default | no | OCI runtime passed to Podman `--runtime`; overrides `EXEC_BOX_WORKLOAD` default mapping |
| `EXEC_BOX_GATE_TOOLS` | path | `containment/execution-box/gate-tools` | no | Host artifact directory containing executable `golangci-lint`, `dep-scan`, and `code-scanner`; mounted read-only into the execution-box at `/opt/agent-builder/gate-tools` |
| `EXEC_BOX_CPUS` | number/string accepted by Podman | `2` | no | CPU quota passed as `--cpus` |
| `EXEC_BOX_MEMORY` | size string | `2g` | no | Memory quota passed as `--memory` |
| `EXEC_BOX_PIDS_LIMIT` | integer | `256` | no | PID quota passed as `--pids-limit` |
| `EXEC_BOX_SCRATCH_SIZE` | size string | `512m` | no | Size of tmpfs mounted at `/scratch` |
| `EXEC_BOX_SHM_SIZE` | size string | `64m` | no | Shared-memory size passed as `--shm-size` |
| `EXEC_BOX_STORAGE_SIZE` | size string | `4G` | no | Per-container writable-layer disk quota passed as `--storage-opt size=...` when the host backing filesystem supports overlay size enforcement (XFS). On non-XFS hosts the flag is omitted and a `WARNING` is emitted to stderr naming the degraded control. An empty string disables the quota without a warning (operator opt-out). Detection may be overridden for tests via `EXEC_BOX_STORAGE_QUOTA_SUPPORTED=0|1`. |
| `EXEC_BOX_STORAGE_QUOTA_SUPPORTED` | `0` or `1` | unset (auto-detect) | no | Testability seam: when set to `1`, forces the enforcement path (`--storage-opt size=...` is applied); when set to `0`, forces the graceful-degrade path (flag omitted, WARNING emitted if `EXEC_BOX_STORAGE_SIZE` is non-empty). When unset, the launcher detects enforceability via `podman info` and `stat`. Never set in production. |
| `EXEC_BOX_EGRESS_ALLOWLIST` | path | `containment/execution-box/egress.allowlist` | no | Plain-text egress allowlist consumed by the execution-box launcher |
| `EXEC_BOX_EGRESS_PROBE_ALLOW_HOST` | `host:port` | `api.github.com:443` | no | Allowlisted probe target expected to connect during `--egress-probe` |
| `EXEC_BOX_EGRESS_PROBE_DENY_HOST` | `host:port` | `example.com:443` | no | Non-allowlisted probe target expected to be blocked during `--egress-probe` |
| `EXEC_BOX_EGRESS_PROBE_DENY_IP` | `host:port` IP literal | `1.1.1.1:443` | no | Direct-IP probe target expected to be blocked during `--egress-probe` |
| `ANTHROPIC_API_KEY` | secret string | none | no (one of two for cloud entries) | Independently revocable Claude Code CLI credential injected into the subprocess environment for cloud entries. The executor accepts this OR `CLAUDE_CODE_OAUTH_TOKEN` (OAuth token preferred when both are set). NOT injected for local entries — local entries use `ANTHROPIC_AUTH_TOKEN` instead (see below). The executor fails before subprocess start when both this and `CLAUDE_CODE_OAUTH_TOKEN` are absent for cloud entries. |
| `CLAUDE_CODE_OAUTH_TOKEN` | secret string | none | no (one of two for cloud entries); fallback to disk when unset | Subscription OAuth token alternative to `ANTHROPIC_API_KEY`. When set in the process environment, it is preferred over the API key and injected into the subprocess environment for cloud entries. Minted by `claude setup-token` on a Claude Pro/Max subscription. **Disk fallback (task 143, ADR 059):** when the env var is absent AND the `ask --entry claude-oauth` completer path is used, the token is read from `${HOME}/.claude/.credentials.json` (the on-disk Claude subscription login; only `claudeAiOauth.accessToken` is read, never the refresh token). The disk credential is consulted only when both env-var credentials are empty — explicit env tokens are never overridden by disk. Graceful absence: missing/malformed/empty disk file → empty token, no error (backwards-compatible fallback for hosts without on-disk login). Never injected for local entries (empty `SecretRef`). The executor fails before subprocess start when both the env token and the disk token are absent for cloud entries and no API key is set. |
| `ANTHROPIC_AUTH_TOKEN` | secret string | none | no (local entries only) | Gateway/proxy bearer-token passed to Claude Code CLI in local/translation-proxy mode (when `ANTHROPIC_BASE_URL` is set). The CLI does not validate this as a real Anthropic credential; it is passed straight through to the custom endpoint. For local entries, the executor injects a fixed placeholder sentinel `executor.LocalProxyAuthPlaceholder` (value: `"local-proxy-no-auth"`) — NOT the operator's real key — and the translation proxy ignores the value. Only set for local entries; omitted for cloud entries. |
| `ANTHROPIC_BASE_URL` | URL string | none | no (local entries only) | Redirects the Claude Code CLI to a custom endpoint. Set by `executor.ClaudeCLI` to `entry.Endpoint` when the entry has an empty `SecretRef` (local/translation-proxy mode). The translation proxy (LiteLLM, claude-code-router) presents an Anthropic-compatible endpoint over a local OpenAI-API inference server. When set, `ANTHROPIC_AUTH_TOKEN` is injected as the placeholder sentinel (see `ANTHROPIC_AUTH_TOKEN` row for details), `ANTHROPIC_API_KEY` is omitted, and `CLAUDE_CODE_OAUTH_TOKEN` is omitted. |
| `AGENT_BUILDER_REQUIRE_APPROVAL` | boolean string | `true` | no | **`orchestrate` subcommand only** (task 129, ADR 056). Determines whether the orchestrator forces an `AwaitingApproval` checkpoint pause on policy-allowed (`DecisionAllow`) plans. When true (default), allowed plans pause for human approval. When false (lenient false: `"false"`, `"0"`, `"no"`), the orchestrator auto-dispatches the plan immediately on policy allowance. Deny decisions are unaffected. |
| `AGENT_BUILDER_GOAL_ANALYSIS` | enum string | (unset = off) | no | **`orchestrate` subcommand only** (ADR 060). When enabled with `heuristic`, `true`/`1`/`yes`/`on` (case-insensitive), or `llm` (case-insensitive, task 142), the orchestrator analyzes each goal at intake and classifies its **kind** (answer vs coding) and **complexity**. `heuristic` (or any truthy string except `llm`) selects the deterministic rule-based analyzer; `llm` selects the LLM-backed analyzer (fallback to heuristic on parse/invoke error, never breaking intake). A `KindAnswer` goal (a general question, no repo) is **answered over the channel** via the single-shot Completer — routed to a brain at a capability floor derived from complexity — and never dispatched (read-only inference: no worker, gate, branch, spawn-policy, or approval). A `KindCoding` goal follows the existing clarify→plan→gate→approval→dispatch flow. A `KindAnswer` goal is **multi-turn** (ADR 060 §6): after the first reply it lingers in `StateConversing`, and a follow-up `info <goalID> <text>` is answered with the running conversation transcript as context, until `cancel <goalID>` or source EOF ends it. When unset/false (default), every goal is coding (pre-060 behavior). |
| `AGENT_BUILDER_TASK_ROOT` | path | none | yes for `agent-builder run` (coding recipes) | Root containing `docs/plans/roadmap.md` and `docs/tasks/{backlog,active,completed}` for task selection and constrained status writes. Optional at `orchestrate`/`daemon` startup (`runtime.BaseConfigFromEnv`, enforced per dispatched worker only for non-completer recipes when `DispatchedTask` is nil) and optional when `AGENT_BUILDER_RECIPE=general-task` (when set while `AGENT_BUILDER_GOAL_SPEC` is unset, `general-task` loads the selected markdown task file body into `Task.Spec`, task 192). |
| `AGENT_BUILDER_WORKTREE` | path | none | yes for `agent-builder run` (coding recipes) | Target repo worktree passed to coding executors, gates, and containment probes. Optional at `orchestrate`/`daemon` startup (`runtime.BaseConfigFromEnv`, enforced per dispatched coding worker) and optional when `AGENT_BUILDER_RECIPE=general-task` (allocates an ephemeral temporary workspace removed on cleanup when unset, tasks 183, 192). |
| `AGENT_BUILDER_CLAUDE_CLI` | path/name | `claude` | no | Claude Code CLI executable used by default run wiring |
| `AGENT_BUILDER_EXEC_BOX_LAUNCHER` | path/name | `containment/execution-box/run.sh` | no | Podman execution-box launcher invoked by the default run containment adapter (`podman.Runner`). Tests may point this at a fake launcher. |
| `AGENT_BUILDER_RUN_RECORD` | path | disabled | no | Host-side RunRecord NDJSON path for `agent-builder run`; blank disables record writing without disabling dispatch |
| `AGENT_BUILDER_AUDIT_RECORD` | path | disabled | no | Hash-chained audit-trail chain logfile for `agent-builder run`. When set, the supervisor projects each action-class lifecycle event (containment, pick, attempt, verify, publish, escalate, finish) through `audit.BlockSink` into this file (one `audit-trail emit` per event) and Seals it before containment teardown. Blank/absent disables the audit chain without disabling dispatch (mirrors `AGENT_BUILDER_RUN_RECORD`). When set, the `audit-trail` binary must resolve and the path must be writable **before dispatch** - an unresolvable binary or unwritable path is a fail-fast configuration error; auditing is never silently skipped. The file is created/opened at mode `0600` (owner read/write only, task 163) - `requireWritable` also `chmod`s a pre-existing file at this path to `0600` on every dispatch, so a chain file left at the pre-task-163 `0644` by a prior deployment is tightened automatically the next time the audit sink is constructed. |
| `AGENT_BUILDER_AUDIT_BIN` | path/name | `audit-trail` on `$PATH` | no | The `audit-trail` block binary used to produce the audit chain when `AGENT_BUILDER_AUDIT_RECORD` is set. Falls back to resolving `audit-trail` on `$PATH`. Tests may point this at a prebuilt binary. |
| `AGENT_BUILDER_RUN_TIMEOUT` | duration string | none | yes for `agent-builder run` | Explicit supervisor wall-clock timeout and sandbox request timeout for one default run |
| `AGENT_BUILDER_MAX_ATTEMPTS` | non-negative integer | none | yes for `agent-builder run`; optional for `agent-builder orchestrate` | Explicit bounded retry attempt count for the selected task (`agent-builder run`) or for blocked-action reevaluation before human escalation (`agent-builder orchestrate`, ADR 055 seam 4, task 123; note: on the orchestrate path this escalation is Reporter-backed, not task-file-backed) |
| `AGENT_BUILDER_PUBLISH_REMOTE` | string | none | yes for `agent-builder run` (`coding-agent`) | Git remote name or URL used by the branch publisher after Gate success. Optional at `orchestrate`/`daemon` startup (`runtime.BaseConfigFromEnv`, enforced per dispatched `coding-agent` worker) and optional when `AGENT_BUILDER_RECIPE=general-task` (defaults to `artifact://local`, tasks 183, 192). |
| `AGENT_BUILDER_RECIPE` | enum: `coding-agent`, `docs-fix`, `agent-builder-worker`, `general-task` | `coding-agent` | no | Pluggable recipe selector: determines the goal source, gate, and result sink for the run (ADR 041, tasks 076-079, 082, 183, 192). `coding-agent` is the default (solves coding tasks via the Claude CLI, gates via Go tooling); `docs-fix` is the second proof recipe (documentation fixes, gates via markdown linter + code-scanner); `agent-builder-worker` is the code-authoring worker recipe (authors a new Go recipe, gates via code-scanner + dep-scan + generated-gate-existence assertion, requires human approval before generated agent dispatch, emits audit provenance, ADR 042, ADR 047); `general-task` is the non-coding task recipe (solves arbitrary goals via CompleterExecutor, gates on non-empty output artifacts via OutputArtifactGate, records and delivers results via ArtifactResultSink). Importing `internal/runtime` registers all four built-in recipes. Unknown recipe names return an error before sandbox creation. |
| `AGENT_BUILDER_OUTPUT_FILE` | path | unset | no | Optional host destination path where `ArtifactResultSink.Publish` atomically writes `<worktree>/result.md` at mode `0600` when running `general-task` (tasks 183, 192). When set, parent directories are created and `PublishResult.PRURL` records the path alongside `PublishResult.PRID` (the verified artifact content). When unset, `CompleterExecutor` still writes `<worktree>/result.md` (`0600`) for `OutputArtifactGate`, and the verified artifact text is preserved in `PublishResult.PRID`, printed to `stdout` on `run`, and reported over `Reporter` on `orchestrate`/`daemon` before temporary worktree cleanup. |
| `AGENT_BUILDER_GIT_CLI` | path/name | `git` | no | Git executable used by branch publication |
| `AGENT_BUILDER_GH_CLI` | path/name | `gh` | no | GitHub CLI executable used to find or create the PR artifact |
| `AGENT_BUILDER_GIT_TOKEN` | secret string | none | no | Optional token exposed to the publication subprocess as `GIT_TOKEN` and redacted from publisher errors/run records |
| `AGENT_BUILDER_GITHUB_TOKEN` | secret string | none | no | Optional token exposed to the publication subprocess as `GH_TOKEN` and `GITHUB_TOKEN` and redacted from publisher errors/run records |
| `AGENT_BUILDER_EXEC_SANDBOX_BIN` | path/name | unset | no | Path to the exec-sandbox block binary. When set, `execsandbox.Runner` becomes the default containment backend (preferred over the Podman launcher). Tests and local runs may point this at a custom binary; unset disables the block backend entirely. |
| `AGENT_BUILDER_EXEC_SANDBOX_GOROOT` | path | `go env GOROOT` | no | Go toolchain root directory to be forwarded into the block via `FileRead` capability. When unset, discovered via `go env GOROOT`; if neither is available, toolchain forwarding is skipped (base system PATH applies). |
| `AGENT_BUILDER_GATE_TOOLS` | path | `containment/execution-box/gate-tools` | no | Gate toolchain artifacts directory (`golangci-lint`, `dep-scan`, `code-scanner`) to be forwarded into the block via `FileRead` capability and prepended to `PATH`. When unset, defaults to the bundled directory; if that doesn't exist, forwarding is skipped. |
| `AGENT_BUILDER_ROUTER_STATE_PATH` | path | unset (in-memory only) | no | Plain-text (JSON) file the Model Router's per-entry `Usage`/`Availability` quota state is persisted to and loaded from across successive `agent-builder run`/`orchestrate` process invocations (ADR 043, task 162). **When set:** `resolveExecutor` calls `router.LoadState(path)` immediately after constructing the router and before the first `Select` — a missing file (first run; nothing persisted yet) is tolerated, never an error, and never creates the file. A corrupted/malformed file IS a fail-fast `run`/`resolveExecutor` error, before any sandbox creation — the router never silently resets to fresh state on corruption. After the dispatch's `RecordDispatch`/`OnGateFailure` calls complete (inside `supervisor.Run`), `Run` calls `router.SaveState(path)` — this fires regardless of whether the dispatch itself succeeded, since usage was already recorded against the router's in-memory state either way. **When unset (default):** behavior is byte-for-byte identical to pre-task — the router is in-memory only and its quota state resets on every process invocation; no file is ever read or written. |
| `AGENT_BUILDER_VAULT_BIN` | path/name | unset | no | Path to the vault block binary. **When set, vault token brokering is enabled** (ADR 036, task 066): a vault daemon is started for the run, the git/GitHub tokens are registered and resolved to opaque handles, and the handles + socket + `injection_mode="proxy"` are passed to exec-sandbox via `Request.Wiring`. When unset, vault is disabled and the git/GitHub tokens are forwarded via the existing env path (no behavior change). Vault absence is not a startup error. |
| `AGENT_BUILDER_AUDIT_CHECKPOINT_KEY` | path | unset | required when checkpoint enabled | Path to the PEM-encoded Ed25519 private signing key used to produce the checkpoint attestation. **When set, checkpoint creation is enabled** (ADR 037, task 068): after the run succeeds and the audit chain is sealed, `audit-trail checkpoint create` is called with this key to produce a cryptographic attestation of the sealed chain. When unset, checkpoint creation is disabled and the run proceeds unchanged. The file must exist before dispatch — absence is a fail-fast configuration error. Never logged. |
| `AGENT_BUILDER_AUDIT_CHECKPOINT_LOG_ID` | string | unset | required when checkpoint enabled | Stable log identifier passed as `--log-id` to `audit-trail checkpoint create`. Uniquely identifies the audit log being checkpointed (e.g. `prod-agent-builder-<run-id>`). Only consulted when `AGENT_BUILDER_AUDIT_CHECKPOINT_KEY` is set. |
| `AGENT_BUILDER_AUDIT_CHECKPOINT_OUT` | path | unset (stdout) | no | Filesystem path where the checkpoint JSON is written (`--out`). When unset, the checkpoint JSON goes to the `audit-trail` subprocess stdout (not persisted). When set, the parent directory must exist and be writable **before dispatch** — an unwritable directory is a fail-fast configuration error. Only consulted when `AGENT_BUILDER_AUDIT_CHECKPOINT_KEY` is set. |
| `AGENT_BUILDER_AUDIT_CHECKPOINT_PUBLIC_KEY` | path | unset | no | Path to the PEM-encoded Ed25519 public key corresponding to `AGENT_BUILDER_AUDIT_CHECKPOINT_KEY`. Stored in `Config` for use by the `agent-builder verify-checkpoint` subcommand (task 069). Not used by checkpoint creation itself. Only consulted when `AGENT_BUILDER_AUDIT_CHECKPOINT_KEY` is set. |
| `AGENT_BUILDER_VAULT_SOCKET` | path | `${TMPDIR}/agent-builder-vault-<pid>.sock` | no | Unix socket path the vault daemon listens on and that exec-sandbox connects to at injection time. Only consulted when `AGENT_BUILDER_VAULT_BIN` is set. |
| `AGENT_BUILDER_VAULT_STORE_PATH` | path | unset (in-memory) | no | Optional path for vault's persistent encrypted store, passed as `--store-path`. When unset, vault runs in-memory only (secrets do not survive a daemon restart). Only consulted when `AGENT_BUILDER_VAULT_BIN` is set. |
| `AGENT_BUILDER_POLICY_BIN` | path/name | unset | no | Path to the `policy-engine` block binary. **When set, the host-side policy decide gate is enabled** (ADR 038, task 072): a `policy-engine serve --socket <path> --allow <egress-csv>` daemon is started for the run, and `runtime.Run` calls AuthZEN `decide` (subject `agent/agent-builder`, action `run-task`, resource `task/<id>` with `properties.egress_hosts`, `context.risk`) **before** `sandboxBox.Create`. `deny` (and, in task 072, `require_approval`) writes a needs-human status and returns without dispatching — the box never starts. `allow` applies obligations (`tier_select`, `vault_injection_floor`) and proceeds. **Fail-closed:** any decide error (dial, timeout, malformed response, unknown decision) maps to deny. When unset, the gate is skipped entirely and the run proceeds exactly as before (zero regression). A set-but-unresolvable binary is a fail-fast configuration error before dispatch. |
| `AGENT_BUILDER_POLICY_SOCKET` | path | `${TMPDIR}/agent-builder-policy-<pid>.sock` | no | Unix socket path the policy daemon listens on (`--socket`) and that agent-builder connects to for the decide call. Only consulted when `AGENT_BUILDER_POLICY_BIN` is set. |
| `AGENT_BUILDER_POLICY_RISK` | string | `low` | no | Static value sent as `context.risk` in the AuthZEN decide request. Dynamic risk scoring is deferred (ADR 038); this is a fixed per-deployment value. Only consulted when `AGENT_BUILDER_POLICY_BIN` is set. |
| `AGENT_BUILDER_POLICY_ALLOW` | comma-separated strings | unset | no | **`orchestrate` subcommand only** (ADR 055 seam 1, task 122). The optional **deployment base allow** that **narrows** the plan-derived authorization set. On orchestrate the policy daemon is **not** started at assembly time; instead, per admitted plan, the orchestrator derives the plan's resource set — `Plan.AllowedResources()` = `{plan.GoalID} ∪ {recipe names} ∪ {sub-goal task IDs}` (the `spawn-plan` / `spawn-worker` / `run-task` resources) — and launches the daemon with `--allow` set to **`effectiveAllow(plan, base)`**: the plan-derived set when this var is unset/whitespace-only, else the **intersection** of the plan-derived set with this base. The deployment can therefore only **narrow** (drop resources the plan declared), never **widen** (it cannot add a resource the plan did not declare). This is the daemon side of plan-derived authorization: it makes the independent policy engine **allow** exactly the in-plan resources, fixing the prior empty-allowlist denial where every orchestrate spawn returned `Plan denied`. **Fail-closed:** a base disjoint from the plan yields an empty effective set → the daemon is launched with an empty `--allow` → it denies every spawn for that plan. Before any plan is configured there is no daemon and `Decide` is deny. The orchestrator-side plan-derived gate (task 118) and the self-repo bright line remain in force regardless of this var. Only consulted when `AGENT_BUILDER_POLICY_BIN` is set. |
| `AGENT_BUILDER_WORKER_SIGNING_KEY` | path | none | required when the orchestrator↔worker transport is constructed via `worker.NewWorkItemSenderFromEnv` / `worker.LoadSigningKey` | Path to the file holding the orchestrator's Ed25519 signing key (hex-encoded 64-byte `ed25519.PrivateKeySize` private key) for the orchestrator↔worker transport (ADR 048, task 083). The transport signs every dispatched work-item with this key so the worker can verify provenance, and replay-checks every inbound envelope. **Fail-closed at startup (REQ-083-05):** when the variable is unset, or names an absent/unreadable/malformed key file, the transport constructor returns an error satisfying `errors.Is(err, worker.ErrMissingSigningKey)` that names this variable, **before any work-item is dispatched or received** — never at first message receipt. The key bytes are never logged. |
| `AGENT_BUILDER_MEMORY_GUARD_BIN` | path/name | unset | no | Path to the `memory-guard` block binary. **When set, the memory-guard write-gate + delete-verify + read-gate are enabled** (ADR 049 task 084; ADR 065 task 173): orchestrator plan state writes go through `validate_write` (fail-closed on allow=false), deletes go through `verify_delete` (tamper=halt), and reads (`PlanStore.Get`) go through `validate_read` (fail-closed: a denied read returns "not found", never the plan). Since task 173 the plan store is also **durable** (crash-safe on-disk journal), so a plan awaiting approval survives a restart. When unset, the orchestrator degrades gracefully to the in-memory `MemoryPlanStore` (v1) and emits a structured warning log naming this variable. The absence of this variable is never a startup error. A set-but-unresolvable binary surfaces as an error on the first IPC call; a malformed on-disk plan-store state is a fail-loud construction error at assembly time (before goal intake). |
| `AGENT_BUILDER_PLAN_STORE_DIR` | path | `$TMPDIR/agent-builder-planstore` | no | On-disk directory backing the durable, read-gated plan store (ADR 065, task 173), only used when `AGENT_BUILDER_MEMORY_GUARD_BIN` is set. The default lives under the OS temp dir; set this to a persistent path for cross-reboot durability of plans awaiting approval. |
| `AGENT_BUILDER_PLANNER` | enum: `structured`, `llm` | `structured` | no | **`orchestrate` subcommand only** (task 099/100/110, ADR 053). Selects the `Planner` the orchestrator assembles. `structured` (default) wires the rule-based `StructuredPlanner` (no LLM, no executor import). `llm` (live since task 110) wires the LLM-backed `LLMPlanner` (`internal/orchestrator/planner`): the CLI builds a router catalog from `AGENT_BUILDER_REGISTRY_*` env vars (synthetic-default Claude entry when none are configured), wraps `*router.Router.Select` as the `ExecutorResolver`, and closes over `executor.CompleterForEntry` as the `Invoker`. Supported across live brains (`ollama-native`, `claude-cli` via `claude -p`, and `antigravity-cli` via `agy --print`) (ADR 053/059); unsupported or deprecated harnesses (`codex-cli`, `gemini-cli`) fail closed with `ErrSingleShotUnsupported` (ADR 053 §2). The `ExecutorResolver` adapter drops the planner's ctx (router.Select is not context-cancellable today: documented limitation). `internal/orchestrator/planner` never imports `internal/executor` directly (F-014). Any other value is a fail-fast configuration error (the subcommand exits `ExitUsage`). |
| `AGENT_BUILDER_CLARIFIER` | enum: `heuristic`, `llm` | `heuristic` | no | **`orchestrate`/`daemon` subcommands** (task 131). Selects the `Clarifier` the orchestrator assembles. `heuristic` (default) wires the rule-based `HeuristicClarifier` (static regexes). `llm` wires the LLM-backed `LLMClarifier` (`internal/orchestrator/planner`) which uses the same executor catalog and LLM seams (resolver/invoker) as the `LLMPlanner` to analyze specification readiness. Any other value is a fail-fast configuration error. |
| `AGENT_BUILDER_INTAKE` | enum: `""` / interactive, `auto` | `""` (interactive clarification) | no | **`orchestrate`/`daemon` subcommands** (task 128, ADR 056, ADR 058). Controls conversational goal intake when `BeginGoal` receives a coding goal. When unset or any non-`auto` value, intake enters `StateClarifying`, runs the configured `Clarifier`, reports clarifying questions or the ready-to-confirm prompt over `Reporter`, and waits for operator `info`/`confirm` commands. When set to `"auto"`, intake bypasses `StateClarifying` and proceeds immediately to `ConfirmAndPlan` / `ConfirmAndPlanToCompletion` (plan decomposition, policy gate, and approval/dispatch). |
| `AGENT_BUILDER_GOAL_SPEC` | string | unset | no | **`orchestrate` subcommand only** (task 099, generalized in task 113 / ADR 054 §2). When set, the env/stdin `MessageSource` delivers it as the **first** inbound message — a single `MsgNewGoal` whose `Goal.Spec` is this text — before reading any stdin line. The spec text is decomposed by the planner into sub-goals (one `"<recipe>: <text>"` line per sub-goal, or a single free-form line on the default recipe). When unset and stdin carries no input, the subcommand idles (no dispatch). |
| `AGENT_BUILDER_GOAL_ID` | string | `goal` | no | **`orchestrate` subcommand only** (task 099). The `Task.ID`/`GoalID` used as the plan-state and registry key for the `AGENT_BUILDER_GOAL_SPEC` goal. (Bare stdin goal lines auto-assign collision-free IDs `goal-1`, `goal-2`, … — see the stdin command grammar below.) |
| `AGENT_BUILDER_GOAL_REPO` | string | empty | no | **`orchestrate` subcommand only** (task 099). The `Task.Repo` carried into the `AGENT_BUILDER_GOAL_SPEC` goal. |
| `AGENT_BUILDER_MAX_WORKERS` | positive integer | `4` | no | **`orchestrate` subcommand only** (task 112, ADR 054 §1). The **fleet-wide** cap on total live sub-goal workers across all concurrent goals — the load-bearing bound on sandbox/box pressure. Enforced by a shared weighted semaphore acquired **inside** `dispatchPlan`'s per-sub-goal goroutine (`Acquire(1)` before the worker dispatch, deferred `Release(1)` after), so the total number of in-flight workers — summed over M concurrent goals × N sub-goals each — never exceeds this value. A non-integer, empty, or `< 1` value falls back to the default (the bound is a tuning knob, not a security gate, so a malformed value never fails the subcommand). |
| `AGENT_BUILDER_MAX_GOALS` | positive integer | `8` | no | **`orchestrate` subcommand only** (task 112, ADR 054 §1; task 189, ADR 067). The **goal-admission cap** on concurrently active compute actors: excess `new-goal`s park in `Queued` until an active slot frees. Actors parked awaiting human input (`StateClarifying`, `StateConversing`, or `StateAwaitingApproval`) release their active-compute slot while parked and re-acquire a slot before resuming planning or dispatch, so parked approvals cannot deadlock new goal intake. A non-integer, empty, or `< 1` value falls back to the default. |
| `AGENT_BUILDER_GOAL_MAX_ATTEMPTS` | integer `>= 1` | `3` | no | **`orchestrate` subcommand only** (task 169, ADR 065). The **goal-level** re-plan budget: the maximum number of `Handle` attempts `Orchestrator.RunToCompletion` makes before escalating on exhaustion, folding each terminal sub-goal failure back into the goal text and re-planning. Distinct from `AGENT_BUILDER_MAX_ATTEMPTS`, which bounds each sub-goal's own `runtime.Run` retries one layer below. Unlike the lenient concurrency bounds, a non-integer or `< 1` value is a **fail-fast** `ExitUsage` configuration error (the budget is a correctness bound, not a tuning knob). The attempt counter is persisted in the goal's `runstore.Record` when a run journal is configured, so the budget survives a crash mid-loop. |
| `AGENT_BUILDER_APPROVAL_TIMEOUT` | Go duration `> 0` | `1h` | no | **`orchestrate` subcommand only** (task 171, ADR 065; task 189, ADR 067). How long an unresolved sub-goal-level pending approval (task 170) waits before `Orchestrator.SweepApprovalTimeouts` auto-escalates it over the `Reporter` exactly once, driven both on every processed mailbox command and by a periodic background ticker while an actor lingers awaiting approval with zero inbound traffic. Parsed as a Go duration (e.g. `30m`, `2h`); a non-duration, empty, or `<= 0` value falls back to the default (a tuning knob for escalation timing, not a security gate). |
| `AGENT_BUILDER_DAEMON_LOCK` | path | `$TMPDIR/agent-builder-daemon.lock` | no | **`daemon` subcommand only** (task 174, ADR 065). Single-instance lock file. `agent-builder daemon` creates it with `O_CREATE\|O_EXCL` (writing its PID) before starting the control loop; a second concurrent `daemon` against the same path fails fast, non-zero, naming the path, without starting a second loop. Removed on graceful shutdown (SIGINT/SIGTERM) and on any startup-assembly error. No PID-liveness detection: an operator manually clears a stale lock after a hard crash (a documented v1 limitation). |
| `AGENT_BUILDER_SCHEDULE_PATH` | path | unset | no | **`daemon` subcommand only** (tasks 175, 194; ADR 065, ADR 067). A JSON schedule file of recurring/deferred goals the daemon fires without an inbound message. Each entry sets exactly one of `every` (a positive Go duration, e.g. `"1h"`, `"1m"`) or `at` (a daily local wall-clock time `"HH:MM"`), plus a `goal` text: `{"entries":[{"goal":"nightly build","every":"1h"},{"goal":"morning report","at":"03:00"}]}`. At construction (`NewScheduler`), `lastAtDay` is pre-seeded for any daily `at` target whose local wall-clock time has already passed on the startup day (preventing retroactive startup/restart misfires), `at` targets are constructed via DST-safe `time.Date(year, month, day, hour, min, ...)` in the clock's location (avoiding 1-hour shifts on DST transition days), `every` deadlines are phase-anchored to `nextEvery` and driven by a dynamic timer sleeping until the earliest upcoming deadline (eliminating ticker-jitter skipped intervals), and fired entries route through the SAME control-loop goal-intake path as channel-originated goals with a monotonic sequence counter in the task ID (`supervisor.Task{ID:"sched-<i>-<seq>-<RFC3339>", Spec:<goal>}`). When the primary inbound source hits clean EOF (such as `/dev/null` stdin under default `AGENT_BUILDER_INBOUND=env`), `mergedMessageSource` keeps the daemon alive for scheduled ticks until `SIGINT`/`SIGTERM`, and cancelling a derived loop context before `<-scheduler.Done()` prevents shutdown deadlocks on primary source errors. A malformed file (unparseable or non-positive duration, invalid `"HH:MM"`, both/neither of `every`/`at`, empty goal) is a fail-fast `ExitUsage` error before the loop starts. Unset = no scheduler (zero goroutines). |
| `AGENT_BUILDER_RUN_STORE_DIR` | path | unset | no | **`orchestrate`/`daemon` subcommands** (tasks 167, 168, 189, 194; ADR 065, ADR 067). On-disk directory for the durable run journal. When set, the orchestrator persists per-goal run/attempt state (crash-safe append-only JSONL + snapshot) and records `StatusAwaitingApproval` when paused for plan or sub-goal approval. At `daemon` startup, `RehydrateInFlight` fails fast (`ExitGeneric`) on a corrupted journal/store before entering the loop, and `runControlLoop` rehydrates non-terminal records by status without blocking intake: `StatusRunning` records get a mailbox, registry projection, cancel handle, and asynchronous actor running `ResumeFromRecord`; `StatusAwaitingApproval` records (and durable `PlanStore` pending plans) get a mailbox, `StateAwaitingApproval` projection, cancel handle, and lingering approval actor without auto-dispatch; and `StatusNeedsHuman` records project `StateFailed` and emit one operator report without re-executing. Unset = no durable journaling (byte-for-byte pre-task behavior). |
| `AGENT_BUILDER_INBOUND` | enum: `""`, `env`, `telegram` | `""` (same as `env`) | no | **`orchestrate` subcommand only** (tasks 117, 190; ADR 054 §2, ADR 067). Selects the inbound `MessageSource` (and, for `telegram`, the outbound `Reporter`) ahead of `newTransportDispatch`, `reporterStatusWriter`, `orchestrator.New`, and `statusHandler` so every outbound message flows over the active channel. `""` or `"env"` (default) uses the env/stdin line-oriented `MessageSource`. `"telegram"` wires `*telegram.Adapter` as the `MessageSource` alongside `*telegram.ReplyAdapter` (in `envelope` mode) or `*telegram.PlaintextReporter` (in `allowlist`, `pairing`, and `open` modes) sharing one bounded `telegram.GoalCache`; missing required mode-specific `AGENT_BUILDER_TELEGRAM_*` vars fail fast at assembly time. Any other value is a fail-fast `ExitUsage` configuration error. |
| `AGENT_BUILDER_TELEGRAM_BOT_TOKEN` | secret string | none | required when `AGENT_BUILDER_INBOUND=telegram` | Telegram Bot API token. Scrubbed and replaced with `[REDACTED]` on all returned and logged HTTP/URL errors across `telegram.Adapter`, `ReplyAdapter`, `PlaintextReporter`, `PlaintextNotifier`, and `agent-cli send` (task 190). |
| `AGENT_BUILDER_TELEGRAM_BASE_URL` | URL | `https://api.telegram.org` | no | Telegram Bot API base URL. Useful for local stubs in integration tests. |
| `AGENT_BUILDER_TELEGRAM_SIGNING_KEY` | hex string (32 bytes) | none | required when `AGENT_BUILDER_INBOUND=telegram` and `AGENT_BUILDER_TELEGRAM_AUTH_MODE=envelope` (or unset) | Operator Ed25519 public key (hex-encoded, 32 bytes) used by `telegram.Adapter` in `envelope` mode to verify incoming envelope signatures. Optional/unused in `allowlist`, `pairing`, `open`, and `disabled` modes (task 190). |
| `AGENT_BUILDER_TELEGRAM_X25519_PUB` | hex string (32 bytes) | none | required when `AGENT_BUILDER_INBOUND=telegram` and `AGENT_BUILDER_TELEGRAM_AUTH_MODE=envelope` (or unset) | Operator X25519 public key (hex-encoded, 32 bytes) used as the inbound envelope sender's public key for AEAD decryption in `envelope` mode. Optional/unused in keyless modes (task 190). |
| `AGENT_BUILDER_TELEGRAM_ORCH_PRIV` | secret hex string (32 bytes) | none | required when `AGENT_BUILDER_INBOUND=telegram` and `AGENT_BUILDER_TELEGRAM_AUTH_MODE=envelope` (or unset) | Orchestrator X25519 private key (hex-encoded, 32 bytes) used for AEAD decryption/sealing in `envelope` mode. Never logged. Optional/unused in keyless modes (task 190). |
| `AGENT_BUILDER_TELEGRAM_ORCH_ED_PRIV` | secret hex string (64 bytes) | none | required when `AGENT_BUILDER_INBOUND=telegram` and `AGENT_BUILDER_TELEGRAM_AUTH_MODE=envelope` (or unset) | Orchestrator Ed25519 private key (hex-encoded, 64 bytes) used by `telegram.ReplyAdapter` to sign outbound reply envelopes in `envelope` mode. Never logged. Optional/unused in keyless modes (task 190). |
| `AGENT_BUILDER_TELEGRAM_OP_X25519_PUB` | hex string (32 bytes) | none | required when `AGENT_BUILDER_INBOUND=telegram` and `AGENT_BUILDER_TELEGRAM_AUTH_MODE=envelope` (or unset) | Operator X25519 public key (hex-encoded, 32 bytes) used by `telegram.ReplyAdapter` to seal outbound reply envelopes in `envelope` mode. Optional/unused in keyless modes (task 190). |
| `AGENT_BUILDER_TELEGRAM_CHAT_ID` | string | none | required when `AGENT_BUILDER_INBOUND=telegram` and `AGENT_BUILDER_TELEGRAM_AUTH_MODE=envelope` (or unset); optional fallback in plaintext modes | Destination Telegram chat ID for `telegram.ReplyAdapter` in `envelope` mode. In `allowlist`, `pairing`, and `open` modes, `telegram.PlaintextReporter` dynamically routes each goal's replies to its originating `chat_id` and uses `AGENT_BUILDER_TELEGRAM_CHAT_ID` (or `OwnerChatID` in `pairing` mode, then last inbound `chat_id`) as a fallback for fleet broadcasts with no `GoalID` (task 190). |
| `AGENT_BUILDER_TELEGRAM_AUTH_MODE` | enum: `envelope`, `allowlist`, `pairing`, `open`, `disabled` | `envelope` (same as unset) | no | **`orchestrate` subcommand only** (tasks 151, 153, 158, 190; ADR 063, ADR 064, ADR 067). Selects the inbound/outbound Telegram auth mode. Unset or `envelope` verifies and opens inbound envelopes via `envelope.VerifyAndOpen` and seals+signs outbound replies via `telegram.ReplyAdapter` (strong-security default). `disabled` rejects all inbound traffic before any parse/armor. `allowlist`, `pairing`, and `open` assemble without the five Ed25519/X25519 key env vars, route inbound user text through `armor check input --json` (`AGENT_BUILDER_TELEGRAM_ARMOR_BIN` required), and send UTF-8 rune-safe `<= 4096`-rune plaintext replies via `telegram.PlaintextReporter` to each goal's originating `chat_id` while caching `(chatID, result.message_id) -> goalID` for reply-to threading. In `pairing` mode, the owner approves or denies pending senders via the explicit 3-token `pair approve <id>` / `pair deny <id>` commands so bare `approve`/`deny` and `approve <taskID>` remain reserved for plan and sub-goal approvals. `open` accepts plaintext from any sender ID, is reachable only by the exact case-sensitive, whitespace-exact literal `"open"`, and emits a mandatory `WARNING`-prefixed line to stderr naming the risk ("any account that finds the bot can command it"). Every unrecognized or padded/mis-cased non-blank mode string fails fast with `ExitUsage`. |
| `AGENT_BUILDER_TELEGRAM_APPROVED_STORE` | file path | none | required when `AGENT_BUILDER_TELEGRAM_AUTH_MODE` is `allowlist` or `pairing` | **`orchestrate` subcommand only** (tasks 151, 190; ADR 063 Decision 4). Direct path to the persisted, plain-text, `0600` JSON approved-sender store (loaded once at startup; persisted atomically via temp file + `Sync()` + `Close()` + `os.Rename` + `Chmod(0600)` + parent-dir `Sync()` so approvals survive crashes and restarts). Holds only public numeric sender IDs - no keys, no secrets. A blank path is a fail-fast `ExitUsage` error for `allowlist`/`pairing`; `envelope`/`disabled`/`open` ignore it. Missing file is graceful absence; malformed file is a fail-fast `Load` error. In `pairing` mode the owner's `pair approve <id>` adds a sender ID to this store and persists it in-chat. |
| `AGENT_BUILDER_TELEGRAM_APPROVED_IDS` | comma-separated numeric IDs | empty | no | **`orchestrate` subcommand only** (task 151, ADR 063 Decision 4). The static approved-sender list seeded into `AGENT_BUILDER_TELEGRAM_APPROVED_STORE` at startup in `allowlist` mode. Sender IDs are normalized to canonical numeric form (leading zeros / whitespace stripped) on seeding; a non-numeric entry is a fail-fast `ExitUsage` error. Seeding is additive/union and never removes IDs already present in an existing store file. |
| `AGENT_BUILDER_TELEGRAM_OWNER_ID` | numeric sender ID | none | required when `AGENT_BUILDER_TELEGRAM_AUTH_MODE` is `pairing` | **`orchestrate` subcommand only** (tasks 152, 159, 190; ADR 063 Decision 3, ADR 067). The numeric Telegram sender ID of the owner who approves/denies pending senders in `pairing` mode. Only messages whose sender ID equals this value are honored for the 3-token `pair approve <id>` / `pair deny <id>` grammar, which is owner-gated before command-verb routing so a stranger's `pair approve <own-id>` can never self-approve, while non-`pair` messages from the owner (such as `approve` or `approve 183` replying to a plan/sub-goal prompt) pass straight through to `deriveMessage` without touching the approved-sender store. Unset/blank or non-numeric values in `pairing` mode fail fast with `ExitUsage`. The normalized owner ID is auto-seeded into the approved-sender store at startup (task 159). |
| `AGENT_BUILDER_TELEGRAM_POLL_BACKOFF` | Go duration (e.g. `1s`, `500ms`) | `1s` (same as unset/blank/unparseable) | no | **`orchestrate` subcommand only** (task 157). The context-aware wait between the adapter's internal `getUpdates` re-poll attempts - applied when a poll batch yields no deliverable message or after a transport failure, so `Adapter.Next()` neither spins nor hammers a failing endpoint (behavior B-040). Unset, blank, or non-positive/unparseable values fall back to `1s`. |
| `AGENT_BUILDER_TELEGRAM_ARMOR_BIN` | executable path | none | required when `AGENT_BUILDER_TELEGRAM_AUTH_MODE` is `allowlist`, `pairing`, or `open` | **`orchestrate` subcommand only** (tasks 158, 190; ADR 064). Resolves the armor binary wired as the Telegram adapter's `ContentGuard` via `exec.LookPath`. When targeting the real `armor` binary, direct Telegram user messages pass empty `SourceURI` so `armor.ProcessRunner` invokes `armor check input --json` with the message text on stdin rather than `armor check fetched`. An unresolvable configured path fails fast with `ExitUsage`; when unset, `envelope`/`disabled` retain `allowAllContentGuard`, whereas `allowlist`/`pairing`/`open` fail fast with `ExitUsage`. |

**Generating Telegram keypairs (task 148):** Use `agent-cli keygen --keyfile <path>` to generate all four keypairs (operator Ed25519 + X25519, orchestrator Ed25519 + X25519) and emit the seven `AGENT_BUILDER_TELEGRAM_*` env variables. The command writes a `0600` operator keyfile (needed for `agent-cli send` and `agent-cli reply-open`) and prints the env block to stdout for server-side configuration. See [interfaces.md](interfaces.md#agent-cli-operator-telegram-client) for the full CLI signature.

**Operator keyfile structure (task 148):** The `0600`-permissioned JSON keyfile written by `agent-cli keygen` holds operator private keys (Ed25519 + X25519 hex-encoded) and orchestrator public keys (hex-encoded). **Never contains orchestrator private keys**; those remain server-side only. Format:
```json
{
  "OperatorEdPriv": "<hex, 128 chars = 64 bytes>",
  "OperatorXPriv": "<hex, 64 chars = 32 bytes>",
  "OrchEdPub": "<hex, 64 chars = 32 bytes>",
  "OrchXPub": "<hex, 64 chars = 32 bytes>"
}
```

| `VAULT_MASTER_KEY` | secret string (hex) | none | required when vault is enabled and `VAULT_MASTER_KEY_FILE` is unset | 32-byte hex-encoded master key for the vault daemon's encryption. Validated to decode to exactly 32 bytes; an invalid or short key is a fail-fast error. **Never auto-generated** — absence when vault is enabled fails loud (a silent ephemeral key would lose secrets across restarts). Never logged. |
| `VAULT_MASTER_KEY_FILE` | path | none | alternative to `VAULT_MASTER_KEY` | Path to a file containing the hex master key. **Takes precedence over `VAULT_MASTER_KEY`** when both are set. The file contents are read and validated identically to `VAULT_MASTER_KEY`; the key value is never logged. |

### stdin command grammar (`orchestrate`)

When no inbound channel is configured, the `orchestrate` subcommand's inbound seam is
the env/stdin line-oriented `MessageSource` (ADR 054 §2, task 113). It is the
local-first testing seam the operator uses to drive the async control plane without
Telegram. `AGENT_BUILDER_GOAL_SPEC` (if set) is delivered first as a single new goal;
then **one message is parsed per non-blank stdin line** by the following grammar:

| Input line | Message kind | `GoalID` | Payload |
|------------|--------------|----------|---------|
| `<any bare line>` (no known verb) | `MsgNewGoal` | auto-assigned `goal-1`, `goal-2`, ... | `Goal.Spec` = the line |
| `status` | `MsgStatus` | `""` (fleet-wide) | none |
| `status <goalID>` | `MsgStatus` | `<goalID>` | none |
| `info <goalID> <text...>` | `MsgInfo` | `<goalID>` | `Text` = the remaining text |
| `cancel <goalID>` | `MsgCancel` | `<goalID>` | none |
| `confirm <goalID>` | `MsgConfirm` | `<goalID>` | none (`StateClarifying` intake confirmation only) |
| `approve <goalID>` | `MsgApprove` | `<goalID>` | `TaskID: ""` (plan-level approval) |
| `deny <goalID>` | `MsgDeny` | `<goalID>` | `TaskID: ""` (plan-level rejection) |
| `approve <goalID> <taskID>` | `MsgApprove` | `<goalID>` | `TaskID: <taskID>` (sub-goal policy approval) |
| `deny <goalID> <taskID>` | `MsgDeny` | `<goalID>` | `TaskID: <taskID>` (sub-goal policy denial) |

- **EOF / no-more-input** -> the source returns `ok=false`; the control plane drains all in-flight goal actors and the subcommand exits `0`.
- **Malformed control line** (`cancel`/`confirm` with no `<goalID>`, `approve`/`deny` with fewer than 1 or more than 2 arguments, or `info <goalID>` with no text) -> a parse error wrapping `ErrMalformedInput`; the control loop reports it over the Reporter and **continues** reading. A malformed control line is **never** silently accepted as a new goal.
- **Routing** (ADR 054 §2, ADR 067, task 189): `new-goal` spawns a goal actor (register-then-start: the goal's command mailbox and registry entry are created before the actor starts); `status` is answered from the live registry (task 114); `info`/`cancel`/`confirm`/`approve`/`deny` are delivered to the addressed goal's per-goal command mailbox. Any addressed command for an **unknown goalID** yields a graceful "no such goal" report, never a panic, and no mailbox is auto-created for the unknown goal.

### Executor Registry Configuration

The executor registry discovers both custom and well-known entries via `AGENT_BUILDER_REGISTRY_<ID>_ENABLED` environment variables, normalizing `<ID>` (`_` -> `-` lowercase) and sorting enabled entries deterministically by lexicographical entry ID (task 195). Each entry supports the following variables (where `<ID>` is the entry ID in `SCREAMING_SNAKE_CASE`, e.g., `CLAUDE_OAUTH` for `claude-oauth` or `CUSTOM_LOCAL` for `custom-local`):

| Variable | Type | Default | Required (if enabled) | Effect |
|----------|------|---------|------------|--------|
| `AGENT_BUILDER_REGISTRY_<ID>_ENABLED` | strict boolean: `1`/`true`/`yes`/`on` or `0`/`false`/`no`/`off` | (not set = disabled) | no | Case-insensitive trimmed boolean. Truthy (`1`, `true`, `yes`, `on`) loads and registers the entry; falsy (`""`, `0`, `false`, `no`, `off`) skips it; any other value fails validation with a descriptive error naming the variable. |
| `AGENT_BUILDER_REGISTRY_<ID>_HARNESS` | enum: `claude-cli`, `codex-cli`, `gemini-cli`, `antigravity-cli`, `ollama-native` | well-known default if `<ID>` is well-known; none for custom `<ID>` | yes for custom `<ID>`; optional override for well-known `<ID>` | Selects the `registry.HarnessDriver` for this entry. Unknown driver names or missing `_HARNESS` on a custom `<ID>` fail with a descriptive error naming the variable. |
| `AGENT_BUILDER_REGISTRY_<ID>_ENDPOINT` | URL string | none | yes (if enabled) | Base URL the harness points at (cloud API, or a local model translation proxy). Blank values fail with a descriptive error. |
| `AGENT_BUILDER_REGISTRY_<ID>_SECRET_REF` | string | none | yes for API-key cloud entries; **optional (empty) for local and subscription/OAuth entries** | Vault or `AGENT_BUILDER_SECRET_<REF>` secret name to resolve at dispatch time (never the secret itself). An empty `SecretRef` covers two distinct cases. **(1) Local entries** (`ollama-native`, or `claude-cli` pointing at a local/loopback translation proxy such as `local-qwen` or `local`): no cloud auth (`claude-cli` proxy entries inject `ANTHROPIC_AUTH_TOKEN=<placeholder>` and `ANTHROPIC_BASE_URL=<endpoint>`; `ollama-native` talks native HTTP to the endpoint). **(2) Subscription/OAuth *cloud* entries** (`antigravity-cli`, and the deprecated `gemini-cli` subscription mode): authenticate via the CLI's cached OAuth login (`~/.antigravity` / `~/.gemini`) and require no injected key. API-key cloud entries (`codex-cli`, or non-local `claude-cli`) fail with a descriptive error if blank. |
| `AGENT_BUILDER_REGISTRY_<ID>_MODEL` | string | none | yes (if enabled) | Model identifier (e.g., `claude-opus-4-8`, `qwen-7b`). Passed to the harness CLI as `--model <MODEL>` on dispatch: the `claude-cli` executor **and** its single-shot completer honor it (parity with `codex-cli`/`gemini-cli`/`antigravity-cli`, ADR 061); a blank/omitted `MODEL` on a synthetic-default Claude entry omits the flag and uses the CLI's built-in default model. Blank values on a configured registry entry fail with a descriptive error. |
| `AGENT_BUILDER_REGISTRY_<ID>_CAPABILITY_TIER` | non-negative integer (`>= 0`) | none | yes (if enabled) | Ordered capability ranking (higher = stronger). Non-integer or negative values fail with a descriptive error naming the variable. |
| `AGENT_BUILDER_REGISTRY_<ID>_COST_WEIGHT` | non-negative integer (`>= 0`) | none | yes (if enabled) | Relative cost per dispatch (lower = cheaper). Non-integer or negative values fail with a descriptive error naming the variable. |
| `AGENT_BUILDER_REGISTRY_<ID>_BUDGET_LIMIT` | non-negative integer (`>= 0`) | `0` (unlimited) | no | Maximum dispatches over the rolling window. `0` means no cap. Non-integer or negative values fail with a descriptive error naming the variable. When `BUDGET_LIMIT > 0`, `BUDGET_WINDOW` must be strictly positive (`> 0`). |
| `AGENT_BUILDER_REGISTRY_<ID>_BUDGET_WINDOW` | non-negative duration string | `0` (unlimited) | required `> 0` when `BUDGET_LIMIT > 0` | Rolling time window for budget enforcement (e.g., `5h`, `30m`). Non-duration or negative values, or unset/`0s` when `BUDGET_LIMIT > 0`, fail with a descriptive error naming the variable. |

**Well-known entry IDs and their default harnesses (when `_HARNESS` is omitted):**
- `claude-oauth` -> `claude-cli` (Anthropic Claude via OAuth/subscription; single synthetic-default entry, no declared tier)
- `claude-haiku` / `claude-sonnet` / `claude-opus` -> `claude-cli` (per-model Claude entries, ADR 061 - see *Per-model registry entries* below)
- `local` / `local-qwen` -> `claude-cli` (Local model via translation proxy)
- `local-ollama` -> `ollama-native` (Native Ollama executor, no translation proxy)
- `codex` -> `codex-cli` (OpenAI Codex)
- `gemini` -> `gemini-cli` (DEPRECATED 2026-06-18, superseded by `antigravity` per ADR 057; CLI backend shut down)
- `antigravity` -> `antigravity-cli` (Antigravity `agy` CLI via subscription/OAuth; multi-model, the live third brain and successor to `gemini`)
- `agy-gemini-flash` / `agy-gemini-pro` -> `antigravity-cli` (per-Gemini-level `agy` entries, ADR 061 - see *Per-model registry entries* below)

**Example configuration for `claude-oauth`:**
```
AGENT_BUILDER_REGISTRY_CLAUDE_OAUTH_ENABLED=true
AGENT_BUILDER_REGISTRY_CLAUDE_OAUTH_ENDPOINT=https://api.anthropic.com
AGENT_BUILDER_REGISTRY_CLAUDE_OAUTH_SECRET_REF=claude-oauth-token
AGENT_BUILDER_REGISTRY_CLAUDE_OAUTH_MODEL=claude-opus-4-8
AGENT_BUILDER_REGISTRY_CLAUDE_OAUTH_CAPABILITY_TIER=3
AGENT_BUILDER_REGISTRY_CLAUDE_OAUTH_COST_WEIGHT=10
AGENT_BUILDER_REGISTRY_CLAUDE_OAUTH_BUDGET_LIMIT=0
```

**Example configuration for `local-qwen` (translation-proxy seam):**
```
AGENT_BUILDER_REGISTRY_LOCAL_QWEN_ENABLED=true
AGENT_BUILDER_REGISTRY_LOCAL_QWEN_ENDPOINT=http://localhost:8080   # LiteLLM or claude-code-router proxy URL
AGENT_BUILDER_REGISTRY_LOCAL_QWEN_MODEL=qwen2.5-coder-7b-instruct
AGENT_BUILDER_REGISTRY_LOCAL_QWEN_CAPABILITY_TIER=1
AGENT_BUILDER_REGISTRY_LOCAL_QWEN_COST_WEIGHT=1
# SECRET_REF is not set — local entries have no cloud auth
# Budget is not set — local entries are unlimited (Budget.Limit == 0)
```

**Example configuration for `local-ollama` (native executor, no translation proxy):**
```
AGENT_BUILDER_REGISTRY_LOCAL_OLLAMA_ENABLED=true
AGENT_BUILDER_REGISTRY_LOCAL_OLLAMA_HARNESS=ollama-native
AGENT_BUILDER_REGISTRY_LOCAL_OLLAMA_ENDPOINT=http://localhost:11434
AGENT_BUILDER_REGISTRY_LOCAL_OLLAMA_MODEL=qwen3:8b
AGENT_BUILDER_REGISTRY_LOCAL_OLLAMA_CAPABILITY_TIER=1
AGENT_BUILDER_REGISTRY_LOCAL_OLLAMA_COST_WEIGHT=1
# SECRET_REF is not set — local entries have no cloud auth
# Budget is not set — local entries are unlimited (Budget.Limit == 0)
```

**Example configuration for `gemini` (subscription/OAuth mode) — DEPRECATED 2026-06-18 (ADR 057); use the `antigravity` example below instead. Retained for reference only:**
```
AGENT_BUILDER_REGISTRY_GEMINI_ENABLED=true
AGENT_BUILDER_REGISTRY_GEMINI_ENDPOINT=https://gemini.google.com
AGENT_BUILDER_REGISTRY_GEMINI_MODEL=gemini-2.0-flash
AGENT_BUILDER_REGISTRY_GEMINI_CAPABILITY_TIER=2
AGENT_BUILDER_REGISTRY_GEMINI_COST_WEIGHT=2
# SECRET_REF is not set — subscription mode uses cached OAuth login from `gemini` CLI
# Budget is not set — subscription entries are unlimited (Budget.Limit == 0)
```
The `gemini` CLI must be installed and logged in via `gemini auth login` (or `gemini setup-token` for headless authentication) on the operator's system. Credentials are cached in `~/.gemini` and do not need to be injected by the executor.

**Example configuration for `antigravity` (subscription/OAuth mode):**
```
AGENT_BUILDER_REGISTRY_ANTIGRAVITY_ENABLED=true
AGENT_BUILDER_REGISTRY_ANTIGRAVITY_ENDPOINT=https://agy.google.com
AGENT_BUILDER_REGISTRY_ANTIGRAVITY_MODEL=Claude Opus 4.6 (Thinking)
AGENT_BUILDER_REGISTRY_ANTIGRAVITY_CAPABILITY_TIER=3
AGENT_BUILDER_REGISTRY_ANTIGRAVITY_COST_WEIGHT=5
# SECRET_REF is not set — subscription mode uses cached OAuth login from `agy` CLI
# Budget is not set — subscription entries are unlimited (Budget.Limit == 0)
```
The `agy` CLI must be installed and logged in (via Google Sign-In in the terminal or headless token setup) on the operator's system. Credentials are cached in `~/.antigravity` and do not need to be injected by the executor. The model token must match one of the models reported by `agy models` (e.g., "Claude Opus 4.6 (Thinking)", "Gemini 3.5 Flash (High)", "GPT-OSS 120B (Medium)").

**Note:** The native Ollama executor (`ollama-native` harness) requires the model to return structured `tool_calls` via Ollama's `/api/chat` endpoint. As of Ollama 0.17.7, `qwen3:8b` returns parseable `tool_calls`. Other models (e.g., `qwen2.5-coder:7b`) may emit bare JSON without the `<tool_call>` wrapper, preventing tool execution. Consult the Ollama model library documentation for confirmed `tool_calls` support.

### Per-model registry entries (ADR 061)

ADR 061 makes **model level *the* capability tier**: instead of one registry entry per
brain, a deployment registers one entry per model per brain, each with a
`CAPABILITY_TIER`/`COST_WEIGHT` that reflects the model's strength/price, and the
router (ADR 043) picks the cheapest entry that meets a recipe's `MinCapability`. This
is how the project's own Claude Code subagent roles map to models (haiku for
mechanical work, sonnet for review-grade work, opus for deep design/security) — the
same shape, applied to agent-builder's own dispatch.

Every field below is read from `AGENT_BUILDER_REGISTRY_<ID>_*` env vars exactly like
any other entry (see the *Executor Registry Configuration* table above) — the loader
does not hardcode tier/cost/model numbers; the operator sets them.

**Tier↔model convention:**

| Entry ID | Harness | `CAPABILITY_TIER` | `COST_WEIGHT` | `MODEL` (example) |
|----------|---------|---:|---:|---|
| `claude-haiku` | `claude-cli` | 1 | 1 | `claude-haiku-4-5-20251001` |
| `claude-sonnet` | `claude-cli` | 2 | 5 | `claude-sonnet-5` |
| `claude-opus` | `claude-cli` | 3 | 10 | `claude-opus-4-8` |
| `agy-gemini-flash` | `antigravity-cli` | 1 | 1 | `Gemini 3.5 Flash (High)` |
| `agy-gemini-pro` | `antigravity-cli` | 3 | 8 | `Gemini 3 Pro (High)` |

A recipe with `MinCapability=1` routes to `claude-haiku` (or `agy-gemini-flash`) when
enabled; `MinCapability=3` routes to `claude-opus` (or `agy-gemini-pro`). `MODEL` for
the `agy-gemini-*` entries must match a token reported by `agy models` on the deployed
host — the value above is the documented example, not a guaranteed-stable model name.

**Example configuration — all three Claude tiers:**
```
AGENT_BUILDER_REGISTRY_CLAUDE_HAIKU_ENABLED=true
AGENT_BUILDER_REGISTRY_CLAUDE_HAIKU_ENDPOINT=https://api.anthropic.com
AGENT_BUILDER_REGISTRY_CLAUDE_HAIKU_SECRET_REF=claude-oauth-token
AGENT_BUILDER_REGISTRY_CLAUDE_HAIKU_MODEL=claude-haiku-4-5-20251001
AGENT_BUILDER_REGISTRY_CLAUDE_HAIKU_CAPABILITY_TIER=1
AGENT_BUILDER_REGISTRY_CLAUDE_HAIKU_COST_WEIGHT=1

AGENT_BUILDER_REGISTRY_CLAUDE_SONNET_ENABLED=true
AGENT_BUILDER_REGISTRY_CLAUDE_SONNET_ENDPOINT=https://api.anthropic.com
AGENT_BUILDER_REGISTRY_CLAUDE_SONNET_SECRET_REF=claude-oauth-token
AGENT_BUILDER_REGISTRY_CLAUDE_SONNET_MODEL=claude-sonnet-5
AGENT_BUILDER_REGISTRY_CLAUDE_SONNET_CAPABILITY_TIER=2
AGENT_BUILDER_REGISTRY_CLAUDE_SONNET_COST_WEIGHT=5

AGENT_BUILDER_REGISTRY_CLAUDE_OPUS_ENABLED=true
AGENT_BUILDER_REGISTRY_CLAUDE_OPUS_ENDPOINT=https://api.anthropic.com
AGENT_BUILDER_REGISTRY_CLAUDE_OPUS_SECRET_REF=claude-oauth-token
AGENT_BUILDER_REGISTRY_CLAUDE_OPUS_MODEL=claude-opus-4-8
AGENT_BUILDER_REGISTRY_CLAUDE_OPUS_CAPABILITY_TIER=3
AGENT_BUILDER_REGISTRY_CLAUDE_OPUS_COST_WEIGHT=10
# SECRET_REF may reuse the same claude-oauth-token vault entry across all three
# tiers — they share one Claude subscription/OAuth login; only MODEL/TIER/COST differ.
```

**Example configuration — both `agy` Gemini levels:**
```
AGENT_BUILDER_REGISTRY_AGY_GEMINI_FLASH_ENABLED=true
AGENT_BUILDER_REGISTRY_AGY_GEMINI_FLASH_ENDPOINT=https://agy.google.com
AGENT_BUILDER_REGISTRY_AGY_GEMINI_FLASH_MODEL=Gemini 3.5 Flash (High)
AGENT_BUILDER_REGISTRY_AGY_GEMINI_FLASH_CAPABILITY_TIER=1
AGENT_BUILDER_REGISTRY_AGY_GEMINI_FLASH_COST_WEIGHT=1
# SECRET_REF is not set — subscription mode uses cached OAuth login from `agy` CLI

AGENT_BUILDER_REGISTRY_AGY_GEMINI_PRO_ENABLED=true
AGENT_BUILDER_REGISTRY_AGY_GEMINI_PRO_ENDPOINT=https://agy.google.com
AGENT_BUILDER_REGISTRY_AGY_GEMINI_PRO_MODEL=Gemini 3 Pro (High)
AGENT_BUILDER_REGISTRY_AGY_GEMINI_PRO_CAPABILITY_TIER=3
AGENT_BUILDER_REGISTRY_AGY_GEMINI_PRO_COST_WEIGHT=8
# SECRET_REF is not set — subscription mode uses cached OAuth login from `agy` CLI
```

**Recipe `MinCapability` audit (task 145):** `docs-fix` declares `MinCapability=1`
(mechanical markdown-lint fix, no design judgment — base/haiku tier is sufficient) and
`agent-builder-worker` declares `MinCapability=2` (authors a new, gated coding recipe;
a broken commit or missing gate binding is costly, so it asks for the mid/sonnet tier
one step above the mechanical floor). Both values were confirmed correct against ADR
061's tier semantics and left unchanged. The `coding-agent` default recipe, the `ask`
CLI path, and the LLM planner/clarifier/analyzer all declare `MinCapability=1` as their
floor (the cheapest-sufficient default for the base coding and single-shot-answer
paths) — also confirmed correct and left unchanged by this audit.

**Dynamic tier on the `orchestrate` answer path (task 146, ADR 061 §4):** the answer
route (`KindAnswer`) does NOT use a fixed `MinCapability`. The goal analyzer emits a
`CapabilityTier` per goal (heuristic rubric: simple→1, complex→2, design/security→3;
LLM authoritative where valid) and that tier is wired straight into the answer route's
`RoutingSpec.MinCapability` (`answerMinCapability`): a positive tier is used verbatim,
tier 0 (unset/ambiguous) falls back to `answerDefaultMinCapability = 1`. The static
router (ADR 043) then selects the cheapest eligible entry at or above that floor. This
is the only tier→MinCapability resolution on the answer path — there is no parallel
`Complexity→tier` mapping — and it is independent of `SensitivityHint`.

When at least one enabled registry entry is local (`SECRET_REF == ""`) or is a non-Claude cloud entry whose `SECRET_REF` resolves via `AGENT_BUILDER_SECRET_<REF>` (or Vault), the operator does NOT need to export `ANTHROPIC_API_KEY` or `CLAUDE_CODE_OAUTH_TOKEN` in the host environment (task 195). Furthermore, when Claude credentials ARE needed (zero-registry default mode or cloud `claude-cli` entries) and both `ANTHROPIC_API_KEY` and `CLAUDE_CODE_OAUTH_TOKEN` are unset, `runtime.ConfigFromEnv` chains `DiskOAuthSecretSource` (using `HOME` from the injected `getenv`) to fall back to `${HOME}/.claude/.credentials.json` (`claudeAiOauth.accessToken` only, never the refresh token). For local translation-proxy entries, the executor injects the fixed placeholder `executor.LocalProxyAuthPlaceholder` (value: `"local-proxy-no-auth"`) as `ANTHROPIC_AUTH_TOKEN` in the subprocess to satisfy the Claude Code CLI's auth check; the translation proxy ignores the token value. (`ANTHROPIC_AUTH_TOKEN` is required rather than `ANTHROPIC_API_KEY` because the current Claude Code CLI validates `ANTHROPIC_API_KEY` as a real Anthropic credential and rejects a placeholder with `Not logged in`, while `ANTHROPIC_AUTH_TOKEN` is the gateway bearer-token var passed through to `ANTHROPIC_BASE_URL`.) The translation proxy (LiteLLM, claude-code-router) converts Anthropic API requests to the local inference server's OpenAI API. See `registry.TranslationProxySeam` for the named seam constant.

For Gemini and Antigravity subscription entries, the `gemini` and `agy` CLIs use their own authentication (cached OAuth login) and do not require any token injection from the executor.

**Router quota defaults (not configurable via env vars):**
- `router.DefaultCooldown = 5m` — the fallback window applied by `OnRateLimit` when no `Retry-After` header is present. Overridable per-router via `NewWithClock(catalog, clock, cooldown)` in code (tests use small cooldowns; production uses the constant). No env-var override is exposed; the cooldown is a per-deployment code constant.
- Router state-file path (for `SaveState`/`LoadState`): no env-var default is defined. The path is passed explicitly by the caller (runtime wiring — task 095). There is no automatic startup or shutdown state save/load in this task.

**Removed variables** (rejected loudly when set — see ADR 021):
- `AGENT_BUILDER_SANDBOX_RUNTIME` — the Phase 0 `srt` selector for the rented `@anthropic-ai/sandbox-runtime` backend. Containment now runs through the Podman execution-box launcher (`AGENT_BUILDER_EXEC_BOX_LAUNCHER`). If a non-empty value is present, `agent-builder run` fails with a migration error naming the variable rather than silently ignoring it.

**Hook profile env vars** (consumed by `.claude/scripts/`, not the application itself):
- `CLAUDE_HOOK_PROFILE` — `minimal` / `standard` / `strict` (default `standard`)
- `CLAUDE_DISABLED_HOOKS` — comma-separated list of hook names to disable

---

## Runtime flags

The execution-box launcher exposes runtime flags in [interfaces.md](interfaces.md#executable-artifact-execution-box-launcher). The configuration contract for those flags is:

- `--workload agent|dev`: selects the default runtime tier (`agent` -> `runsc`, `dev` -> `runc`).
- `--runtime runc|runsc|kata`: overrides the workload default and passes the selected value to Podman `--runtime`.
- `--gate-tools PATH`: overrides the host artifact directory mounted read-only at `/opt/agent-builder/gate-tools`.
- `--print-runtime-plan`: prints the resolved workload, runtime, and source without requiring Podman.
- `--print-toolchain-plan`: validates and prints the Gate toolchain plan without requiring Podman.

## Runtime parameters

Typed values supplied by callers at construction time rather than parsed from
environment or CLI flags.

| Parameter | Type | Default | Required | Effect |
|-----------|------|---------|----------|--------|
| `loop.RetryPolicy.MaxAttempts` | non-negative integer | none | yes | Bounds Executor attempts for one picked task. `0` means mark `needs-human` immediately without running Executor or Gate; positive values permit exactly that many attempts before exhausted failures escalate. |
| `supervisor.WithRunTimeout` | `time.Duration` | disabled (`0`) | no | Bounds the wall-clock duration of one in-box `Supervisor.Run` loop. Positive values arm a deadline; expiry kills the containment box, tears it down, and records the terminal outcome as `timed-out`. Non-positive values preserve the existing no-timeout dispatch behavior. |
| `supervisor.WithSink` | `audit.Sink` | nil (disabled) | no | Optional typed audit action sink. When set, the supervisor exposes it to the in-box loop through `RunStreams.Audit` for typed action projection and Seals it before containment teardown on both the success and failure paths (the audit-chain analogue of the RunRecord close-before-teardown rule). A nil sink disables audit projection; the run behaves exactly as without it. The supervisor depends only on the `audit.Sink` interface — the concrete `BlockSink` reaches the block over `os/exec`, so no block/executor/LLM/web package enters the supervisor import graph (F-003). |
| `executor.ClaudeCLIConfig.CLIPath` | string | none for explicit config; `NewClaudeCLIFromEnv` uses `claude` | yes for explicit config | Path/name of the Claude Code CLI binary to execute. Blank explicit config fails before subprocess start. Tests may point this at a fake CLI subprocess. |
| `executor.ClaudeCLIConfig.Worktree` | path string | none | yes | Target task worktree used as the Claude CLI subprocess working directory. Blank values fail before subprocess start. |
| `executor.ClaudeCLIConfig.AuthToken` | secret string | none | one of two | `ANTHROPIC_API_KEY` value supplied to the executor. Production callers pass it via `NewClaudeCLIFromEnv`; tests can provide a fake token directly. At least one of `AuthToken` or `OAuthToken` must be non-blank. |
| `executor.ClaudeCLIConfig.OAuthToken` | secret string | none | one of two | `CLAUDE_CODE_OAUTH_TOKEN` value (Claude subscription credential from `claude setup-token`). Preferred over `AuthToken` when both are set; the executor injects exactly one credential into the subprocess. At least one of `AuthToken` or `OAuthToken` must be non-blank. |
| `executor.ClaudeCLIConfig.IngestionPolicy` | `executor.ClaudeIngestionPolicy` | `disabled` | no | Controls Claude-facing web/tool routes. `disabled` denies those events before executor context/tool execution. `reviewed` delegates to `IngestionHarness`. Unknown policy values fail before subprocess start. |
| `executor.ClaudeCLIConfig.IngestionHarness` | `*executorharness.Harness` | nil | yes when `IngestionPolicy == reviewed` | Repo-owned harness that releases Claude-facing web content or tool calls only after broker review. Reviewed policy without a harness fails before subprocess start or web/tool handling. |
| `armor.Config.Command` | argv slice | none | yes when no `armor.Config.Runner` is supplied | External armor-compatible command invoked with JSON stdin/stdout by `armor.ProcessRunner`. Missing or blank command fails closed as a block decision. |
| `armor.Config.Runner` | `armor.Runner` | process runner from `Command` | no | Fakeable invocation seam for tests or service-backed integrations. When nil, the adapter constructs a process runner from `Command`. |
| `armor.Config.Timeout` | `time.Duration` | disabled (`0`) | no | Optional per-candidate armor invocation timeout. Positive values cause timed-out invocations to return a fail-closed block decision. |
| `executorharness.ArmorConfig.Armor` | `armor.Config` | zero value | no | Armor runner/command settings used by `NewArmorGuarded`. Zero value is accepted but fails closed at review time because armor is unavailable. |
| `executorharness.ArmorConfig.BrokerTimeout` | `time.Duration` | disabled (`0`) | no | Optional timeout around the ingestion broker review in the armor-guarded executor harness. Positive values produce fail-closed block decisions on timeout. |
| `executorharness.ArmorConfig.Trace` | `executorharness.TraceRecorder` | nil | no | Optional in-process trace sink for producer-consumer evidence; nil disables trace recording without changing allow/block behavior. |
| `publisher.GitHubCLIConfig.GitPath` | string | `git` | no | Git executable used to push a verified branch to the configured remote. |
| `publisher.GitHubCLIConfig.GHPath` | string | `gh` | no | GitHub CLI executable used to find or create the PR artifact. |
| `publisher.GitHubCLIConfig.Worktree` | path string | none | yes | Target repo worktree used as the command directory for git and GitHub CLI publication. |
| `publisher.GitHubCLIConfig.Remote` | string | none | yes | Git remote name or URL used for `git push`. Blank values fail publication before subprocess start. |
| `publisher.GitHubCLIConfig.GitToken` | secret string | none | no | Optional publication token passed to subprocesses as `GIT_TOKEN` and redacted from surfaced command output. |
| `publisher.GitHubCLIConfig.GitHubToken` | secret string | none | no | Optional publication token passed to subprocesses as `GH_TOKEN` and `GITHUB_TOKEN` and redacted from surfaced command output. |
| `runtime.Config` | struct | none | yes for default `run` | Host-side assembly input for one worker run or control-plane base configuration. Environment variables are parsed into this struct by `runtime.ConfigFromEnv` (single-task `run`) or `runtime.BaseConfigFromEnv` (repo-less `orchestrate` and `daemon` control-plane startup, deferring coding-only path enforcement to per-worker `runtime.Run`, task 192); tests may construct it directly. |

---

## Secrets

Sensitive configuration that lives **outside** the repo. Values are never committed —
only the names and where they come from are documented here.

| Secret | Source | Used for |
|--------|--------|----------|
| `ANTHROPIC_API_KEY` | Host environment or sandbox secret store | Claude Code CLI executor auth (API key alternative). The value must be independently revocable and is injected only as a subprocess environment variable when `CLAUDE_CODE_OAUTH_TOKEN` is absent. The executor does not read arbitrary host-home credential files by default; it runs the CLI with temporary `HOME`, `XDG_CONFIG_HOME`, and `XDG_CACHE_HOME` directories and does not log token values. |
| `CLAUDE_CODE_OAUTH_TOKEN` | Host environment or sandbox secret store | Claude Code CLI executor auth (subscription OAuth token, preferred when both credentials are set). Minted by `claude setup-token` on a Claude Pro/Max subscription. The value is injected only as a subprocess environment variable and is independently revocable from the API key. The executor does not read arbitrary host-home credential files by default. |
| `AGENT_BUILDER_GIT_TOKEN` | Host environment or sandbox secret store | git publication token. Host-side publisher receives it as `GIT_TOKEN` (redacted from publisher errors/run records). When vault is enabled (`AGENT_BUILDER_VAULT_BIN` set), the in-box path is brokered: the token is registered with vault and reaches `api.github.com` only via the egress proxy as `Authorization: Bearer`, never as a plaintext env var inside the box. |
| `AGENT_BUILDER_GITHUB_TOKEN` | Host environment or sandbox secret store | GitHub publication token. Host-side publisher receives it as `GH_TOKEN`/`GITHUB_TOKEN` (redacted from publisher errors/run records). When vault is enabled, the in-box path is brokered through vault's proxy identically to `AGENT_BUILDER_GIT_TOKEN`. |
| `VAULT_MASTER_KEY` / `VAULT_MASTER_KEY_FILE` | Host environment or file | Master encryption key for the vault daemon when vault token brokering is enabled. 32-byte hex; never logged; never auto-generated. See the env-var table above. |

**Token retrieval seam:** the four provider/publication secret values are read through the `secrets.SecretSource` interface (`internal/secrets/`). The default implementation, `EnvSecretSource`, reads directly from `os.Getenv`. The `VaultSecretSource` implementation (ADR 036, task 066) registers the git/GitHub tokens with the vault daemon and holds opaque handles; its `ProviderToken()` returns the raw env provider values unchanged (provider brokering deferred) and its `PublisherTokens()` returns `("","")` because the tokens live in vault.

**Named-provider secret resolution (task 088):** the `SecretSource` interface extends the abstraction with `NamedProviderToken(ref string) (string, error)` to resolve per-entry provider secrets at dispatch time (ADR 043). `EnvSecretSource.NamedProviderToken` derives an env-var name from the `ref` by uppercasing and replacing hyphens with underscores, prefixed with `AGENT_BUILDER_SECRET_` (e.g., `"codex-token"` → `AGENT_BUILDER_SECRET_CODEX_TOKEN`). `VaultSecretSource.NamedProviderToken` resolves the ref through vault's existing put/resolve mechanism, returning an opaque handle (never plaintext). Both implementations return `ErrSecretNotFound` when the secret is absent. This allows each registry entry to hold an independently revocable secret keyed by its `SecretRef` — revoking the Gemini key does not touch the Claude token because each is a distinct vault secret or env var.

**Dependency direction:** `runtime → secrets → vault`; `internal/secrets` imports only `internal/vault` (a sibling leaf), and `internal/vault` imports only the standard library — both verified by `go list -deps` (no import cycle).

**In-box token-brokering posture (ADR 036):** when `AGENT_BUILDER_VAULT_BIN` is set, the git/GitHub tokens are no longer present in the execution box's environment; they are injected by the egress proxy at the `api.github.com` boundary. The provider token (`ANTHROPIC_API_KEY` / `CLAUDE_CODE_OAUTH_TOKEN`) continues to be forwarded into the executor subprocess env — provider-token brokering is deferred pending the proxy-feasibility probe (task 066 TC-066-07). When vault is disabled, all four tokens follow the prior env-forwarding path unchanged.

**Rule:** secrets are never pasted into the chat, never logged, and never written into the repo. The `protect-secrets` hook blocks writes to common credential filenames.

---

## Deployment configuration

| Aspect | Value | Notes |
|--------|-------|-------|
| Container image | `localhost/agent-builder/execution-box:033` by default | Built from `containment/execution-box/Containerfile`; override with `EXEC_BOX_IMAGE` |
| Ports exposed | none | The profile exposes no inbound ports and defaults outbound egress to deny |
| Volumes / mounts | `/work` bind mount from the supplied worktree; `/scratch` tmpfs; `/opt/agent-builder/gate-tools` read-only bind mount from `EXEC_BOX_GATE_TOOLS` / `--gate-tools` | Rootfs is read-only; host home and container-engine sockets are not mounted |
| Resource floor (CPU / RAM / disk) | `2` CPU / `2g` memory / `4G` overlay storage quota (when host supports overlay size enforcement; otherwise no writable-layer disk quota) by default | PID limit `256`, shared memory `64m`, scratch tmpfs `512m` |
| OCI runtime tier | `agent` workload -> `runsc`; `dev` workload -> `runc`; explicit `--runtime` wins | Passed to rootless Podman as `--runtime`; accepted values are `runc`, `runsc`, and future `kata` |
| Runtime user/caps | workload: current non-root host uid/gid through `--userns=keep-id`; `--cap-drop=all`; egress sidecar: rootless namespace with `CAP_NET_ADMIN` only | Network administration is isolated to the trusted sidecar; no workload capability add-backs |
| Egress | default-deny; exact host:port allowlist only | Sidecar installs nftables rules before workload start; workload DNS is disabled except launcher-provided host records for allowlisted destinations |
| exec-sandbox block binary | `exec-sandbox run ...` (resolved via `AGENT_BUILDER_EXEC_SANDBOX_BIN`) | Optional default containment backend (ADR 035, enforced wired by F-008); when unset, `internal/runtime` falls back to the rootless Podman execution-box launcher (`AGENT_BUILDER_EXEC_BOX_LAUNCHER`). The Phase 0 `srt` backend was removed by ADR 021. |
| audit-trail block binary | `audit-trail emit` / `audit-trail verify` (resolved via `AGENT_BUILDER_AUDIT_BIN` or `$PATH`) | Optional external runtime dependency. Required only when `AGENT_BUILDER_AUDIT_RECORD` is set: the shipped `audit-trail` block (`github.com/tkdtaylor/audit-trail`) produces the hash-chained action log over the CLI subprocess seam (`audit.BlockSink`). Resolved and the chain path checked writable before dispatch; absence is a fail-fast config error, never a silent skip. |
| policy-engine block binary | `policy-engine serve --socket <path> --allow <egress-csv>` (resolved via `AGENT_BUILDER_POLICY_BIN` or `$PATH`) | Optional external runtime dependency. Required only when `AGENT_BUILDER_POLICY_BIN` is set: the shipped `policy-engine` block runs as a host-side out-of-process daemon and answers the AuthZEN `decide` call before each `sandboxBox.Create` (ADR 038). The daemon is unreachable from inside the execution box (out-of-process invariant — a compromised in-box agent cannot self-grant). Resolved and the daemon started + ping-confirmed before dispatch; a set-but-unresolvable binary or unreachable daemon is a fail-fast config error. The decide call itself is fail-closed (any error → deny). |

---

## Local model registry entry (task 094 evaluation, re-run June 2026)

For operators who wish to use locally-hosted models (e.g., on-premise deployments, low-bandwidth environments, hardware-constrained hosts, or as the quota-free / privacy-preserving backstop per ADR 043), the following describes the evaluated local model setup.

**Retained local models (two entries):** the host keeps **both** finalists, routed per task by the registry/router (ADR 043; tasks 092/095):
- **Qwen3 8B** (`ollama/qwen3:8b`) — the **generalist** local entry (general reasoning, decomposition, docs, non-code sub-tasks).
- **Qwen2.5-Coder 7B** (`ollama/qwen2.5-coder:7b`) — the **coder** local entry (code generation for the coding recipe).

Both are small (~4.7–5.3 GB), VRAM-resident on 8 GB, and fast; keeping both costs little disk and gives the router a code-vs-general choice. All other benchmarked models were removed.

**Hardware evaluated:** NVIDIA RTX 4060 Laptop (8 GB VRAM), Intel Core Ultra 9 185H, 62 GiB RAM, Ubuntu 26.04 LTS

**Benchmark results (task 094 re-run, 2026-06-27) — warm runs, code + general prompts:**

| Model | Type | Code TTFT | Code TPS | VRAM | Disposition |
|-------|------|-----------|----------|------|-------------|
| **Qwen3 8B** | Generalist (+code) | 8.27s | 44.16 | 5.34 GB | **RETAINED — generalist entry** |
| **Qwen2.5-Coder 7B** | Code-specialized | 3.38s | 52.40 | 4.72 GB | **RETAINED — coder entry** |
| Mistral 7B | General | 1.54s | 53.82 | 4.75 GB | removed |
| Llama3.1 8B | General | 2.39s | 49.78 | 5.19 GB | removed |
| Qwen2.5 14B | General | 7.95s | 11.40 | 7.08 GB | removed (low TPS) |

**Selection rationale:** Among the 7–8B candidates, speed and VRAM are **non-differentiators** (all VRAM-resident, 44–54 TPS, sub-8s TTFT once warm) — the earlier TTFT-based elimination was a cold-load artifact. The choice is therefore about capability, which this speed benchmark does not measure. Rather than force a single pick, both finalists are retained: **Qwen3 8B** for its stronger general reasoning (the system-wide quota-free backstop must be a good generalist) and **Qwen2.5-Coder 7B** for its stronger code ability (the coding reference build). The router selects between them per task. See `docs/plans/sprints/094-local-model-benchmark.md` for full methodology.

> **Routing-between-locals is a follow-up (tasks 092/095).** Both local entries have ~zero cost, so the capability/cost-first router cannot yet distinguish "use the coder for code, the generalist for everything else." Exploiting both entries needs a **specialization/domain dimension** on the entry + `RoutingSpec` (e.g. a `code` vs `general` hint) — flagged for ADR 043's router/recipe tasks.

**Translation proxy:** LiteLLM (`pip install 'litellm[proxy]'`).

**Setup (re-runnable):**

1. Install Ollama (https://ollama.ai/) and pull both models: `ollama pull qwen3:8b && ollama pull qwen2.5-coder:7b`
2. Start Ollama: `ollama serve` (http://localhost:11434)
3. Install + start LiteLLM against the desired model, e.g. the coder:
   ```bash
   litellm --model ollama/qwen2.5-coder:7b --api_base http://localhost:11434 --port 8000 --host 127.0.0.1
   ```
4. Point the Claude harness at the proxy (final wiring is tasks 091/092):
   ```bash
   export ANTHROPIC_BASE_URL="http://localhost:8000"
   export ANTHROPIC_AUTH_TOKEN="sk-local"   # any non-empty value; the local proxy ignores it
   ```

**Validation (task 094, REQ-094-02) — honest status:**
- ✓ LiteLLM proxy exposes the Ollama models over an Anthropic/OpenAI-compatible endpoint; raw `curl` round-trips return valid completions.
- ⚠ **The actual `claude` CLI round-trip against the proxy was NOT confirmed** — the CLI appeared to constrain model names. Whether the Claude *harness* truly drives a local model via the proxy (the core ADR-043 local-entry assumption) **must be proven in task 091** (likely via `ANTHROPIC_MODEL` / model aliasing). Do not treat the harness-via-proxy path as validated until then.

**Future improvements:**
- Task 091 will provide dedicated local-entry registry plumbing (replacing manual env-var config)
- Task 092 will integrate the local entry into routing (allowing fallback to local models)
- Periodic re-evaluation recommended as new models are released (benchmark methodology documented for reproducibility)

---

## Defaults policy

Defaults are safe and bounded. The execution-box profile starts from read-only, non-root, no-new-privileges, dropped workload capabilities, no host-home or container-engine socket mounts, explicit resource quotas, default-deny egress, and the agent workload mapped to `runsc`. Overrides may tune quota sizes, choose a different allowlist file, or select `runc`/`kata` explicitly, but must not weaken the underlying containment guarantees without an ADR.

**Graceful degrade exception (ADR 027):** the per-container writable-layer disk quota (`EXEC_BOX_STORAGE_SIZE` / `--storage-opt size=...`) is applied only when the host's rootless overlay container store is backed by an XFS filesystem with project quotas. On non-XFS hosts (ext4 and others) the quota flag is omitted and a `WARNING` is emitted to stderr naming the degraded control. This is an ADR-justified exception: the disk quota is a secondary anti-DoS bound on the ephemeral writable overlay, not a load-bearing trust-boundary control. The load-bearing controls — egress allowlist, read-only rootfs, `--cap-drop=all`, `--security-opt=no-new-privileges`, gVisor (`runsc`), and the CPU/memory/PID/tmpfs caps — are unaffected. An operator restores full enforcement by moving the rootless container store to an XFS volume; no code change is required.
