# Interfaces

**Project:** agent-builder
**Last updated:** 2026-12-30 (task 197: CLI synopsis, runtime collaborators, and L6 script contracts reconciled)

The system's contact surface: everything that calls into the system, everything the system calls out to, and the public boundaries within the system. Each interface is a stable contract: changes here are breaking changes.

Not in this file:
- What the interfaces *do* (that's in [behaviors.md](behaviors.md))
- What data flows through them (that's in [data-model.md](data-model.md))
- How they're configured (that's in [configuration.md](configuration.md))

---

## Inbound interfaces

The CLI is agent-builder's primary process surface (paired with outbound polling against Telegram Bot API when `AGENT_BUILDER_INBOUND=telegram`). It exposes no inbound listening network port.

### CLI

```
agent-builder <subcommand> [flags] [args]

Subcommands:
  run                         dispatch one supervisor loop
  orchestrate                 drive the Tier-1 orchestrator: goal-intake -> plan -> N workers
  daemon                      run the long-lived control-plane daemon (lock, signals, scheduler, rehydration)
  ask [--entry <id>] <prompt> ask a brain a question (single-shot, non-coding) and print the answer
  version                     print the agent-builder version
  verify <repo>               run the verification gate against a repo
  verify-checkpoint           verify a signed checkpoint against an Ed25519 public key
```

| Subcommand / flag | Type | Default | Effect |
|-------------------|------|---------|--------|
| `run` | subcommand | - | Builds the configured Phase 0 runtime pipeline from environment configuration, selects at most one ready task, dispatches it through the supervisor, and returns `0` when the run completes or idles. Returns `1` when configuration, containment, Executor, Gate, or loop execution fails. |
| `daemon` | subcommand | - | Long-lived control-plane process (tasks 174, 175, 194; ADR 065, ADR 067). Reuses `orchestrate`'s `assembleOrchestrate`/`runControlLoop` with a single-instance lock file (`AGENT_BUILDER_DAEMON_LOCK`, `O_CREATE\|O_EXCL` PID file), graceful `SIGINT`/`SIGTERM` shutdown via a derived cancellable loop context (unblocking idle open stdin pipes and cancelling any active `Scheduler` before waiting on `<-scheduler.Done()`, even when the primary source errors), headless `/dev/null` stdin operation when `AGENT_BUILDER_SCHEDULE_PATH` is set, and non-blocking status-aware startup rehydration (`RehydrateInFlight` failing fast on a corrupted `RunStore`, asynchronous `ResumeFromRecord` actors for `StatusRunning`, lingering approval actors + mailboxes without auto-dispatch for `StatusAwaitingApproval` and durable `PlanStore` pending plans, and parked `StateFailed` projection + operator report for `StatusNeedsHuman`). The lock is removed on every exit path. Every `AGENT_BUILDER_*` env var `orchestrate` reads applies identically. Returns `0` on graceful shutdown, `1` on a lock/assembly/rehydration/loop failure, `2` on usage error. |
| `orchestrate` | subcommand | - | Drives the Tier-1 orchestrator (ADR 042/046/048/049/050). Assembles the orchestrator stack from environment (`NewPlanStoreFromEnv` memory-guard-backed or in-memory + warning, the worker envelope transport with **one shared `ReplayCache` per direction** (083 SEC-001), the planner selected by `AGENT_BUILDER_PLANNER` (`structured` default rule-based `StructuredPlanner`; `llm` LLM-backed `LLMPlanner` via router/registry across live completer brains `ollama-native`, `claude-cli`, and `antigravity-cli`, tasks 110/194, ADR 053/059), the policy client, and **one shared `audit.Sink`** between orchestrator and dispatched workers (ADR 050 §4)), then runs the **async control loop** (ADR 054 §1): a single goroutine reads typed messages from a `supervisor.MessageSource` (the context-aware line-oriented env/stdin source by default; see [configuration.md](configuration.md#stdin-command-grammar-orchestrate) for the grammar) and **routes each by kind** (`new-goal` -> goal actor; `status` -> status handler; `info`/`cancel`/`confirm`/`approve`/`deny` -> the addressed goal's command mailbox; unknown goalID -> graceful "no such goal" report). **Fail-closed at startup (083 SEC-003):** a missing/unreadable `AGENT_BUILDER_WORKER_SIGNING_KEY` exits non-zero with an error satisfying `errors.Is(err, worker.ErrMissingSigningKey)` **before any message is read**. Returns `0` on a clean run (source drains to EOF or shutdown cancel and all actors join), `1` on assembly or handling failure, `2` on usage error. |
| `ask [--entry <id>] <prompt>` | subcommand + optional flag + args | - | The general (non-coding) entrypoint (ADR 059, task 194). `-h` and `--help` write `ask` usage to stdout (empty stderr) and return `0`. Otherwise selects a registry brain (explicit `--entry <id>` resolved from `registry.LoadFromEnv`, unknown id -> `2`; else the router's default selection, falling back to the synthetic default Claude entry when the registry is empty), constructs its single-shot `executor.Completer`, joins the trailing args into the prompt, and prints the trimmed answer to stdout (`0`). No worktree, no verification gate, no branch (read-only inference). Empty prompt or unknown flag -> `2` on stderr; a `CompleterForEntry` error (unsupported harness, e.g. codex/gemini) or a `Complete` error -> `1` with the error on stderr and nothing on stdout. |
| `version` | subcommand | - | Prints `agent-builder <version>` to stdout and exits `0`. |
| `verify <repo>` | subcommand + path argument | - | Constructs the production verification Gate and runs it against the target repo path. Prints each Gate step result and exits `0` only when every blocking step passes. Exits `1` when any Gate step fails. |
| `verify-checkpoint` | subcommand | - | Verifies a signed checkpoint JSON file against an Ed25519 public key by delegating to `audit-trail checkpoint verify`. Exits `0` when valid, `1` when invalid, `2` on usage error or binary resolution failure. Writes JSON `{"valid":bool,"message":string}` to stdout. |
| `verify-checkpoint --checkpoint <path>` | flag | - | **Required.** Path to the `SignedCheckpoint` JSON file produced by `audit-trail checkpoint create`. |
| `verify-checkpoint --public-key <path>` | flag | - | **Required.** Path to the PEM-encoded Ed25519 public key file used to verify the checkpoint signature. |
| `verify-checkpoint --logfile <path>` | flag | `""` | Optional. Path to the chain logfile for live cross-check against the checkpoint. When omitted, only the Ed25519 signature over the checkpoint payload is verified (pure offline mode). |
| `-h`, `--help`, `help` | help command | - | Prints top-level usage (including `daemon` and `ask`), subcommands, and exit codes to stdout and exits `0`. |
| subcommand `-h`, `--help` | help flag | - | Prints usage for the selected subcommand (`run`, `orchestrate`, `daemon`, `ask`, `version`, `verify`, `verify-checkpoint`) to stdout with empty stderr and exits `0`. |

**Exit codes:**
- `0` — success
- `1` — generic error (verification failed)
- `2` — usage error (missing required flags, binary resolution failure)

There is no `verify` flag that skips, bypasses, or weakens the Gate. The Gate is the definition of done and remains blocking.

`agent-builder run` has no flags. Its required and optional environment configuration is documented in [configuration.md](configuration.md#environment-variables).

**Binary resolution for `verify-checkpoint`:** The subcommand resolves the `audit-trail` binary from `AGENT_BUILDER_AUDIT_BIN` (takes precedence; stat-checked at invocation time) falling back to `audit-trail` on `$PATH`. Binary resolution failure exits `2` with a usage error naming the failure. This is the same resolution pattern as `internal/runtime` uses for `audit-trail emit` and `audit-trail verify`.

### Agent CLI (operator Telegram client)

The operator-side companion CLI (`examples/agent-cli/`) — a liftable, laptop-side tool that generates keypairs for Telegram authentication and seals/verifies/opens envelopes for the orchestrator (tasks 148/149/150, ADR 062). Placed under `examples/` (not `cmd/` or `internal/agentcli`) to signal a reference client separate from the product and to preserve a single extraction path if lifted to a standalone repo later.

```
agent-cli <subcommand> [flags]

Subcommands:
  keygen              generate operator + orchestrator keypairs
  send                (task 149) seal+sign a plaintext command into an envelope
  reply-open          (task 150) decrypt+verify a sealed reply envelope
```

**Task 148 — `keygen` subcommand:**

| Subcommand / flag | Type | Default | Effect |
|-------------------|------|---------|--------|
| `keygen` | subcommand | — | Generates four keypairs (operator Ed25519 + X25519; orchestrator Ed25519 + X25519) and writes them to a keyfile and env block. |
| `keygen --keyfile <path>` | flag (required) | — | **Required.** Path where the `0600` operator keyfile (JSON) is written. Must be provided; omitting it exits `2`. |
| `keygen --force` | flag (optional) | `false` | Overwrite an existing keyfile. Without `--force`, a second invocation against the same path exits non-zero and leaves the original file unchanged. |

**Outputs:**
- **Stdout:** Seven `AGENT_BUILDER_TELEGRAM_*` env variables (hex-encoded) suitable for copy-paste into the orchestrator's `.env` or shell session. Variables: `_SIGNING_KEY` (operator Ed25519 pub), `_X25519_PUB` (operator X25519 pub), `_ORCH_PRIV` (orchestrator X25519 priv), `_ORCH_ED_PRIV` (orchestrator Ed25519 priv), `_OP_X25519_PUB` (operator X25519 pub, duplicate of `_X25519_PUB` for adapter config), `_BOT_TOKEN` (placeholder), `_BASE_URL` (placeholder), `_CHAT_ID` (placeholder). Contains **no operator private keys**.
- **Stderr:** One-line human confirmation message ("keyfile written to <path> (mode 0600)") separated from stdout by a labeled banner (`--- paste into orchestrator environment ---`).
- **Keyfile (`0600` mode, JSON):** Contains operator private keys (Ed25519 + X25519 hex-encoded) and orchestrator public keys (Ed25519 + X25519 hex-encoded). Used by `send` (task 149) and `reply-open` (task 150) subcommands. **Does not contain orchestrator private keys** (those remain server-side only).

**Exit codes:**
- `0` — success
- `2` — usage error (missing `--keyfile`, existing file without `--force`, or I/O failure)

**Task 149 — `send` subcommand:**

| Subcommand / flag | Type | Default | Effect |
|-------------------|------|---------|--------|
| `send` | subcommand | — | Seals a plaintext command with the operator's X25519 private key and orchestrator's X25519 public key, signs the envelope with the operator's Ed25519 private key, marshals the envelope to JSON, and POSTs it to the Telegram Bot API `sendMessage` endpoint. |
| `send --keyfile <path>` | flag (required) | — | **Required.** Path to the operator keyfile (JSON, `0600` mode) created by `keygen`. |
| `send --token <token>` | flag (required) | — | **Required.** Telegram bot token (the secret part after `@BotFather` registration; never logged or exposed). |
| `send --base-url <url>` | flag (optional) | `https://api.telegram.org` | Base URL for the Telegram Bot API. Omitted when using the default production endpoint. |
| `send --chat-id <id>` | flag (required) | — | **Required.** Numeric Telegram chat ID or username (as a string in the JSON POST body). |
| `send --reply-to <msgID>` | flag (optional) | (absent) | Optional positive integer message ID to thread a reply to. When omitted, the POST body has no `reply_to_message_id` key. Invalid values (non-integer, zero, or negative) exit `2`. |
| `send <command>` | positional argument (required) | — | **Required.** The plaintext goal-spec command to seal and send (e.g., `"status"` or `"new-goal plan docs and code"`). Must not be empty or whitespace-only; empty input exits `2`. |

**Outputs:**
- **Stdout:** None (silent on success).
- **Stderr:** None on success; error messages on failure (keyfile read errors, envelope build errors, HTTP errors, etc.), each prefixed with "error:" or "usage error:".
- **HTTP POST:** Exactly one POST to `<baseURL>/bot<token>/sendMessage` with JSON body `{"chat_id":"<ChatID>","text":"<sealed-envelope-JSON>"}` (and optionally `"reply_to_message_id":<msgID>` when `--reply-to` is given). The `text` field contains a marshalled `envelope.Envelope` with `From:"operator"`, `To:"orchestrator"`, hex-encoded `Nonce` and `Payload`, and an Ed25519 signature in the `Sig` field. **The plaintext command never appears on the wire** — only the sealed ciphertext.

**Exit codes:**
- `0` — success (POST accepted with `{"ok":true}`)
- `1` — runtime error (keyfile read/parse, envelope build, or HTTP/API error)
- `2` — usage error (missing required flags, empty/whitespace command, invalid `--reply-to`, or file not found)

**Security invariants (fail-closed):**
- Keyfile read errors (missing file, malformed JSON, truncated hex field) exit non-zero before sealing or POSTing.
- Empty or whitespace-only command text is rejected before sealing or POSTing.
- Invalid `--reply-to` (non-positive integer) is rejected before POSTing.
- Bot token, operator private keys (Ed25519 + X25519 hex-encoded), and plaintext command are **never logged or printed to stdout/stderr**.
- The raw HTTP POST body never contains the plaintext command text unencrypted (only the sealed ciphertext in the `text` field).

**Task 150 — `reply-open` subcommand:**

| Subcommand / flag | Type | Default | Effect |
|-------------------|------|---------|--------|
| `reply-open` | subcommand | — | Verifies and decrypts a sealed reply envelope (orchestrator → operator) using the operator's X25519 private key and orchestrator's public keys. Takes the envelope JSON from exactly one source: a positional file argument, stdin, or an inline `--envelope` flag (ambiguity is a usage error). Prints the recovered plaintext to stdout. |
| `reply-open --keyfile <path>` | flag (required) | — | **Required.** Path to the operator keyfile (JSON, `0600` mode) created by `keygen`. Contains operator X25519 private key and orchestrator public keys (Ed25519 + X25519). |
| `reply-open --envelope '<json>'` | flag (optional) | (absent) | Inline reply envelope JSON string. Mutually exclusive with positional file argument; providing both is a usage error (exit `2`). |
| `reply-open <envelope-file>` | positional argument (optional) | — | Path to a file containing the reply envelope JSON. Omit when using stdin or `--envelope` flag. Mutually exclusive with `--envelope`; providing both is a usage error (exit `2`). |

**Inputs:**
- **Keyfile:** JSON with `OperatorXPriv` (hex), `OrchEdPub` (hex, Ed25519 public key), and `OrchXPub` (hex, X25519 public key). Created by `keygen`.
- **Envelope JSON (one source):** Either a file argument, stdin (when no positional arg given), or inline via `--envelope` flag. Contains an `envelope.Envelope` marshalled from orchestrator's reply: `{"From":"orchestrator","To":"operator","Nonce":"<hex>","TS":"<rfc3339>","Payload":"<hex>","Sig":"<hex>"}`.

**Outputs:**
- **Stdout:** The recovered plaintext (e.g., `"Status: approved"`) followed by a single newline. Empty on failure.
- **Stderr:** None on success; error messages on failure (keyfile read, malformed JSON, signature verification, decryption, tamper detection), each prefixed with "error:" or "usage error:".

**Exit codes:**
- `0` — success (envelope verified and opened; plaintext printed)
- `1` — runtime error (keyfile read/parse, malformed envelope JSON, signature verification failure, decryption failure, tampered payload)
- `2` — usage error (missing `--keyfile`, both positional arg and `--envelope` given, malformed file path, invalid JSON, unknown keys)

**Security invariants (fail-closed):**
- Keyfile read errors (missing file, malformed JSON, invalid hex, or non-32-byte `OperatorXPriv`, `OrchEdPub`, or `OrchXPub` keys) exit non-zero (`1`) before attempting envelope parsing, verification, or decryption.
- Envelope JSON reads from file, stdin, or `--envelope` are bounded (`1 MiB` max via `io.LimitReader`); oversized inputs exit non-zero (`1`) with empty stdout.
- Tampered payload (mismatched signature, corrupted ciphertext) is detected via signature verification before decryption; plaintext never appears on stdout if verification/decryption fails.
- After `envelope.VerifyAndOpen` succeeds, `reply-open` verifies `env.From == "orchestrator" && env.To == "operator"`; swapped or mismatched roles exit `1` (`ExitGeneric`) naming role mismatch on stderr with empty stdout.
- Wrong recipient key or wrong signer key produces a decryption-failed or signature-verification-failed error with empty stdout.
- Operator X25519 private key (hex-encoded) and orchestrator public keys are **never logged or printed to stdout/stderr**. Recovered plaintext appearing on stdout is the intended, expected output.
- Replay-cache is single-shot per invocation (fresh `envelope.NewReplayCache` constructed, not persisted across processes). The same saved envelope can be decrypted in multiple separate invocations.

### HTTP / RPC API

None. agent-builder exposes no HTTP or RPC endpoints.

### Wire protocol

None served. agent-builder is a *client* of the vault, policy-engine, and audit-trail
block socket/CLI protocols — those are documented under [Outbound interfaces](#outbound-interfaces) and the blocks' own contracts, not served by agent-builder.

---

## Outbound interfaces

What agent-builder calls out to. Each external dependency is a coupling point — listed
explicitly so failure modes and version pinning are visible.

| Dependency | What we call | Library / version | Failure mode |
|------------|-------------|-------------------|--------------|
| Podman | `podman build`, `podman pod create`, `podman create`, `podman inspect`, `podman start`, `podman run --runtime <oci-runtime>`, `podman logs`, `podman pod rm`, and `podman rm` from `containment/execution-box/run.sh`; `podman info` for graph-driver and backing-FS detection (storage quota enforceability) | process `PATH`; rootless Podman for the current non-root user; configured OCI runtime names `runc`, `runsc`, or future `kata`; Gate scanner/linter tools mounted from `EXEC_BOX_GATE_TOOLS` / `--gate-tools` | Missing binary, failed `podman info`, unavailable selected OCI runtime, missing Gate toolchain artifact, failed image build, failed `podman create` / `podman run` (exits non-zero with a named error — never exit 0 on a non-started box), absent load-bearing CPU/memory/PID/SHM fields in TC-003 inspect, egress sidecar startup failure, or failed in-box probe exits non-zero and names the failing check. The per-container disk quota (`--storage-opt size=...`) degrades gracefully on non-XFS hosts (flag omitted, `WARNING` emitted, box still launches — see ADR 027). |
| Claude Code CLI | `claude -p <prompt>` in the configured task worktree | process `PATH` or `executor.ClaudeCLIConfig.CLIPath`; auth supplied through `ANTHROPIC_API_KEY` | Missing binary, blank config, missing token, subprocess non-zero exit, or missing/blank produced branch file fails the executor attempt |
| Codex CLI | `codex --model <model-id> --approval-policy never-require <prompt>` in the configured task worktree | process `PATH`; auth supplied through `OPENAI_API_KEY` resolved from `entry.SecretRef` via `secrets.SecretSource.NamedProviderToken` | Missing binary, `ErrSecretNotFound` on secret resolution, subprocess non-zero exit, or missing `BRANCH: <name>` marker in stdout fails the executor attempt |
| Gemini CLI **(DEPRECATED 2026-06-18 — superseded by Antigravity/`agy`, ADR 057; CLI backend shut down, retained as a deprecated reference)** | `gemini --model <model-id> <prompt>` in the configured task worktree | process `PATH`; auth supplied through `GEMINI_API_KEY` resolved from `entry.SecretRef` via `secrets.SecretSource.NamedProviderToken` (API-key mode) or cached OAuth login `~/.gemini` (subscription mode when `SecretRef == ""`) | Missing binary, `ErrSecretNotFound` on secret resolution (API-key mode), subprocess non-zero exit, or missing `BRANCH: <name>` marker in stdout fails the executor attempt |
| Antigravity CLI | `agy --print "<prompt>" --model <model-id> --add-dir <worktree> --dangerously-skip-permissions` | process `PATH`; auth supplied through cached OAuth login `~/.antigravity` (subscription/self-managed Google Sign-In keyring) | Missing binary, subprocess non-zero exit, or agy-produced edits with no changes to commit fails the executor attempt. The executor owns branch creation and commit (`git checkout -B <branch> && git add -A && git commit`), not agy: agy's `BRANCH: <name>` output is advisory (preferred if present; else defaults to `task/<id>`). Isolation provided by outer exec-sandbox perimeter; `--dangerously-skip-permissions` safe only inside sandbox. |
| armor | armor CLI or compatible command configured by `armor.Config.Command` (invoked via `armor check input|fetched|tool --json` with raw stdin when targeting the real binary, or JSON stdin for custom test scripts) | process `PATH` or caller-supplied command path; fakeable through `armor.Runner` | Missing command, subprocess timeout, non-zero exit (except exit code 100 on block verdict), malformed JSON, malformed decision, or armor error output maps to a fail-closed `block` decision |
| Go toolchain | `go build ./...`, `go vet ./...`, `go test ./...` in the target worktree | process `PATH`; Go version supplied by the runtime environment | Missing `go` fails the Step; non-zero exit fails the Step with combined stdout/stderr |
| gofmt | `gofmt -l .` in the target worktree | process `PATH`; Go version supplied by the runtime environment | Missing `gofmt` fails the Step; non-zero exit fails the Step; non-empty output fails the Step as formatting drift |
| golangci-lint | `golangci-lint run` in the target worktree | process `PATH`; version supplied by the runtime environment | Missing `golangci-lint` fails the Step; non-zero exit fails the Step with combined stdout/stderr |
| dep-scan Go scanner | `dep-scan check --registry go --lockfile <rel-go.sum> --lockfile-type go` in the target worktree for every root or nested `go.sum`; fails closed if `vendor/` exists without a corresponding non-empty `go.sum`; passes without invocation only when neither `go.sum` nor `vendor/` exists | process `PATH`; version supplied by the runtime environment | `vendor/` without `go.sum` fails closed; with `go.sum` present, missing `dep-scan` fails the Step with "missing tool" message; non-zero exit fails the Step with bounded stdout/stderr |
| code-scanner | `code-scanner` in the target worktree | process `PATH`; version supplied by the runtime environment | Missing `code-scanner` fails the Step; non-zero exit fails the Step with bounded stdout/stderr |
| git | `git check-ref-format --branch <branch>` and `git -c core.hooksPath=/dev/null push <remote> -- <branch>` in `request.Worktree` | process `PATH` or `AGENT_BUILDER_GIT_CLI`; scrubbed subprocess env with optional token supplied as `GIT_TOKEN` from `AGENT_BUILDER_GIT_TOKEN` | Invalid/flag/refspec/protected branch fails before subprocess invocation; missing binary, push rejection, auth failure, or non-zero exit fails publication and redacts configured token values from surfaced output |
| GitHub CLI | `gh pr view --head <branch> --json url,number,state` (reused only when `state == "OPEN"`); `gh pr create --head <branch> --fill` in `request.Worktree` | process `PATH` or `AGENT_BUILDER_GH_CLI`; scrubbed subprocess env with optional token supplied as `GH_TOKEN` and `GITHUB_TOKEN` from `AGENT_BUILDER_GITHUB_TOKEN` | Non-open PRs (`CLOSED`/`MERGED`) are ignored in favor of `gh pr create`; missing binary, context cancellation, auth failure, malformed repository state, or PR creation failure fails publication and redacts configured token values from surfaced output |

---

## Internal public surface

Interfaces *within* agent-builder that are stable contracts between modules. A package's
public API that isn't listed here is an implementation detail — callers should not depend
on it, and promotion to this list is a deliberate decision (often via ADR).

### Interface: `gate.Step` and `gate.Gate`

```go
const MaxStepOutputBytes = 1 << 20

var (
	ErrNoSteps           = errors.New("gate: no steps configured")
	ErrNilStep           = errors.New("gate: nil step")
	ErrBlankStepName     = errors.New("gate: blank step name")
	ErrDuplicateStepName = errors.New("gate: duplicate step name")
	ErrBlankRepoPath     = errors.New("gate: blank repo path")
)

type Step interface {
	Name() string
	Run(repoPath string) StepResult
}

type ContextStep interface {
	Step
	RunContext(ctx context.Context, repoPath string) StepResult
}

func New(steps ...Step) (*Gate, error)
func (g *Gate) SetSandboxRunner(runner sandbox.Runner)
func (g *Gate) WithSandboxRunner(runner sandbox.Runner) *Gate
func (g *Gate) Verify(repoPath string) Verdict
func (g *Gate) VerifyContext(ctx context.Context, repoPath string) Verdict
func (g *Gate) Blocks() bool
```

- **Implementors:** `gate.CodeScannerStep`, `gate.DepScanStep`, `gate.GoFmtStep`, `gate.GoBuildStep`, `gate.GoVetStep`, `gate.GoTestStep`, `gate.GolangciLintStep` (all implementing both `Step` and `ContextStep`), and recipe-specific checks.
- **Consumers:** `gate.Gate`, `internal/runtime`, and `internal/cli`.
- **Stability:** governed by ADR 002 and ADR 067, and updated with any task that changes gate behavior.
- **Required behavior:** `gate.New` rejects empty step lists (`ErrNoSteps`), nil steps, blank names, and duplicate names. Production gates order `CodeScannerStep` and `DepScanStep` ahead of `GoFmtStep`, `GoBuildStep`, `GoVetStep`, `GoTestStep`, and `GolangciLintStep`. When `SetSandboxRunner` / `WithSandboxRunner` attaches a non-nil `sandbox.Runner` (as `runtime.Run` does), each command-backed Step dispatches in a fresh isolated `sandbox.RunContext` invocation targeting `repoPath` with ambient host secrets unset; when no sandbox runner is attached (for example `agent-builder verify`), each command-backed Step scrubs `cmd.Env` to a minimal toolchain whitelist, runs in its own process group (`Setpgid: true`), and terminates the entire process group on `VerifyContext` cancellation. Captured output is always bounded to `MaxStepOutputBytes` with a truncation marker, and blank `repoPath` fails closed (`Verdict{OK: false}`) without running in the host CWD.

### Interface: supervisor gate seam

```go
type Gate interface {
	Verify(repoPath string) gate.Verdict
}
```

- **Implementors:** `*gate.Gate` and test fakes.
- **Consumers:** supervisor/agent-loop code that needs the machine-checkable definition of done.
- **Stability:** governed by ADR 002.
- **Required behavior:** `Verify` has no skip or bypass parameter. It returns OK only when every configured blocking step passes on a non-blank `repoPath`.

### Interface: `supervisor.Executor`

```go
type Executor interface {
	Run(ctx context.Context, t Task) (Result, error)
}
```

- **Implementors:** `*executor.ClaudeCLI`, `*executor.CodexCLI`, `*executor.GeminiCLI`, `*executor.AntigravityCLI`, `*executor.OllamaNative`, and test fakes.
- **Consumers:** `loop.Loop` and retry/escalation policy code.
- **Stability:** governed by ADR 067 and `docs/tasks/test-specs/022-claude-cli-executor-test-spec.md`, and updated with any task that changes executor inputs, branch output, containment, or auth handling.
- **Required behavior:** `Run` attempts exactly one task in the configured worktree and returns the produced branch in `Result.Branch`. `Result.OK` is true only when the command or agentic loop exits successfully and reports a non-blank branch. Executor errors fail the attempt before Gate verification; callers decide retry/escalation unless `ctx.Err() != nil` (in which case `Loop.RunOnce` and `RetryingLoop.RunOnce` immediately return `ctx.Err()` without retrying, escalating, or writing `needs-human`). Every CLI executor accepts a `sandbox.Runner` via `SetSandboxRunner` / `WithSandboxRunner` and dispatches its CLI command through `sandbox.RunContext` when assembled by `runtime.Run`, scrubbing ambient host secrets (`AGENT_BUILDER_TELEGRAM_BOT_TOKEN`, `GITHUB_TOKEN`, etc.) and omitting `--model` when `ModelID` is blank.

### Concrete executor: `executor.ClaudeCLI`

```go
type ClaudeIngestionPolicy string

const (
	ClaudeIngestionDisabled ClaudeIngestionPolicy = "disabled"
	ClaudeIngestionReviewed ClaudeIngestionPolicy = "reviewed"
)

const (
	ClaudeCLIAuthEnv      = "ANTHROPIC_API_KEY"
	ClaudeCLIOAuthEnv     = "CLAUDE_CODE_OAUTH_TOKEN"
	ClaudeCLIBaseURLEnv   = "ANTHROPIC_BASE_URL"   // set for local/translation-proxy entries
	ClaudeCLIAuthTokenEnv = "ANTHROPIC_AUTH_TOKEN" // gateway bearer token; placeholder injected for local entries
)

type ClaudeCLIConfig struct {
	CLIPath          string
	Worktree         string
	AuthToken        string
	OAuthToken       string
	Model            string
	BaseURL          string // translation-proxy URL for local entries; empty for cloud entries
	IngestionPolicy  ClaudeIngestionPolicy
	IngestionHarness *executorharness.Harness
	Runner           sandbox.Runner
}

func ParseClaudeIngestionPolicy(raw string) (ClaudeIngestionPolicy, error)
func NewClaudeCLI(config ClaudeCLIConfig) *ClaudeCLI
func NewClaudeCLIFromEnv(worktree string) *ClaudeCLI
func NewClaudeCLIFromEntry(entry registry.RegistryEntry, secretSource secrets.SecretSource, worktree string) *ClaudeCLI
func (e *ClaudeCLI) SetSandboxRunner(runner sandbox.Runner)
func (e *ClaudeCLI) WithSandboxRunner(runner sandbox.Runner) *ClaudeCLI
func (e *ClaudeCLI) IngestionPolicy() ClaudeIngestionPolicy
func (e *ClaudeCLI) Run(ctx context.Context, task supervisor.Task) (supervisor.Result, error)
func (e *ClaudeCLI) HandleWebContent(ctx context.Context, event executorharness.WebContentEvent, continuation executorharness.ContentContinuation) executorharness.ContentResult
func (e *ClaudeCLI) HandleToolCall(ctx context.Context, event executorharness.ToolCallEvent, toolExecutor executorharness.ToolExecutor) executorharness.ToolCallResult
```

- **Outbound call:** `claude -p <prompt>` (plus `--model <model>` when `Model` is non-empty) inside `Runner` when configured, or with `cmd.Dir` set to `ClaudeCLIConfig.Worktree` and scrubbed host secrets when unsandboxed.
- **Branch contract:** the prompt names an executor-owned temp file where the CLI must write the produced branch (created inside the bind-mounted worktree and cleaned up before `RunContext` returns when `Runner` is set, or in OS temp storage when unsandboxed). The executor trims that file and copies it into `supervisor.Result.Branch`.
- **Web/tool policy:** `IngestionPolicy` defaults to `disabled`. `disabled` fails closed for Claude-facing web/tool events while preserving ordinary subprocess execution. `reviewed` requires `IngestionHarness` and routes web/tool events through it before any continuation or tool executor can run. Unknown policy values and reviewed-without-harness configurations fail before subprocess start.
- **Auth contract (cloud mode):** when `BaseURL` is empty (cloud entry), the executor accepts either `ANTHROPIC_API_KEY` or `CLAUDE_CODE_OAUTH_TOKEN` (OAuth token preferred when both are set). The single active provider credential is injected while Vault-brokered publication tokens and ambient host secrets (`sandbox.HostSecretEnvNames`) are scrubbed, and host `HOME`/XDG dirs are isolated to temp dirs. Both credential values are redacted from failure output. **For the single-shot `Completer` path (task 143, ADR 059):** when both env-var credentials are absent, the OAuth token is read from `${HOME}/.claude/.credentials.json` (only `claudeAiOauth.accessToken`, never the refresh token) as a fallback when both env vars are empty.
- **Auth contract (local/translation-proxy mode):** when `BaseURL` is non-empty (local entry, `entry.SecretRef == ""`), `ANTHROPIC_BASE_URL` is set to `BaseURL` and `ANTHROPIC_AUTH_TOKEN` is set to `executor.LocalProxyAuthPlaceholder` (`"local-proxy-no-auth"`), omitting cloud credentials.
- **`NewClaudeCLIFromEntry` contract:** constructs a `ClaudeCLI` from a `registry.RegistryEntry`. When `entry.SecretRef == ""` (local entry), sets `BaseURL = entry.Endpoint` and omits cloud auth. When `entry.SecretRef != ""` (cloud entry), resolves credentials via `secretSource.ProviderToken()`.

### Concrete executor: `executor.CodexCLI`, `executor.AntigravityCLI`, and `executor.ToolDispatcher`

```go
const CodexAPIKeyEnv = "OPENAI_API_KEY"

var ErrSandboxRunnerRequired = errors.New("executor: sandbox runner required for autonomous CLI execution")

func NewCodexCLI(entry registry.RegistryEntry, secretSource secrets.SecretSource, worktree string) *CodexCLI
func (c *CodexCLI) SetSandboxRunner(runner sandbox.Runner)
func (c *CodexCLI) WithSandboxRunner(runner sandbox.Runner) *CodexCLI
func (c *CodexCLI) AllowUnsandboxed() *CodexCLI
func (c *CodexCLI) Run(ctx context.Context, task supervisor.Task) (supervisor.Result, error)

func NewAntigravityCLI(entry registry.RegistryEntry, secretSource secrets.SecretSource, worktree string) *AntigravityCLI
func (a *AntigravityCLI) SetSandboxRunner(runner sandbox.Runner)
func (a *AntigravityCLI) WithSandboxRunner(runner sandbox.Runner) *AntigravityCLI
func (a *AntigravityCLI) AllowUnsandboxed() *AntigravityCLI
func (a *AntigravityCLI) Run(ctx context.Context, task supervisor.Task) (supervisor.Result, error)

type ToolDispatcher interface {
	Dispatch(ctx context.Context, toolName string, argsJSON string) (string, error)
	ToolSchemas() []ollamaclient.Tool
	ExtractBranch() (string, bool)
}
```

- **Sandboxed CLI contract (`CodexCLI` and `AntigravityCLI`):** when a `sandbox.Runner` is attached (as in `runtime.Run`), `CodexCLI` executes `codex [--model <model-id>] --approval-policy never-require <prompt>` and `AntigravityCLI` executes `agy --print <prompt> [--model <model-id>] --add-dir <worktree> --dangerously-skip-permissions` inside `sandbox.RunContext`. When `ModelID` is blank, `--model` is omitted. When `Runner` is nil and no explicit unsandboxed test seam is enabled, `Run` fails closed with `ErrSandboxRunnerRequired`; when the explicit unsandboxed test seam is used (`AllowUnsandboxed()`), `--approval-policy never-require` and `--dangerously-skip-permissions` are omitted and ambient host secrets (`AGENT_BUILDER_TELEGRAM_BOT_TOKEN`, `GITHUB_TOKEN`, etc.) are scrubbed from `cmd.Env`.
- **Branch and auth contracts:** `CodexCLI` resolves `OPENAI_API_KEY` at dispatch time via `secretSource.NamedProviderToken(entry.SecretRef)` while scrubbing Vault-brokered publication tokens and ambient host secrets, and extracts `BRANCH: <branch-name>` from stdout. `AntigravityCLI` uses subscription keyring auth (`SecretRef == ""`), extracts `BRANCH:` (defaulting to `task/<id>`), and commits worktree changes onto the branch using a scrubbed git environment.
- **`ToolDispatcher` and `ollamatoolset.ToolSet` contract (ADR 067, task 187):** `Dispatch` takes the caller `ctx context.Context`, canonicalizes `worktree` via `filepath.EvalSymlinks` in `NewToolSet`, checks every path component and resolves `EvalSymlinks` on the deepest existing ancestor before `os.MkdirAll` in `write_file`, rejects dangerous `run_command` subcommands and flags (`go run`, `go generate`, `go tool`, `go install`, `go test -exec`/`-toolexec`/`-overlay`, glued `-C`/`-c`, `--git-dir`, `--work-tree`, `--exec-path`, `--config-env`, `golangci-lint -c`/`--config`), routes allowed `run_command` invocations through the attached `sandbox.Runner` (`SetSandboxRunner`), rejects empty or whitespace-only branch names, and has `<worktree>/.agent-branch` removed by `OllamaNative` before `git add -A` so scratch files are never committed.
- **Supervisor isolation:** `internal/executor` imports `internal/supervisor` (for types); `internal/supervisor` never imports `internal/executor` (`F-003` invariant, enforced by `make fitness-supervisor-isolation`).

### Concrete executor: `executor.GeminiCLI` (DEPRECATED)

> **Deprecated 2026-06-18 (ADR 057).** The `gemini` CLI backend was shut down; Antigravity (`agy`) is the live multi-model successor. `GeminiCLI` is retained in the codebase as a deprecated reference implementation and is documented here for completeness — it is not a live brain.

```go
const GeminiAPIKeyEnv = "GEMINI_API_KEY"

func NewGeminiCLI(entry registry.RegistryEntry, secretSource secrets.SecretSource, worktree string) *GeminiCLI
func (g *GeminiCLI) Run(ctx context.Context, task supervisor.Task) (supervisor.Result, error)
```

- **Outbound call:** `gemini --model <model-id> <prompt>` with `cmd.Dir` set to the configured worktree.
- **Branch contract:** the prompt instructs the CLI to write `BRANCH: <branch-name>` as the last output line. The executor extracts the branch name by scanning stdout in reverse for the `BRANCH:` prefix.
- **Auth contract (API-key mode):** when `entry.SecretRef != ""`, the API key is resolved at dispatch time via `secretSource.NamedProviderToken(entry.SecretRef)`. The resolved key is injected as `GEMINI_API_KEY` into the subprocess env; `ErrSecretNotFound` fails the run before subprocess start. The key is redacted from subprocess failure output. It is never stored on the struct beyond the `Run` call.
- **Auth contract (subscription/OAuth mode):** when `entry.SecretRef == ""`, the executor does NOT call `NamedProviderToken` and does NOT inject `GEMINI_API_KEY`. Instead, `GEMINI_MODEL` is set and any pre-existing `GEMINI_API_KEY` is stripped from the subprocess environment (force OAuth). `HOME` and other environment variables are preserved so the `gemini` CLI uses its cached OAuth login from `~/.gemini`. The executor accepts entries with empty `SecretRef` and does not error on missing secrets in this mode.
- **Supervisor isolation:** `internal/executor` imports `internal/supervisor` (for types); `internal/supervisor` never imports `internal/executor` (F-003 invariant, enforced by `make fitness-supervisor-isolation`).

### Interface: `executor.Completer` (non-agentic single-shot)

The non-agentic counterpart to `supervisor.Executor.Run` (ADR 053 §1). Sends ONE
prompt to the model behind a registry entry and returns the raw text. No worktree,
no tools, no verification gate, no branch. Used by the `LLMPlanner`'s `Invoker` seam
(task 100) to decompose a goal without spinning a full agentic box.

> **This is the non-coding execution path (ADR 059).** Every `supervisor.Executor` harness is coding-shaped (edits a worktree, returns a gate-verified branch). The single-shot `Completer` answers without editing a repo and is supported for the **three live brains** — `HarnessOllamaNative`, `HarnessClaudeCLI` (`claude -p`), and `HarnessAntigravityCLI` (`agy --print`). `HarnessCodexCLI` and the deprecated `HarnessGeminiCLI` still fail closed with `ErrSingleShotUnsupported`. The `ask` CLI subcommand is the human entrypoint onto this path.

```go
// ErrSingleShotUnsupported is the typed sentinel for harnesses that do not yet
// support non-agentic single-shot completion. Matchable with errors.Is.
var ErrSingleShotUnsupported = errors.New("single-shot completion not yet supported")

type Completer interface {
    Complete(ctx context.Context, entry registry.RegistryEntry, prompt string) (string, error)
}

func SupportsCompleter(harness registry.HarnessDriver) bool
func CompleterForEntry(entry registry.RegistryEntry) (Completer, error)
```

- **Implementors:** `*ollamaCompleter` (ollama-native; wraps `ollamaclient.Chat`), `*claudeCompleter` (`claude -p`; auth mirrors `NewClaudeCLIFromEntry`), `*antigravityCompleter` (`agy --print --model`; subscription/OAuth) (ADR 059).
- **Consumers:** `internal/cli` planner/answerer invoker wiring and `internal/runtime` completer-mode worker assembly (`CompleterExecutor`, tasks 110, 183, 192).
- **Capability predicate (`SupportsCompleter`):** returns `true` for `HarnessOllamaNative`, `HarnessClaudeCLI`, and `HarnessAntigravityCLI`, and `false` for `HarnessCodexCLI`, `HarnessGeminiCLI`, and unknown drivers. `runtime.resolveExecutor` filters the catalog through `SupportsCompleter` in completer mode so both initial router selection and `newRouterEscalationHook` skip non-completer entries (task 192).
- **Dispatch contract (`CompleterForEntry`):**
  - `HarnessOllamaNative` -> ollama-native completer; blank `Endpoint` or `ModelID` returns an error.
  - `HarnessClaudeCLI` -> `claudeCompleter` (runs `claude -p <prompt>`; ADR 059, task 178). Cloud entries resolve credentials via `src.ProviderToken()`; synthesized `claude-default` entries (`SecretRef == ""` and `Endpoint == ""`) resolve credentials via `src.ProviderToken()`, returning `ErrClaudeSecretNotFound` if absent; local entries (`SecretRef == ""` and `Endpoint != ""`) route through the translation proxy with placeholder auth without consulting the secret source.
  - `HarnessAntigravityCLI` -> `antigravityCompleter` (runs `agy --print <prompt> --model <model>`; ADR 059).
  - `HarnessCodexCLI` / `HarnessGeminiCLI` (deprecated) / unknown harness -> `nil, fmt.Errorf("harness %q ... not yet supported: %w", ErrSingleShotUnsupported)` (fail-closed; never silently wrong: ADR 053 §2).
- **Request shape (ollama-native):** exactly one `{Role: "user", Content: prompt}` message, `Tools: nil`, `Stream: false`. No tool-call loop; a single `Chat` round-trip.
- **Context threading:** the caller's `context.Context` is passed into `Chat`; a hung local model cannot wedge the caller.
- **Error contract:** `Chatter` errors and context cancellation are propagated wrapped; the returned string is empty on any error path.
- **Boundary invariant:** `Completer` lives in `internal/executor`; `internal/orchestrator` and `internal/orchestrator/planner` never import it directly (F-010 / F-014 unchanged).

### Concrete executor: `executor.CompleterExecutor`

```go
type CompleterExecutor struct {
	// unexported fields
}

func NewCompleterExecutor(entry registry.RegistryEntry, completer Completer, worktree string) *CompleterExecutor
func (e *CompleterExecutor) Run(ctx context.Context, task supervisor.Task) (supervisor.Result, error)
func (e *CompleterExecutor) Execute(ctx context.Context, task supervisor.Task) (string, error)
```

- **Single-shot adapter:** adapts single-shot `Completer` instances into the `supervisor.Executor` interface (tasks 183, 192).
- **Execution behavior:** validates `completer`, `worktree`, and `task.Spec` (fail-closed on nil/blank inputs), appends `task.PriorFailure` retry feedback onto `task.Spec` when `strings.TrimSpace(task.PriorFailure) != ""`, invokes `Completer.Complete(ctx, entry, prompt)`, rejects empty or whitespace-only outputs, writes `<worktree>/result.md` at mode `0600`, and returns `supervisor.Result{Branch: "artifact/result.md", OK: true}`.
- **Convenience alias:** `Execute(ctx, task)` delegates to `Run(ctx, task)` and returns `(res.Branch, err)`.
- **Supervisor isolation:** `internal/executor` imports `internal/supervisor` (for types); `internal/supervisor` never imports `internal/executor` (F-003 invariant).

### Executor Registry Interface

```go
type HarnessDriver string

const (
    HarnessClaudeCLI      HarnessDriver = "claude-cli"
    HarnessCodexCLI       HarnessDriver = "codex-cli"
    HarnessGeminiCLI      HarnessDriver = "gemini-cli"      // DEPRECATED 2026-06-18 → antigravity-cli (ADR 057)
    HarnessAntigravityCLI HarnessDriver = "antigravity-cli" // live third brain (agy); successor to gemini-cli
    HarnessOllamaNative   HarnessDriver = "ollama-native"
)

func (h HarnessDriver) String() string

// TranslationProxySeam names the local-entry endpoint convention:
// local inference server → translation proxy (LiteLLM/claude-code-router) → Claude CLI via ANTHROPIC_BASE_URL.
const TranslationProxySeam = "litellm/claude-code-router"

type QuotaBudget struct {
    Limit  int
    Window time.Duration
}

type AvailStatus string

const (
    AvailStatusAvailable AvailStatus = "available"
    AvailStatusExhausted AvailStatus = "exhausted"
)

type Availability struct {
    Status  AvailStatus
    ResetAt time.Time
}

type RegistryEntry struct {
    ID             string
    Harness        HarnessDriver
    CapabilityTier int
    CostWeight     int
    ModelID        string
    Endpoint       string
    SecretRef      string    // empty for local/subscription entries (no injected cloud key)
    Budget         QuotaBudget
    Usage          int
    WindowStart    time.Time // start timestamp of the active rolling Budget.Window
    Availability   Availability
}

func (e RegistryEntry) IsUnlimited() bool

type Catalog struct { /* unexported */ }

func NewCatalog() *Catalog
func (c *Catalog) RegisterEntry(e RegistryEntry)
func (c *Catalog) LookupEntry(id string) (RegistryEntry, bool)
func (c *Catalog) UpdateEntry(e RegistryEntry)
func (c *Catalog) ListEntries() []RegistryEntry

func LoadFromEnv() ([]RegistryEntry, error)
func LoadFromEnviron(environ []string) ([]RegistryEntry, error)
func LoadFromGetenv(getenv func(string) string) ([]RegistryEntry, error)
```

- **Implementors:** `*registry.Catalog` (in-process catalog); `registry.LoadFromEnv`, `registry.LoadFromEnviron`, and `registry.LoadFromGetenv` (env-var loaders).
- **Consumers:** router (task 092), harness adapters (tasks 089-091), dispatcher/runtime wiring.
- **Stability:** governed by ADR 043 and ADR 067, and updated with any task that changes executor registration, entry structure, or env-var config surface.
- **Required behavior:**
  - `HarnessDriver` discriminates which harness runs the loop; five values exist (`claude-cli`, `codex-cli`, `gemini-cli` (deprecated), `antigravity-cli`, `ollama-native`). The three live brains are `claude-cli`, `antigravity-cli` (`agy`), and `ollama-native`.
  - `String()` returns human-readable harness names.
  - `TranslationProxySeam` is a named constant identifying the local-entry pattern: local model -> translation proxy (LiteLLM / claude-code-router) -> Claude CLI redirected via `ANTHROPIC_BASE_URL`. Consumers may reference this constant for documentation or routing logic.
  - `QuotaBudget` with `Limit == 0` means unlimited (no cap). Non-zero limit caps dispatches over the rolling positive `Window`.
  - `IsUnlimited()` returns `true` when `Budget.Limit == 0`. Local entries always have `Limit == 0` and are therefore always unlimited; the router must never mark an unlimited entry as exhausted.
  - `Availability` tracks whether an entry can be selected (`available`) or must be skipped until `ResetAt` (`exhausted`). Mutable state (`Usage`, `WindowStart`, `Availability`) is owned by the router.
  - `RegistryEntry` is a value type: all fields are directly accessible. `SecretRef` is empty for local and subscription/OAuth entries.
  - `NewCatalog()` creates an empty, thread-safe catalog.
  - `RegisterEntry` adds an entry; panics if an entry with the same ID already exists.
  - `LookupEntry(id)` retrieves an entry by ID; returns `(RegistryEntry{}, false)` if not found. Empty ID returns `(_, false)`.
  - `UpdateEntry(e)` replaces an existing entry in place, preserving its position in the stable order; a no-op when `e.ID` is not present. This is the seam the router uses to mutate an entry's router-owned `Availability`/`Usage`/`WindowStart` state (ADR 043).
  - `ListEntries()` returns all entries in stable, deterministic (insertion) order.
  - `LoadFromEnv()` (and `LoadFromEnviron` / `LoadFromGetenv`) scans `AGENT_BUILDER_REGISTRY_<ID>_ENABLED` prefixes for both custom and well-known entry IDs, normalizes `<ID>` (`_` -> `-` lowercase), sorts enabled entries lexicographically by ID, parses `ENABLED` strictly (`1`/`true`/`yes`/`on` enabled; `""`/`0`/`false`/`no`/`off` disabled; any other string errors), resolves `AGENT_BUILDER_REGISTRY_<ID>_HARNESS` (falling back to well-known defaults when omitted on well-known IDs, required for custom IDs), rejects negative `CAPABILITY_TIER`/`COST_WEIGHT`/`BUDGET_LIMIT`/`BUDGET_WINDOW` values, and requires `BUDGET_WINDOW > 0` whenever `BUDGET_LIMIT > 0` (task 195).

### Interface: model router (`internal/router`)

The capability/cost-first model router (ADR 043). It lives on the executor side of
the supervisor injection boundary and imports only `internal/registry` plus stdlib.
`internal/supervisor` imports neither the router nor the registry (F-003; enforced by
`make fitness-supervisor-isolation`).

Router state (`Usage`, `WindowStart`, `Availability`) is held in memory and optionally
persisted to a plain-text (JSON) file via `SaveState`/`MergeAndSaveState`/`LoadState`.
The router accepts an injected `Clock` seam for deterministic time-based tests.

```go
// Clock is the time-source seam. The production clock calls time.Now(); tests
// inject FakeClock so reset-window logic is testable without time.Sleep.
type Clock interface {
    Now() time.Time
}

// FakeClock is the test implementation: starts at an explicit time and advances
// only when Advance is called.
type FakeClock struct { /* unexported */ }
func NewFakeClock(t time.Time) *FakeClock
func (c *FakeClock) Now() time.Time
func (c *FakeClock) Advance(d time.Duration)

const DefaultCooldown = 5 * time.Minute

type Sensitivity int

const (
    SensitivityNone Sensitivity = iota
    SensitivitySensitive
)

type RoutingSpec struct {
    MinCapability   int
    SensitivityHint Sensitivity
}

type Router struct { /* unexported */ }

// New constructs a Router with the real wall clock and DefaultCooldown.
func New(catalog *registry.Catalog) *Router

// NewWithClock constructs a Router with an explicit clock and cooldown.
// Use this in tests with FakeClock.
func NewWithClock(catalog *registry.Catalog, clock Clock, cooldown time.Duration) *Router

func (r *Router) Select(spec RoutingSpec) (registry.RegistryEntry, error)
func (r *Router) OnGateFailure(entryID string)
func (r *Router) ResetEscalation()
func (r *Router) OnQuotaExhausted(entryID string, resetAt time.Time)

// RecordDispatch records WindowStart on the first dispatch of a rolling window
// and increments Usage for the entry. When Usage >= Budget.Limit, marks the
// entry AvailStatusExhausted with ResetAt = now + Budget.Window.
// No-op for local entries (Budget.Limit == 0) and unknown IDs.
func (r *Router) RecordDispatch(entryID string)

// OnRateLimit marks the entry exhausted (reactive 429 path). ResetAt is derived
// from retryAfterHeader (plain integer seconds, e.g. "60") when present and
// parseable, else from the configured cooldown (DefaultCooldown by default).
// No-op for local entries (Budget.Limit == 0) and unknown IDs.
func (r *Router) OnRateLimit(entryID string, retryAfterHeader string)

// SaveState persists Usage + WindowStart + Availability for all entries to a
// plain-text (JSON) file at path via an atomic 0600 temp-file + fsync + os.Rename write.
func (r *Router) SaveState(path string) error

// MergeAndSaveState serializes concurrent in-process writers on path, merges this
// Router's accumulated dispatch deltas and exhaustion updates onto any on-disk state,
// and writes the merged snapshot atomically (0600 temp-file + fsync + os.Rename).
func (r *Router) MergeAndSaveState(path string) error

// LoadState restores Usage + WindowStart + Availability from a plain-text (JSON)
// file at path. A corrupted or malformed file returns a descriptive error (not a
// silent zero value). IDs in the file but absent from the catalog are silently skipped.
func (r *Router) LoadState(path string) error

var ErrNoEligibleExecutor error
```

- **Implementors:** `*router.Router`.
- **Consumers:** runtime/dispatcher wiring (`runtime.resolveExecutor` and `runtime.buildExecutorForEntry`, tasks 095, 160, 195) resolves a recipe's routing spec to a concrete executor through this router across all five harness drivers. `runtime.resolveExecutor` retains the `*router.Router` it constructs and returns it to `runtime.Run`, which builds a router-backed `agentloop.EscalationHook` (`runtime.newRouterEscalationHook`) that drives `OnGateFailure` + `Select` across the bounded retry loop.
- **Stability:** governed by ADR 043 and ADR 067; updated with any task that changes selection, escalation, or the two-axis fallback model.
- **Required behavior:**
  - **Eligibility (hard filters):** an entry is eligible for a dispatch when `CapabilityTier >= max(spec.MinCapability, maxFailedTier)` AND `Availability.Status == AvailStatusAvailable` AND it has not been escalated past via `OnGateFailure` in the current dispatch. `Sensitivity` is never a hard filter.
  - **Auto-recovery and rolling window reset:** at the start of each `Select` (and before counting a new `RecordDispatch`), entries with `Availability.Status == AvailStatusExhausted` and `now > Availability.ResetAt` are automatically flipped to `AvailStatusAvailable` with `Usage` and `WindowStart` reset; in addition, sub-limit available entries with `Budget.Window > 0`, non-zero `WindowStart`, and `now.Sub(WindowStart) >= Budget.Window` have `Usage` and `WindowStart` reset to zero (task 195). No manual intervention is required.
  - **Selection:** `Select` returns the cheapest candidate entry (lowest `CostWeight`). Ties break by the soft sensitivity weight (a `SensitivitySensitive` hint sorts a local entry - `SecretRef == ""` and `IsUnlimited()` - before a non-local one), then by stable entry ID. The hint never excludes an otherwise-eligible entry. Returns `ErrNoEligibleExecutor` when no entry qualifies.
  - **Gate-failure escalation (quality axis):** `OnGateFailure(entryID)` records the entry in a mutex-guarded escalation set as tried-and-failed for the current dispatch and updates `maxFailedTier` to the highest `CapabilityTier` among gate-failed catalog entries. Subsequent `Select` calls never descend below `maxFailedTier` (`CapabilityTier < maxFailedTier` is excluded even when `spec.MinCapability` is lower) and prefer eligible entries with strictly higher capability (`CapabilityTier > maxFailedTier`), falling back to same-tier entries (`CapabilityTier == maxFailedTier`) only when no higher-tier entry is eligible (task 195). Once every eligible entry has gate-failed, `Select` returns `ErrNoEligibleExecutor`. Does not touch the entry's availability. `ResetEscalation()` clears both the escalation set and `maxFailedTier` for a fresh dispatch (availability state is unaffected). This axis is wired into the live retry/escalation hook (`runtime.newRouterEscalationHook`): each failed non-terminal attempt calls `OnGateFailure(currentEntryID)` then re-`Select`s, and when `Select` returns `ErrNoEligibleExecutor` the hook returns the current executor unchanged (graceful degradation), never a hard error out of the retry loop. The escalation set is per-`Router`, and each dispatch (`resolveExecutor` call) gets a fresh `Router`, so state does not leak across independent task dispatches.
  - **Quota-exhaustion fallback (availability axis):** `OnQuotaExhausted(entryID, resetAt)` marks the entry `AvailStatusExhausted` with the supplied `ResetAt`, removing it from the eligible set so the next `Select` routes sideways to the next cheapest still-available eligible entry at sufficient capability. It does NOT climb the quality ladder. The two axes are independent.
  - **Proactive budget check:** `RecordDispatch(entryID)` stamps `WindowStart = now` on the first dispatch of a rolling window and increments the entry's `Usage`. When `Usage >= Budget.Limit`, the entry is proactively marked `AvailStatusExhausted` with `ResetAt = now + Budget.Window`, preventing a wasted dispatch that would only earn a 429.
  - **Reactive rate-limit handling:** `OnRateLimit(entryID, retryAfterHeader)` marks the entry `AvailStatusExhausted`. `ResetAt` is derived from the header value (plain integer seconds, e.g. `"60"`) when present and parseable; otherwise the configured cooldown is used.
  - **Quota-free backstop:** `RecordDispatch`, `OnRateLimit`, and `OnQuotaExhausted` are all silent no-ops for an entry with `Budget.Limit == 0` (every local entry - `IsUnlimited()` true) and for an unknown entry ID. A local entry is never marked exhausted.
  - **State persistence:** `SaveState(path)` writes current `Usage`, `WindowStart`, and `Availability` for all entries atomically via a `0600` temp-file in the target directory + `fsync` + `os.Rename`. `MergeAndSaveState(path)` acquires a process-wide path-keyed mutex, reloads existing on-disk state (if present), expires elapsed windows/cooldowns, applies only the dispatches and exhaustions recorded on `r`, and commits atomically so concurrent in-process workers never drop `Usage` increments or expose torn reads (tasks 188, 195). `LoadState(path)` restores persisted state; a corrupted or malformed file returns a descriptive error, never a silent zero value.
  - **Clock seam:** `New` uses the real wall clock (`time.Now()`). `NewWithClock` takes an explicit `Clock` so tests can inject `FakeClock` and advance time programmatically without `time.Sleep`.

### Interface: `supervisor.MessageSource` (typed inbound seam)

```go
// In internal/supervisor — the typed inbound operator seam for the async control
// plane (ADR 054 §2). It generalizes the goal-only GoalSource into typed messages.
type MessageKind int
const (
    MsgNewGoal MessageKind = iota // a fresh goal to plan (Goal carries the Task)
    MsgStatus                     // query lifecycle state (empty GoalID = fleet)
    MsgInfo                       // new info for an in-flight goal (GoalID + Text)
    MsgCancel                     // cancel a goal + tear down its workers (GoalID)
    MsgConfirm                    // confirm clarification is complete and proceed to planning (ADR 058)
    MsgApprove                    // approve a paused plan (TaskID == "") or sub-goal (TaskID != "") (tasks 171, 189)
    MsgDeny                       // deny a paused plan (TaskID == "") or sub-goal (TaskID != "") (tasks 171, 189)
)

type Message struct {
    Kind   MessageKind // how the control loop dispatches this message
    GoalID string      // addresses status/info/cancel/confirm/approve/deny; the new goal's ID for new-goal
    Goal   Task        // populated for MsgNewGoal
    Text   string      // info payload / free-form
    TaskID string      // empty for plan-level approve/deny; paused sub-goal ID for sub-goal approve/deny (tasks 171, 189)
}

// Stdin command grammar (parseMessageLine) recognizes, in addition to status/info/cancel/confirm:
//   approve <goalID>            -> MsgApprove (TaskID == "", plan-level approval)
//   deny <goalID>               -> MsgDeny    (TaskID == "", plan-level rejection)
//   approve <goalID> <taskID>   -> MsgApprove (TaskID == <taskID>, sub-goal approval; Telegram reply-to form: "approve <taskID>")
//   deny <goalID> <taskID>      -> MsgDeny    (TaskID == <taskID>, sub-goal denial; Telegram reply-to form: "deny <taskID>")
// 1-token or >=4-token approve/deny lines return ErrMalformedInput on stdin; a standalone
// approve/deny with no reply-to falls through to MsgNewGoal on Telegram, mirroring confirm.

type MessageSource interface {
    Next() (msg Message, ok bool, err error)
}
```

- **Implementors:** `*cli.envMessageSource` (the env/stdin line-oriented local-test source, see `docs/spec/configuration.md` for the grammar); `cli.goalSourceAdapter` (adapts a goal-only `GoalSource` into a `MessageSource` yielding each goal as a `MsgNewGoal`, preserving the goal-only test/producer path); `*telegram.Adapter` (the live Telegram inbound channel, `AGENT_BUILDER_INBOUND=telegram`).
- **`telegram.Adapter` construction, timeout, redaction, and reply-cache contract (tasks 157, 190):** `telegram.NewAdapter(telegram.Config{...})` defaults `HTTPClient` to `&http.Client{Timeout: telegram.DefaultHTTPClientTimeout}` (`45s` = `30s` `DefaultPollTimeoutSeconds` + `15s` headroom, inspectable via `(*Adapter).HTTPClientTimeout() time.Duration`), binds active `Ctx` via `http.NewRequestWithContext` so shutdown aborts an in-flight `/getUpdates` immediately and returns `(supervisor.Message{}, false, nil)`, scrubs `BotToken` (and URL-encoded variants) to `[REDACTED]` on all HTTP/URL/API errors, routes direct user text through `armor.Guard` with `SourceURI: ""` (`armor check input --json`), and shares a bounded `*telegram.GoalCache` (`DefaultMaxGoalCacheEntries = 4096`, inspectable via `(*Adapter).GoalCache()`) keyed by `(chatID int64, msgID int64)` with the outbound Telegram `Reporter` so replies to bot prompts resolve the active `GoalID` without cross-chat collisions.
- **Inbound envelope role assertion (task 163):** on the envelope-mode path, after `envelope.VerifyAndOpen` succeeds the adapter also asserts `env.From == "operator" && env.To == "orchestrator"`, mirroring `internal/channel/worker/transport.go`'s `Receiver.verifyOpen` (task 098 SEC-001: do not rely solely on key separation for role correctness). A role-mismatched envelope that otherwise passes `VerifyAndOpen` is rejected before `processPlaintext`/armor is ever invoked, and the rejection emits an `audit.ActionChannelReject` event whose `Detail.Reason` is the distinct string `"role_mismatch"`.
- **Consumers:** `cli.runControlLoop`: the single control-loop goroutine is the ONLY reader of the seam (no concurrent `Next()` races, ADR 054 §1). It routes each `Message` by `Kind`: `MsgNewGoal` -> create the goal's command mailbox, register it `Queued`, spawn a goal actor (register-then-start ordering); `MsgStatus` -> the status handler (task 114; empty GoalID = fleet); `MsgInfo`/`MsgCancel`/`MsgConfirm`/`MsgApprove`/`MsgDeny` -> the addressed goal's per-goal command mailbox (a buffered `chan supervisor.Message` keyed by goalID). An addressed command for an unknown goalID yields a graceful "no such goal" report over the `Reporter`, never a panic, and no mailbox is auto-created.
- **Why a NEW seam, not a mutated `GoalSource`:** `GoalSource.Next() (Task, bool, error)`
  is left intact because it is also the per-worker, in-box recipe task source
  (`runtime.Run`'s `GoalSourceFactory` path) - a different inbound seam that must not be
  disturbed (ADR 054 §2 / Consequences).
- **Package:** `internal/supervisor` - the pure-stdlib signature adds no import to the
  package, preserving F-003 / F-007 (enforced by `make fitness-supervisor-isolation`).
  `MessageKind.String()` and `Message` carry no crypto/executor/web dependency.
- **Malformed-input contract:** the env/stdin grammar surfaces a parse error wrapping
  `cli.ErrMalformedInput` for a control verb missing a required argument (e.g. `cancel`/`confirm`
  with no goalID). The control loop reports it gracefully and continues - a malformed
  control line is never silently accepted as a `MsgNewGoal`. EOF / no-more-input returns
  `ok=false`, nil error, on which the control plane drains and exits.
- **Cancel handler body (ADR 054 §5, task 116):** a `MsgCancel` for a known goal fires
  the goal's per-goal `CancelFunc` (registered by `routeNewGoal` from a per-goal
  `context.WithCancel`), which propagates through the actor -> `Handle` -> `dispatchPlan`
  -> `runtime.Run` -> `Supervisor.Run` to the run-loop's `case <-ctx.Done():` arm - tearing
  down ONLY that goal's in-flight workers (siblings' contexts are independent; no blast
  radius). The handler then sets the goal `Cancelled`, consumes its plan from the
  `PlanStore` under the same delete path `Resume` uses (so a racing approval cannot
  double-dispatch), and the fleet-wide worker permit is released on the dispatch return
  path (no leak). Partial-teardown failures (a worker whose `box.Kill` errors) are
  surfaced in the sub-goal outcome with the leaked box ID and "operator attention
  required" language so the operator sees the unambiguous leak (not swallowed); the
  wall-clock timeout remains the backstop.
- **Stability:** governed by ADR 054 §2 and tasks 113-116, 190.

### Interface: `supervisor.Reporter`

```go
// In internal/supervisor - symmetric outbound counterpart to GoalSource.
type Reporter interface {
    Report(ctx context.Context, text string) error
}

func WithGoalID(ctx context.Context, goalID string) context.Context
func GoalIDFromContext(ctx context.Context) string
```

- **Implementors:** `*telegram.ReplyAdapter` (Telegram `envelope` mode); `*telegram.PlaintextReporter` (Telegram `allowlist`, `pairing`, and `open` modes, task 190); `cli.logReporter` (default stdout fallback); `*telegram.FakeReporter` (in-memory test double).
- **Consumers:** `*orchestrator.Orchestrator`, `cli.newTransportDispatch`, `cli.reporterStatusWriter`, `cli.newStatusHandler`, and `cli.runControlLoop` (all wired to the single resolved `Reporter` ahead of `orchestrator.New` in `assembleOrchestrate`, task 190). Goal-scoped reports attach `supervisor.WithGoalID(ctx, goalID)` so outbound channel adapters can route per-goal replies and record prompt message IDs without parsing prose heuristics.
- **Package:** `internal/supervisor` - pure-stdlib signature (`context.Context`, `string`, `error`) preserving F-003 / F-007.
- **Stability:** governed by ADR 046 §2, ADR 067, and tasks 098, 190.
- **Required behavior:** `Report` delivers `text` over the active outbound channel (`envelope`-sealed in `ReplyAdapter`; UTF-8 rune-chunked plaintext in `PlaintextReporter`), never logging or exposing `botToken` or private key material.

### Concrete outbound adapters: `telegram.ReplyAdapter`, `telegram.PlaintextReporter`, and `telegram.GoalCache`

```go
const (
    DefaultPollTimeoutSeconds  = 30
    DefaultHTTPClientTimeout   = 45 * time.Second
    DefaultMaxGoalCacheEntries = 4096
    MaxTelegramMessageRunes    = 4096
)

type GoalCache struct { /* unexported */ }
func NewGoalCache(maxEntries int) *GoalCache
func (c *GoalCache) PutMessage(chatID, msgID int64, goalID string)
func (c *GoalCache) LookupGoal(chatID, msgID int64) (string, bool)
func (c *GoalCache) BindGoalChat(goalID, chatID string)
func (c *GoalCache) RecordInboundChat(chatID string)
func (c *GoalCache) ChatForGoal(goalID string) (string, bool)
func (c *GoalCache) LastChatID() string
func (c *GoalCache) Len() int

type ReplyConfig struct {
    BotToken   string
    BaseURL    string
    ChatID     string
    HTTPClient *http.Client
    OrchEdPriv ed25519.PrivateKey // orchestrator's Ed25519 priv - signs the envelope
    OrchXPriv  [32]byte           // orchestrator's X25519 priv - sender key for Seal
    OpXPub     [32]byte           // operator's X25519 pub - recipient key for Seal
    GoalCache  *GoalCache
    Logger     *slog.Logger
}

func NewReplyAdapter(cfg ReplyConfig) *ReplyAdapter
func (r *ReplyAdapter) Report(ctx context.Context, text string) error

type PlaintextReporterConfig struct {
    BotToken      string
    BaseURL       string
    DefaultChatID string
    HTTPClient    *http.Client
    GoalCache     *GoalCache
    MaxChunkRunes int
    Logger        *slog.Logger
}

func ChunkPlaintext(text string, maxRunes int) []string
func NewPlaintextReporter(cfg PlaintextReporterConfig) *PlaintextReporter
func (r *PlaintextReporter) Report(ctx context.Context, text string) error
```

- **Outbound calls:**
  - `ReplyAdapter` (`envelope` mode): `POST <BaseURL>/bot<BotToken>/sendMessage` with JSON body `{"chat_id":"<ChatID>","text":"<sealed-envelope-JSON>"}` (preferring the goal's originating `chat_id` from `GoalCache` when bound, else `ChatID`). Plaintext never appears on the wire.
  - `PlaintextReporter` (`allowlist`, `pairing`, `open` modes): resolves the goal's originating `chat_id` from `GoalCache` (falling back to `DefaultChatID`, then `LastChatID()`), splits `text` via `ChunkPlaintext` into valid UTF-8 chunks of `<= 4096` Unicode code points without splitting multi-byte runes (preserving lossless concatenation), and POSTs each chunk in order to `/sendMessage`.
  - Both adapters parse `result.message_id` from `/sendMessage` responses and record `(chatID, result.message_id) -> goalID` in `GoalCache` so operator replies to bot prompts thread the active `GoalID`.
- **Key roles (`ReplyAdapter`, orchestrator -> operator):**
  | Role | Inbound (operator -> orchestrator) | Outbound reply (orchestrator -> operator) |
  |------|------------------------------------|-------------------------------------------|
  | Ed25519 signer | operator signs | **orchestrator signs** (`OrchEdPriv`) |
  | Ed25519 verifier | adapter trusts operator pub | operator trusts **orchestrator pub** |
  | X25519 sender | operator priv | **orchestrator priv** (`OrchXPriv`) |
  | X25519 recipient | orchestrator pub | **operator pub** (`OpXPub`) |
- **Round-trip invariant (TC-098-03):** `ReplyAdapter`'s emitted envelope is accepted by `envelope.VerifyAndOpen(env, orchEdPub, cache, opXPriv, orchXPub)` and recovers the exact reported text byte-for-byte.
- **Security invariants:** `BotToken` (and URL-encoded variants) is scrubbed to `[REDACTED]` across all returned and logged errors (preserving `errors.Is` sentinels); private key bytes never appear in logs; `Report` honors `ctx` cancellation.

### In-memory fake: `telegram.FakeReporter`

```go
func NewFakeReporter() *FakeReporter
func (f *FakeReporter) Report(ctx context.Context, text string) error
func (f *FakeReporter) Reported() []string
```

- **Purpose:** test double for task 081's L2 tests — assert "approval solicited" / "summary reported" without a live bot, network, or crypto setup.
- **Behavior:** `Report` appends `text` to an internal slice; `Reported()` returns a copy in insertion order. Concurrent-safe.

### Tier-1 orchestrator (`internal/orchestrator`)

The orchestrator is the Tier-1 coordination layer above the `supervisor`/`runtime`
worker stack (ADR 042, ADR 046). It accepts a goal, decomposes it into a plan, gates
the plan on human approval, and — on allow/approval — dispatches one worker per
sub-goal by reusing `runtime.Run`. It aggregates outcomes into a typed `PlanResult`
and reports them over `supervisor.Reporter`. **It authors no code and never directly
imports `internal/executor`** (REQ-081-05; enforced by `make
fitness-orchestrator-no-executor` and TC-081-05's direct-import assertion).

```go
// Planner decomposes a goal into an ordered plan (ADR 046 §1).
type Planner interface {
    Plan(goal supervisor.Task) (Plan, error)
}

// Optional context-aware extension implemented by StructuredPlanner and LLMPlanner (ADR 067, task 191)
// so Orchestrator threads per-goal cancellation down to model invocations.
type ContextPlanner interface {
    Planner
    PlanContext(ctx context.Context, goal supervisor.Task) (Plan, error)
}

type Plan struct {
    Goal     string    // original goal text (inbound Task.Spec)
    GoalID   string    // original goal Task.ID — the plan-state key
    SubGoals []SubGoal // ordered
}

type SubGoal struct {
    RecipeName string          // recipe selected for this sub-goal
    Task       supervisor.Task // payload the dispatched worker runs
    TargetRepo string          // repo the worker acts on — flows into the spawn-worker decision + self-repo guard (task 085)
    Sink       string          // result-sink target — flows into the spawn-worker decision + self-repo guard (task 085)
}

// Typed aggregate (ADR 046 §2) — rendered to text only at the Reporter edge.
type PlanResult struct {
    Goal     string
    Outcomes []SubGoalOutcome
}
type SubGoalOutcome struct {
    SubGoal string // sub-goal spec text
    Recipe  string // recipe used
    Success bool
    Detail  string // "dispatched" / failure reason / "recipe not found: …"
}

// In-memory plan state behind a swappable store (ADR 046 §3; task 084 backend).
type PlanStore interface {
    Put(plan Plan)
    Get(goalID string) (Plan, bool)
    Delete(goalID string)
}

// Dispatch seam (ADR 046 §5). Default wires to runtime.Run; tests inject a spy.
// The ctx is the per-goal cancel context (ADR 054 §5, task 116): defaultDispatch and
// the transport closure now FORWARD it into runtime.Run (previously dropped past the
// transport step), so a `cancel <goalID>` propagates to the worker's run-loop.
type DispatchFunc func(ctx context.Context, sub SubGoal, base runtime.Config) error

// Narrow policy decide seam (satisfied by *policy.PolicyClient and test fakes).
type PolicyClient interface {
    Decide(req policy.DecideRequest) (policy.DecideResponse, error)
}

// Optional plan-scoping extension implemented by planScopedPolicy (ADR 055 seam 1,
// ADR 067, tasks 122 and 188). Configured before spawn-plan and across Resume,
// ResumeWithFold, ResumeApproval, and ResumeFromRecord.
type PlanScoper interface {
    ConfigureForPlan(plan Plan) error
}

// Optional GoalID-keyed policy routing and teardown extension implemented by
// planScopedPolicy (ADR 067, task 188) so concurrent active plans evaluate against
// isolated per-plan policy daemons without clobbering siblings.
type PlanPolicy interface {
    DecideForPlan(goalID string, req policy.DecideRequest) (policy.DecideResponse, error)
    ReleasePlan(goalID string)
}

// Envelope-verified inbound approval (ADR 046 §4; task 098 SEC-001 carry-forward).
type Approval struct {
    From, To string // verified envelope roles — MUST be operator → orchestrator
    GoalID   string
    Approved bool
}

func New(planner Planner, pol PolicyClient, reporter supervisor.Reporter,
    base runtime.Config, opts ...Option) *Orchestrator
func (o *Orchestrator) Handle(ctx context.Context, goal supervisor.Task) (PlanResult, error)
func (o *Orchestrator) BeginGoal(ctx context.Context, goal supervisor.Task) error
func (o *Orchestrator) ConfirmAndPlan(ctx context.Context, goal supervisor.Task) (PlanResult, error)
func (o *Orchestrator) ClarifyAndReport(ctx context.Context, goal supervisor.Task) error
func (o *Orchestrator) Resume(ctx context.Context, approval Approval) (PlanResult, error)
func (o *Orchestrator) HasPendingPlan(goalID string) bool
func (o *Orchestrator) Containment() Containment // task 085 — L2 containment posture
// Apply-info-at-checkpoint (task 115 / ADR 054 §4):
func (o *Orchestrator) SolicitApproval(ctx context.Context, goalID string) error
func (o *Orchestrator) ResumeWithFold(ctx context.Context, approval Approval, goal supervisor.Task) (PlanResult, error)
func FoldGoalText(original string, info []string) string

// Durable run journal / crash recovery (ADR 065, task 168). Opt-in via WithRunStore;
// when unset behavior is byte-for-byte unchanged and no runstore call is made.
func WithRunStore(s runstore.Store) Option
// RehydrateInFlight returns every non-terminal run record (wraps Store.ListInFlight),
// so a fresh process can discover the goals a crash interrupted.
func RehydrateInFlight(store runstore.Store) ([]runstore.Record, error)
// ResumeFromRecord re-drives dispatch for a rehydrated StatusRunning record,
// re-dispatching ONLY sub-goals with no `completed` attempt in rec.Attempts
// (never double-dispatches a completed attempt; re-runs an interrupted
// `running`/absent one). Refuses records in StatusAwaitingApproval or with
// non-empty rec.Pending so crash recovery never auto-dispatches unapproved work (task 189).
func (o *Orchestrator) ResumeFromRecord(ctx context.Context, rec runstore.Record) (PlanResult, error)

// Bounded goal-level re-plan loop (ADR 065, task 169). RunToCompletion calls Handle;
// on a terminal sub-goal failure it folds the failure detail into the goal text via
// FoldGoalText and re-plans, up to maxAttempts. On exhaustion it escalates once over
// the Reporter (naming the goal ID, attempt count, and "exhausted") and returns the
// last PlanResult plus a wrapped ErrGoalAttemptsExhausted. The attempt counter rides
// on runstore.Record.Attempt when a RunStore is configured (survives a crash mid-loop).
var ErrGoalAttemptsExhausted = errors.New("orchestrator: goal attempts exhausted")
func (o *Orchestrator) RunToCompletion(ctx context.Context, goal supervisor.Task, maxAttempts int) (PlanResult, error)

// Sustained autonomy loop wired into ConfirmAndPlan (ADR 065, task 179; ADR 067, task 189).
// WithGoalMaxAttempts sets the goal-level re-plan attempt budget (default 1).
// ConfirmAndPlan delegates to ConfirmAndPlanToCompletion, running a bounded re-plan loop
// up to maxAttempts: on a terminal sub-goal failure it folds failure details into the goal
// text via FoldGoalText, updates Record.Attempt in RunStore, and re-plans. Full success,
// plan-level StateAwaitingApproval, sub-goal PlanResult.HasPendingApproval(), and context
// cancellation return immediately without consuming retry attempts or overwriting
// Record.Pending. ContinueAfterResumeFailure resumes the remaining attempt budget when
// a plan approved via ResumeWithFold fails during dispatch.
func WithGoalMaxAttempts(n int) Option
func (o *Orchestrator) ConfirmAndPlanToCompletion(ctx context.Context, goal supervisor.Task, maxAttempts int) (PlanResult, error)
func (o *Orchestrator) ContinueAfterResumeFailure(ctx context.Context, goal supervisor.Task, firstResult PlanResult, maxAttempts int) (PlanResult, error)

// Sub-goal approval resume/abort + timeout escalation (ADR 065, task 171; ADR 067, task 189):
// HasPendingSubGoalApproval reports whether goalID currently has unresolved Pending entries
// in RunStore. ResumeApproval resolves a pending sub-goal approval, re-dispatching the
// approved sub-goal plus any sibling sub-goals halted/unattempted due to the pause (or
// marking the sub-goal needs-human and halted siblings failed on !approved), then
// finalizing StatusRegistry (StateDone/StateFailed), emitting audit.ActionCompletion,
// marking RunStore terminal, and reporting the final PlanResult when no pending approval
// remains. SweepApprovalTimeouts escalates each pending approval older than timeout over
// the Reporter exactly once (the per-pending Escalated flag makes it idempotent).
func (o *Orchestrator) HasPendingSubGoalApproval(goalID string) bool
func (o *Orchestrator) ResumeApproval(ctx context.Context, goalID, taskID string, approved bool) error
func (o *Orchestrator) SweepApprovalTimeouts(ctx context.Context, now time.Time, timeout time.Duration)
// PlanResult inspectors used by the loop:
func (r PlanResult) HasPendingApproval() bool   // any sub-goal outcome AwaitingApproval == true
func (r PlanResult) HasTerminalFailure() bool   // any sub-goal outcome Success == false
func (r PlanResult) FailureDetails() []string   // Detail of each failed outcome, folded into the re-plan goal

// Clarifier interface (ADR 056):
// Implementations:
//   - HeuristicClarifier (rule-based static regexes; local-test default)
//   - LLMClarifier (sends prompt via planner.Invoker to check if goal has sufficient context; enabled by AGENT_BUILDER_CLARIFIER=llm)
type Clarifier interface {
    Clarify(goal supervisor.Task) (Clarification, error)
}

// Optional context-aware extension implemented by HeuristicClarifier and LLMClarifier (ADR 067, task 191).
type ContextClarifier interface {
    Clarifier
    ClarifyContext(ctx context.Context, goal supervisor.Task) (Clarification, error)
}

type Clarification struct {
    Ready     bool
    Questions []string
}

- **Clarification rules (`HeuristicClarifier`):** prompts for a git repository when missing unless the goal specifies a `general-task:` prefix or resolves to `general-task` via skill selection (tasks 183, 191). Non-coding general tasks do not require a repository worktree.

// GoalAnalyzer interface (ADR 060 §4, task 142; tier emission ADR 061 §4, task 146):
// Classifies a goal's Kind (answer vs coding), Complexity, and the required model-
// CapabilityTier at intake.
// Implementations:
//   - HeuristicGoalAnalyzer (rule-based static patterns: interrogatives, code verbs, repo/path names; local default)
//   - LLMGoalAnalyzer (sends prompt via planner.Invoker to classify via model; enabled by AGENT_BUILDER_GOAL_ANALYSIS=llm; fails safe to heuristic on parse/invoke error)
type GoalAnalyzer interface {
    Analyze(goal supervisor.Task) (GoalAnalysis, error)
}

// Optional context-aware extension implemented by HeuristicGoalAnalyzer and LLMGoalAnalyzer (ADR 067, task 191).
type ContextGoalAnalyzer interface {
    GoalAnalyzer
    AnalyzeContext(ctx context.Context, goal supervisor.Task) (GoalAnalysis, error)
}

type GoalAnalysis struct {
    Kind           GoalKind       // "answer" or "coding"
    Complexity     GoalComplexity // "simple" or "complex"
    CapabilityTier int            // required model-capability floor; 0 = unset (caller falls back to default). Rubric below.
    Rationale      string         // human-readable reason (audit/report)
}

// CapabilityTier rubric (ADR 061 §4) - the single source the routing spec's
// MinCapability is built from; the router (ADR 043) then picks the cheapest eligible
// entry at or above it:
//   1  simple / mechanical goal
//   2  complex goal (no design/security signal)
//   3  design / architecture / security / concurrency / cryptography goal
//   0  unset / ambiguous -> the wiring falls back to its default floor (defaultMinCapability = 1)
//
// HeuristicGoalAnalyzer: Complexity=simple->1, Complexity=complex->2, bumped to 3 when a
//   design/security keyword is present (security, secure, auth, crypto, architecture,
//   design, concurren..., distributed). It never emits 0 - complexity is always definite.
// LLMGoalAnalyzer: emits the tier directly in its JSON contract ("tier": 1|2|3) and is
//   authoritative when the value is valid; a missing/out-of-range tier, non-JSON prose
//   response, or non-cancellation resolver/invoker error fails parse and falls back to
//   HeuristicGoalAnalyzer (task 191), while context cancellation propagates directly.
//
// Answerer.Answer takes this tier (not Complexity): it is wired straight into the
// answer route's RoutingSpec.MinCapability, so GoalAnalysis.CapabilityTier is the one
// place the answer route's capability floor is decided (no parallel complexity->tier map).
// SensitivityHint stays orthogonal - the same tier yields the same MinCapability at any
// sensitivity.

type GoalKind string
type GoalComplexity string

// Self-containment posture (task 085 / ADR 050 §3): the L2-assertable evidence the
// orchestrator runs under the SAME exec-sandbox profile as its workers.
const (
    ContainmentProfileExecSandbox = "exec-sandbox"
    EgressDefaultDeny             = "default-deny"
    OwnRepo                       = "github.com/tkdtaylor/agent-builder"
)
type Containment struct {
    Profile         string // "exec-sandbox"
    Rootless        bool   // true
    ReadOnlyRootfs  bool   // true
    ResourceLimited bool   // true
    EgressPolicy    string // "default-deny"
}
```

- **v1 Planner concrete - `StructuredPlanner`** (ADR 046 §1 Option A, rule-based, no LLM, no `internal/executor` import). Structured-plan text format: each non-blank, non-`#` line is one sub-goal `"<recipe>: <spec>"`; any `"Additional information:"` trailer appended by `FoldGoalText` is detached before sub-goal line splitting (so folded bullet items never become extra sub-goals) and re-attached to every emitted `SubGoal.Task.Spec` (task 191). A line with no recognized recipe prefix, and a goal with no parseable sub-goal line (which collapses to a single sub-goal), resolve their recipe through the **skill registry** rather than the raw default (ADR 066, ADR 067, tasks 177 and 191): `skill.SelectForGoal(text, <registered skills>, DefaultRecipeName)` matches `Name`, `Keywords`, and `Description` case-insensitively on word/phrase boundaries (evaluating non-fallback skills ahead of `DefaultRecipeName`) and returns the selected `Manifest.RecipeName`. Built-in skills (`coding-agent`, `docs-fix`, `agent-builder-worker`, `general-task`) are registered at package init (`internal/orchestrator/skills.go`), each declaring natural-language `Keywords` and their respective `RecipeName`. Generic coding goals with no specialized skill keyword match resolve to `coding-agent`. An explicit `"<recipe>:"` prefix bypasses skill selection (the operator named a recipe directly). `Plan` errors only on a hard configuration fault (an unregistered fallback skill). The `StructuredPlanner.Skills` field injects a registry snapshot for testing; nil means the live package registry. `LLMPlanner` (ADR 046 §6) implements the same `Planner` / `ContextPlanner` seam, exports `KnownRecipes map[string]bool`, renders available recipe names in deterministic sorted order in its prompt (task 191), and requires model-named recipes explicitly (fail-closed).
- **`general-task` recipe seams (tasks 183, 192):**
  - `OutputArtifactGate`: implements `supervisor.Gate` and `gate.Blocker`. Verifies that `<worktree>/result.md` exists, is a regular file, and contains non-empty trimmed text.
  - `ArtifactResultSink`: implements `supervisor.ResultSink`. Validates `<worktree>/result.md` is non-empty, atomically writes `OutputFile` (`AGENT_BUILDER_OUTPUT_FILE`) at mode `0600` when configured (returning `supervisor.PublishResult{Branch: req.Branch, PRURL: outFile, PRID: string(data)}`), and always preserves the verified artifact text in `PublishResult.PRID` even when `OutputFile` is unset so `runtime.Run` (`stdout`) and `newTransportDispatch` (`Reporter`) surface it before temporary worktree removal.
  - `TaskRoot` markdown goal source: when `GoalSpec` (`AGENT_BUILDER_GOAL_SPEC`) is unset and `TaskRoot` is configured, wraps `tasksource.NewMarkdownSource(taskRoot)` so `Next()` confines the relative task path under `TaskRoot`, reads the markdown file body, rejects empty files, and populates `Task.Spec` with the trimmed markdown contents.
  - Built-in registration: importing `internal/runtime` registers all four built-in recipes (`coding-agent`, `docs-fix`, `agent-builder-worker`, `general-task`).
- **Approval gate (ADR 046 §4):** `Handle` issues `policy.Decide` with action
  `"spawn-plan"` (distinct from the worker `"run-task"`). `allow` → dispatch
  immediately; `deny` → report + stop; `require_approval` → **pause**: report the
  rendered plan (`"Approve? …"`), hold it in `PlanStore`, dispatch nothing. `Resume`
  continues a held plan when an approval returns; it asserts the verified envelope
  roles (`From == "operator"`, `To == "orchestrator"`) before acting and consumes the
  held plan so a stale approval cannot be replayed.
- **Apply-info-at-checkpoint (task 115 / ADR 054 §4 — see B-030):** new info on an
  in-flight goal is queued in the `StatusRegistry`'s per-goal pending-info queue and
  folded at the goal's next checkpoint. `SolicitApproval(goalID)` re-renders the
  approval solicitation for a held plan **including** the queued info (read without
  draining), so an info arriving while a goal is `AwaitingApproval` is surfaced to the
  operator. `ResumeWithFold(approval, goal)` is the approve-fold variant of `Resume`:
  it drains the queue, augments the goal text via `FoldGoalText` (original spec + an
  "Additional information:" block), re-runs `planner.Plan`, **replaces** the stored
  plan, and dispatches the re-planned plan. For a goal already past its approval gate
  (`Dispatching`/terminal) the goal actor instead spawns an amendment sub-goal
  `G/amend-N` through the normal `Handle` gate path — never mutating a running worker.
  `FoldGoalText(original, nil)` is the identity (no-op fold).
- **Dispatch (ADR 046 §5 / task 086 / ADR 042):** **concurrent**, one worker per
  sub-goal. `dispatchPlan` fans out one goroutine per approved sub-goal — **all start
  before any completes** — and joins them with a `sync.WaitGroup`. Per sub-goal the
  goroutine runs the full pipeline: `recipe.SelectRecipe` (an unknown recipe is a
  failed outcome, not a dispatch) → the `spawn-worker` gate + self-repo deny + audit →
  `DispatchFunc`. The default `DispatchFunc` sets `RecipeName` on a copy of the base
  `runtime.Config` and calls `runtime.Run` — the orchestrator never reimplements
  supervisor assembly (REQ-081-06). Concurrency invariants: (1) outcomes are written
  into a **pre-sized** `[]SubGoalOutcome` at the sub-goal index, so the aggregate is
  race-free **and** `PlanResult.Outcomes` order is deterministic = sub-goal order even
  though dispatch order is not; (2) a worker failure is recorded in **its own** outcome
  slot and never halts or cancels siblings — **best-effort** completion (REQ-086-02);
  (3) the shared `audit.Sink` (mutex-guarded hash chain) and `PlanStore` (mutex-guarded)
  are the only cross-goroutine mutable state, both serialize their writes, and
  `go test -race -count=1 ./internal/orchestrator/...` is clean (REQ-086-04). The
  SEC-003 deny-audit hard-error is preserved: a failed deny-event append is collected
  from the goroutines and halts the plan after the join. The shared
  `envelope.ReplayCache` per direction (083 SEC-001 carry-forward) is itself
  mutex-guarded; the live transport must pass **one** long-lived cache across all
  concurrent workers, never a fresh per-worker cache.
- **Per-worker spawn-worker gate (task 085 / ADR 050 §1):** before dispatching each
  sub-goal, `dispatchPlan` issues a second policy decision with action
  `"spawn-worker"`, `Resource{Type:"recipe", ID:recipeName,
  Properties:{target_repo, sink}}`. This is **additive** to `spawn-plan`: spawn-plan
  gates the whole plan once; spawn-worker gates each dispatch so a per-recipe policy can
  deny one worker without denying the plan (a dispatched worker is thus gated twice —
  here plus its own `run-task` inside `runtime.Run`, defense-in-depth). `allow` →
  dispatch; `deny`/`require_approval`/any error → that worker is **not** spawned, a
  failed (denied) outcome is recorded, and the denial is reported via `Reporter`.
  Fail-closed (routes on `resp.Decision`, never the error).
- **Self-repo bright line (tasks 085, 191 / ADR 050 §2, ADR 042, ADR 067):** belt-and-suspenders. *Runtime:* `decideSpawnWorker` calls `o.targetsOwnRepo(sub)` and denies any sub-goal whose `TargetRepo`, `Sink`, `Task.Repo`, repo references in `Task.Spec`, `baseConfig.PublishRemote`, or `baseConfig.Worktree` git remote URL canonicalize (including stacked URL schemes such as `git+https://` or `https://https://`) to `OwnRepo` (`github.com/tkdtaylor/agent-builder`) **before** consulting the policy engine, fail-closed and independent of the policy file. *Static:* fitness check **F-013** (`make fitness-no-self-repo-sink`) asserts no registered recipe declares the own-repo as a result sink. Either alone is a single point of failure; both make the line unreachable by construction and at runtime.
- **Self-containment posture (task 085 / ADR 050 §3):** `Containment()` returns the
  L2-assertable posture — `exec-sandbox` profile, rootless, read-only rootfs,
  resource-limited, `default-deny` egress — the same profile a worker box runs under.
  Live Podman+runsc / nftables enforcement is **L6 operator-run** (not claimed in CI).
- **Fleet audit (task 085 / ADR 050 §4):** when constructed `WithAuditSink`, the
  orchestrator appends its own events — `goal-intake`, `plan-decided`, per-worker
  `spawn-decided`, `completion` — to the SAME `audit.Sink` chain its workers write to,
  so the chain is tamper-evident across both tiers. `audit-trail verify` → `valid=true`
  (L5 with the real binary; L2 FakeSink ordering/coverage otherwise).
- **Rendering:** `RenderPlanResult(PlanResult) string` produces the plain-text summary
  at the Reporter boundary; the typed `PlanResult` stays in the core (ADR 046 §2).
- **Stability:** governed by ADR 046 (extends ADR 042). v1 plan state is in-memory
  (`MemoryPlanStore`); memory-guarded backend (`MemoryGuardPlanStore`) is wired by
  task 084 when `AGENT_BUILDER_MEMORY_GUARD_BIN` is set.
- **memory-guard backend (task 084):** `MemoryGuardPlanStore` implements `PlanStore`
  (and `TamperAwarePlanStore`) and gates writes through `validate_write` + deletes
  through `verify_delete`. When the store implements `TamperAwarePlanStore`, `Handle`
  calls `TryPut` (write-gate rejection surfaces as an error) and `Resume` calls
  `TryDelete` (tamper → plan halted + `audit.ActionTamper` event emitted). The
  `TamperAwarePlanStore` extension keeps the base `PlanStore` interface unchanged
  (void `Put`/`Delete`) so `MemoryPlanStore` (the degraded-mode default) needs no change.

```go
// TamperAwarePlanStore is an optional extension of PlanStore implemented by
// MemoryGuardPlanStore. TryPut surfaces write-gate rejections; TryDelete surfaces
// delete-verify tamper signals. Asserted via type assertion in orchestrator.Handle
// and orchestrator.Resume; MemoryPlanStore does NOT implement this interface.
type TamperAwarePlanStore interface {
    PlanStore
    TryPut(plan Plan) error
    TryDelete(goalID string) error
}
```

---

### `internal/memoryguard` adapter

Binary IPC adapter leaf for the memory-guard block (ADR 049, Tasks 181, 193). The block is `package main` (not importable as a Go library); this package speaks its JSON IPC contract over Unix domain socket IPC or subprocess execution. In production, `realRunner` communicates over Unix domain sockets directly (if `binPath` is a socket) or lazily manages a process-grouped daemon (`memory-guard serve --socket <path>` with persistent storage under `AGENT_BUILDER_PLAN_STORE_DIR` / `DurableStore` `dir`), reaping exited children via `cmd.Wait()`, enforcing per-call Unix-socket deadlines (`DefaultSocketTimeout = 10s`), and terminating the daemon process group and `/tmp/mg-sock-*` socket directory deterministically on `Close()`.

```go
const (
    EnvVarMemoryGuardBin   = "AGENT_BUILDER_MEMORY_GUARD_BIN"
    EnvMemoryGuardStoreDir = "MEMORY_GUARD_STORE_DIR"
    DefaultSocketTimeout   = 10 * time.Second
    DefaultCompactThreshold = 256
)

var ErrWriteGateDenied error // allow=false from validate_write, or quarantine/block status
var ErrWriteDenied     error // alias for ErrWriteGateDenied
var ErrTamperDetected  error // confirmed=false OR residue_detected=true from verify_delete
var ErrReadGateDenied  error // allow=false from validate_read, or explicit empty content_redacted

// PrincipalIdentity is the typed identity wire shape required by memory-guard (task 181).
// Unprefixed identities are normalized to "spiffe://agent-builder.local/<id>" with
// TrustTier "attested".
type PrincipalIdentity struct {
    SPIFFEID  string `json:"spiffe_id"`
    TrustTier string `json:"trust_tier"`
}

type ExecRunner interface {
    Run(binPath string, reqJSON []byte) ([]byte, error)
}

type Client struct { /* unexported */ }
func NewClient(binPath string) *Client
func NewClientWithStoreDir(binPath, storeDir string) *Client
func NewClientWithRunner(binPath string, runner ExecRunner) *Client
func (c *Client) BinPath() string
func (c *Client) SetStoreDir(dir string)
func (c *Client) WithStoreDir(dir string) *Client
func (c *Client) SetSocketTimeout(d time.Duration)
func (c *Client) WithSocketTimeout(d time.Duration) *Client
func (c *Client) Close() error
func (c *Client) ValidateWrite(entry, identity string) (storedID string, err error)
func (c *Client) VerifyDelete(storedID string) error
func (c *Client) ValidateRead(query, identity string) (contentRedacted string, flags []string, err error)

type MemoryGuardStore[P any] struct { /* unexported */ }
func NewMemoryGuardStore[P any](client *Client, identity string) *MemoryGuardStore[P]
func (s *MemoryGuardStore[P]) Put(key string, plan P) error
func (s *MemoryGuardStore[P]) Get(key string) (P, bool)
func (s *MemoryGuardStore[P]) Delete(key string) error // returns ErrTamperDetected on tamper
func (s *MemoryGuardStore[P]) StoredID(key string) (string, bool)

// DurableStore[P] (ADR 065, tasks 172, 193): a memory-guard-gated, crash-safe sibling of
// MemoryGuardStore. Every write serializes ValidateWrite and fsync'd journal append under
// lock, every read queries an exact scoped key token and honors redacted content, Delete
// verifies deletion before erasing StoredID on transient transport errors, and journal
// mutations auto-compact past DefaultCompactThreshold with parent-directory Sync().
type DurableStore[P any] struct { /* unexported */ }
func NewDurableStore[P any](client *Client, identity, dir string) (*DurableStore[P], error)
func (s *DurableStore[P]) SetCompactThreshold(n int)
func (s *DurableStore[P]) WithCompactThreshold(n int) *DurableStore[P]
func (s *DurableStore[P]) Put(key string, value P) error          // serialized ValidateWrite + durable journal append; ErrWriteGateDenied writes nothing
func (s *DurableStore[P]) Get(key string) (P, bool, error)        // ValidateRead gated with exact key token + redacted content; unknown key skips gate
func (s *DurableStore[P]) Delete(key string) error               // VerifyDelete before tombstone; preserves StoredID on transport error; evicts on ErrTamperDetected
func (s *DurableStore[P]) StoredID(key string) (string, bool)     // the memory-guard stored_id handle for key
func (s *DurableStore[P]) Compact() error                        // atomic snapshot + parent-dir Sync() + journal truncate
func (s *DurableStore[P]) Close() error                          // closes underlying Client daemon and socket resources
```

The orchestrator's `MemoryGuardPlanStore` is backed by `DurableStore[Plan]` (tasks 173, 193) and implements `io.Closer` (`Close() error`), wired into `assembleOrchestrate`'s `cleanup` closure so background `memory-guard serve` daemons and socket directories are torn down on normal exit and on every assembly error return.

**In `internal/orchestrator`** (not in `internal/memoryguard`, preserving leaf isolation):

```go
// MemoryGuardPlanStore wraps DurableStore[Plan] and implements PlanStore,
// TamperAwarePlanStore, and io.Closer. Lives in internal/orchestrator so the leaf never imports it.
type MemoryGuardPlanStore struct { /* unexported */ }
func NewMemoryGuardPlanStore(binPath, identity, dir string) (*MemoryGuardPlanStore, error)
func NewMemoryGuardPlanStoreWithRunner(binPath, identity, dir string, runner memoryguard.ExecRunner) (*MemoryGuardPlanStore, error)
func (s *MemoryGuardPlanStore) TryPut(plan Plan) error
func (s *MemoryGuardPlanStore) TryDelete(goalID string) error
func (s *MemoryGuardPlanStore) StoredID(goalID string) (string, bool)
func (s *MemoryGuardPlanStore) Close() error

// NewPlanStoreFromEnv reads AGENT_BUILDER_MEMORY_GUARD_BIN and AGENT_BUILDER_PLAN_STORE_DIR.
// Set -> MemoryGuardPlanStore; unset -> MemoryPlanStore + structured warning via logFn.
type MemoryGuardLogFunc func(msg string, keysAndValues ...any)
func NewPlanStoreFromEnv(logFn MemoryGuardLogFunc) (PlanStore, error)

// WithAuditSink wires an audit.Sink for tamper events (ActionTamper,
// Detail.TamperDetected=true). Optional; plan still halts on tamper when nil.
func WithAuditSink(sink audit.Sink) Option
```

- **IPC contract (memory-guard JSON, ADR 049, Task 181):**
  - `validate_write`: `{"op":"validate_write","entry":"<scoped-token>\n<json>","identity":{"spiffe_id":"...","trust_tier":"attested"}}` -> `{"allow":bool,"stored_id":"...","state":"...","flags":[...]}`
  - `verify_delete`: `{"op":"verify_delete","id":"<stored_id>"}` -> `{"confirmed":bool,"residue_detected":bool,"residue_summary":"...","deletion_hash":"..."}`
  - `validate_read`: `{"op":"validate_read","query":"<scoped-token>","identity":{"spiffe_id":"...","trust_tier":"attested"}}` -> `{"allow":bool,"content_redacted":"...","flags":[...]}`. `ValidateRead` returns `ErrReadGateDenied` on `allow=false` or explicit empty `content_redacted`, with the response's `flags` still returned alongside the error.
- **Leaf isolation (F-012):** `internal/memoryguard` imports only stdlib. Enforced by `make fitness-memoryguard-isolation`.
- **Degraded mode (REQ-084-04):** when `AGENT_BUILDER_MEMORY_GUARD_BIN` is unset, `NewPlanStoreFromEnv` returns `MemoryPlanStore` and calls `logFn` with a structured warning naming `AGENT_BUILDER_MEMORY_GUARD_BIN` and `"memory-guard"`. No IPC, no subprocess. Existing e2e tests pass unchanged.
- **Tamper halt (REQ-084-05):** when `VerifyDelete` returns `ErrTamperDetected`, `Resume` returns an error (plan halted, no dispatch) and emits `audit.AuditEvent{Action: ActionTamper, Detail: EventDetail{TamperDetected: true}}` through the wired `audit.Sink`.

---

### `internal/runstore` seam (durable run journal)

A stdlib-only leaf implementing the crash-safe, file-backed run journal ADR 065 commits to (tasks 167, 168, 193). It records per-goal run state (goal, plan, per-task attempt history, pending approvals, terminal status) so a crash mid-goal does not lose attempt history or pending-approval records.

```go
const DefaultCompactThreshold = 256

type Store interface {
    Save(rec Record) error                         // durable, fsync'd, last-write-wins per GoalID
    Load(goalID string) (Record, bool, error)      // latest record; (Record{}, false, nil) if unknown/deleted
    ListInFlight() ([]Record, error)               // latest non-terminal records, sorted by GoalID
    Delete(goalID string) error                    // durable tombstone
    Compact() error                                // atomic snapshot + parent-dir Sync() + journal truncate
}

func NewFileStore(dir string) (*FileStore, error) // *FileStore implements Store
func (fs *FileStore) SetCompactThreshold(n int)
func (fs *FileStore) WithCompactThreshold(n int) *FileStore
```

- **On-disk layout** under `dir`:
  - `journal.jsonl`: append-only, one JSON `Record` per line, `0600`, `fsync`'d per `Save`.
  - `snapshot.json`: a compacted `map[GoalID]Record` index, written atomically (temp file + `fsync` + `os.Rename` + parent-directory `Sync()`) by `Compact`, `0600`.
- **Deep-copy isolation (REQ-193-03):** `FileStore` deep-copies `Record` slices (`Plan`, `Attempts`, `Pending`) on `Save`, `Load`, and `ListInFlight` so caller mutations never alias `FileStore`'s internal index, and `Orchestrator.SweepApprovalTimeouts` synchronizes its read-modify-write under `runStoreMu`.
- **Replay order:** `NewFileStore` reads `snapshot.json` first, then replays `journal.jsonl`, both last-write-wins per `GoalID`. A `Record` with `Deleted == true` is a tombstone that removes the goal and survives replay.
- **Crash-safety (REQ-167-05):** a truncated/partial FINAL journal line (a crash mid-append, no trailing newline) is tolerated and silently dropped; a malformed line anywhere earlier is a fail-loud corruption error naming the file and line number, never a silent reset to empty state (mirrors `router.LoadState`'s "state file may be corrupted" convention).
- **Atomic and automatic compaction (REQ-167-06, REQ-193-03):** `Compact` only truncates the journal AFTER the snapshot rename and parent-directory `Sync()` succeed; a failure before the rename leaves `snapshot.json`/`journal.jsonl` byte-for-byte unchanged. `FileStore` automatically runs compaction once journal operations reach `compactThreshold` (default `DefaultCompactThreshold = 256`, configurable via `SetCompactThreshold`).
- **Terminal statuses:** `StatusCompleted` and `StatusFailed` are excluded from `ListInFlight`; `StatusPending`/`StatusRunning`/`StatusAwaitingApproval`/`StatusNeedsHuman` are in-flight.
- **Leaf isolation (F-015):** `internal/runstore` imports only stdlib. Enforced by `make fitness-runstore-isolation`.

---

### `internal/skill` seam (general skill system)

A stdlib-only leaf that adds a governance/selection layer above `internal/recipe` execution strategies (ADR 066, ADR 067, tasks 176 and 191). A skill is a governed capability that declares which `recipe.Recipe` it executes through; the recipe still owns the execution factories. At runtime, `StructuredPlanner` actively resolves skills via `skill.SelectForGoal` before recipe dispatch (falling back to `DefaultRecipeName`). Four built-in skills are registered at orchestrator init: `coding-agent`, `docs-fix`, `agent-builder-worker`, and `general-task` (tasks 177, 183, 191).

```go
type Manifest struct {
    Name                string   // unique registry key + human name; matched by SelectForGoal
    Description         string   // human summary; also matched by SelectForGoal
    Keywords            []string // natural-language words/phrases matched on word boundaries by SelectForGoal
    RecipeName          string   // the recipe.Register name this skill executes through
    RequiredPermissions []string // declared now, enforced by a follow-on
    GateChecks          []string // declared now, enforced by a follow-on
}

func Register(name string, m Manifest) error // ERROR (not panic) on a duplicate name
func Select(name string) (Manifest, error)   // descriptive not-found error
func List() []string                         // registered names, sorted
func Registry() map[string]Manifest          // snapshot copy of the live registry
// Pure deterministic selection: evaluates specialized non-fallback skills in sorted key
// order ahead of fallback, matching goalText case-insensitively on word/phrase boundaries
// against Name, Keywords, and Description; no match -> registry[fallback].
func SelectForGoal(goalText string, registry map[string]Manifest, fallback string) (Manifest, error)
```

- **Register errors (not panics)**, unlike `recipe.Register` which panics: skill registration is expected to eventually come from config/discovery (schedule-file precedent, task 175), where a bad entry must surface as a clean startup error, not crash the daemon.
- **Leaf isolation (F-016):** `internal/skill` imports only stdlib (not even `internal/recipe`). Enforced by `make fitness-skill-isolation`.

---

### Secure channel envelope (`internal/envelope`)

Cryptographic primitives for signing, encryption, and replay prevention. Wire-compatible with `agent-mesh` (ADR 045). Pure leaf (F-007): imports only stdlib and `golang.org/x/crypto`.

```go
type Envelope struct {
	From    string `json:"from"`
	To      string `json:"to"`
	Nonce   string `json:"nonce"`   // 24-byte hex (AEAD) or 16-byte hex (agent-mesh)
	TS      string `json:"ts"`      // RFC3339 or Unix timestamp
	Payload string `json:"payload"` // hex-encoded ciphertext or plaintext
	Sig     string `json:"sig"`     // hex-encoded Ed25519 signature
}

func NewNumericTSEnvelope(from, to, nonce string, tsUnix int64, payload string) Envelope
func WithNumericTS(env Envelope) Envelope
func SignMeshCompatible(env Envelope, priv ed25519.PrivateKey) (Envelope, error)
func GenerateNonce() (string, error)
func NowRFC3339() string

func Sign(env Envelope, priv ed25519.PrivateKey) (Envelope, error)
func Verify(env Envelope, pub ed25519.PublicKey) error
func VerifySignedOnly(env Envelope, signPub ed25519.PublicKey, cache *ReplayCache) error
func VerifyAndOpen(env Envelope, signPub ed25519.PublicKey, cache *ReplayCache, recipX25519Priv [32]byte, senderX25519Pub [32]byte) ([]byte, error)

const DefaultReplayCacheMaxEntries = 65536

type ReplayCache struct {
	Window     time.Duration
	MaxEntries int
	/* unexported */
}
func NewReplayCache(window time.Duration) *ReplayCache
func NewReplayCacheWithMax(window time.Duration, maxEntries int) *ReplayCache
func (rc *ReplayCache) Check(nonce string, ts time.Time) error
func (rc *ReplayCache) Len() int
func (rc *ReplayCache) Evict()

var ErrUnknownKey error
var ErrBadSignature error
var ErrReplay error
var ErrReplayedNonce error
var ErrStaleTimestamp error
var ErrDecryptionFailed error
var ErrNilReplayCache error
```

- **Wire compatibility and JCS canonicalization:** `Envelope.UnmarshalJSON` accepts both string `"ts"` and integer `"ts"` (`int64`). `Envelope.MarshalJSON` and `signingBytes` disable HTML escaping (`<`, `>`, `&`) to match RFC 8785 JCS across non-Go `agent-mesh` implementations. `WithNumericTS` and `SignMeshCompatible` convert RFC3339 `TS` strings to Unix integer seconds so `"ts"` marshals as an unquoted JSON integer.
- **Bounded replay cache:** `ReplayCache` enforces `MaxEntries` (default `65536` via `NewReplayCache`, configurable via `NewReplayCacheWithMax`) with `O(1)` amortized expiry eviction (`2xWindow` horizon) and deterministic FIFO eviction under burst saturation.
- **Inbound processing order and strictness:** inbound messages execute (1) signature verify, (2) strict RFC3339 or base-10 integer timestamp parse (`strconv.ParseInt`), (3) fail-closed `ReplayCache` check (returning `ErrNilReplayCache` if `cache == nil`), and (4) AEAD decrypt (`VerifyAndOpen`). Both `VerifyAndOpen` and `VerifySignedOnly` reject trailing-junk timestamps and nil replay caches.
- **Leaf isolation (F-007):** pure leaf absent from the supervisor import graph. Enforced by `make fitness-envelope-isolation`.

---

### Orchestrator↔worker transport (`internal/channel/worker`)

The transport adapter carries work-items and results across the orchestrator↔worker
trust boundary (ADR 042) wrapped in `internal/envelope.Envelope` objects — Ed25519-signed,
X25519+AEAD-sealed, replay-checked. Per ADR 048 the v1 wire is **in-process** (matching
task 081's sequential dispatch), but the envelope is the load-bearing security layer
regardless of the wire (tamper-evidence, provenance, replay resistance, and a ready seam
for a future out-of-process worker). The package is a leaf (F-011): its only direct
`internal/` imports are `internal/envelope`, `internal/supervisor`, and `internal/audit`.

```go
// Sender wraps a payload in a signed+sealed envelope.
type Sender struct{ /* unexported */ }
func NewWorkItemSender(SenderConfig) *Sender // orchestrator → worker (From=orchestrator, To=worker)
func NewResultSender(SenderConfig) *Sender   // worker → orchestrator (From=worker, To=orchestrator)
func (s *Sender) DispatchWorkItem(supervisor.Task) (envelope.Envelope, error)
func (s *Sender) DispatchResult(supervisor.Result) (envelope.Envelope, error)

// Receiver verifies+opens an inbound envelope, then asserts the From/To roles.
type Receiver struct{ /* unexported */ }
func NewWorkItemReceiver(ReceiverConfig) *Receiver // worker side; asserts orchestrator→worker
func NewResultReceiver(ReceiverConfig) *Receiver   // orchestrator side; asserts worker→orchestrator
func (r *Receiver) ReceiveWorkItem(envelope.Envelope) (supervisor.Task, error)
func (r *Receiver) ReceiveResult(envelope.Envelope) (supervisor.Result, error)

// Startup key-material loader (REQ-083-05).
const EnvWorkerSigningKey = "AGENT_BUILDER_WORKER_SIGNING_KEY"
var ErrMissingSigningKey error // NAMED sentinel
func LoadSigningKey() (ed25519.PrivateKey, error)
func NewWorkItemSenderFromEnv(orchXPriv, workerXPub [32]byte) (*Sender, error)

var ErrRoleMismatch error                        // verified envelope From/To ≠ expected direction (task 098 SEC-001)

// From internal/envelope:
var envelope.ErrDecryptionFailed error           // AEAD decrypt failure (Open step); classified in audit as "decryption_failed" (task 154)
```

- **Key roles (mirror the Telegram adapter):** work-items — orchestrator signs (its
  Ed25519 priv) + seals (its X25519 priv → worker X25519 pub); results — worker signs +
  seals (→ orchestrator X25519 pub). A fresh `crypto/rand` nonce per message (from
  `envelope.Seal`), never reused.
- **Inbound ordering + role assertion:** receivers run `envelope.VerifyAndOpen` (verify →
  replay check → open) then assert `env.From`/`env.To` match the expected direction
  before returning the payload (task 098 SEC-001 carry-forward — key separation is not
  relied on alone). On any rejection the receiver returns the zero `Task`/`Result` plus a
  classified error and emits an `audit.ActionChannelReject` event whose `Detail.Reason`
  carries the classification (`bad_signature`, `unknown_key`, `replay_detected`,
  `decryption_failed`, `role_mismatch`); plaintext and key material never appear in the event or in logs.
- **Startup fail-closed (REQ-083-05):** `LoadSigningKey` / `NewWorkItemSenderFromEnv`
  fail at construction (not at first receipt) when `AGENT_BUILDER_WORKER_SIGNING_KEY` is
  unset or names an absent/malformed key file; the error satisfies
  `errors.Is(err, ErrMissingSigningKey)` and names the variable.
- **Integration depth (ADR 048 §1):** v1 wires the transport's startup key-material check
  and the envelope wrap/unwrap seam. Task 086 makes `Orchestrator.dispatchPlan`
  **N-concurrent** (one goroutine per sub-goal) and confirms the shared
  `envelope.ReplayCache` is goroutine-safe under `-race` (083 SEC-001 carry-forward: one
  long-lived shared cache per direction across all workers). Wiring the transport's
  signed envelopes onto the **live** dispatch path (the orchestrator constructing
  `Sender`/`Receiver` around each `runtime.Run` call, with the shared cache) remains a
  follow-on: the `DispatchFunc` seam keeps the live sandbox launch behind a stub so
  concurrency + race-safety are L2-testable in-process, and the envelope sign/verify +
  replay are exercised in `internal/channel/worker` (including a concurrent shared-cache
  test). An out-of-process / cross-host concrete (e.g. agent-mesh A2A, ADR 048 §5) can
  implement the same seam later without changing the orchestrator.
- **Stability:** governed by ADR 048 (extends ADR 042/045). Leaf isolation enforced by
  `make fitness-worker-transport-isolation` (F-011).

---

### Interface: supervisor dispatch lifecycle seams

```go
type ContainmentBox interface {
	Create(Task) (BoxHandle, error)
	Kill(BoxHandle) error
	Teardown(BoxHandle) error
}

type InBoxLoop interface {
	RunInside(ctx context.Context, handle BoxHandle, t Task, streams RunStreams) error
}

func WithTask(task Task) Option
func WithContainmentBox(box ContainmentBox) Option
func WithInBoxLoop(loop InBoxLoop) Option
func WithLogger(logger *slog.Logger) Option
func WithRunRecordPath(path string) Option
func WithRunTimeout(timeout time.Duration) Option
func (s *Supervisor) Run(ctx context.Context) error

type RunStreams struct {
	Stdout  io.Writer
	Stderr  io.Writer
	Command io.Writer
}
```

- **Implementors:** fake boxes and fake in-box loops in tests; concrete containment and loop wiring when runtime backends land.
- **Consumers:** `internal/supervisor.Supervisor`.
- **Stability:** governed by `docs/tasks/test-specs/017-supervisor-dispatch-test-spec.md`, `docs/tasks/test-specs/018-wall-clock-kill-test-spec.md`, and `docs/tasks/test-specs/019-run-log-collection-test-spec.md`.
- **Required behavior:** `Run` dispatches exactly one configured task per call. It creates a box before starting the in-box loop, passes the created `BoxHandle`, task, and host-side stream writers to the loop, and tears the box down exactly once after the loop returns, panics, or exceeds a configured timeout. Missing task, box, or loop dependencies fail before creation. Loop errors and recovered panics are returned after teardown. When `WithRunTimeout` receives a positive duration and the in-box loop exceeds it, the supervisor **cancels the run-scoped child context it threaded into `RunInside`** (task 156), calls `Kill` on the created box, records a timed-out run outcome, then tears down the box; kill errors are joined into the returned error and do not skip teardown. Non-positive timeouts leave the timeout disabled.

  **How the in-flight run is actually terminated (tasks 155–156):** `Run` derives a cancellable child (`runCtx`) of the caller `ctx` and threads `runCtx` — not the raw `ctx` — into `RunInside`. Both termination triggers cancel that **same** `runCtx`: a caller cancel cascades to it automatically (it is a child of `ctx`), and the wall-clock timeout arm calls its cancel function explicitly. A context-aware `Executor.Run` observes the cancellation and terminates its subprocess (`exec.CommandContext`) / HTTP call, which is what unblocks `RunInside` and lets `killAndJoin` complete. The production `ContainmentBox` (`runtime.sandboxBox`) `Kill`/`Teardown` are **intentional no-ops**: no separately-killable box-level process exists in the current architecture (the CLI-shaped executors spawn their subprocess directly), so real termination rides the cancelled context, not a box-level kill. A future real containment box would put its process kill in `Kill`. When `WithRunRecordPath` is configured, stdout/stderr/command writes are persisted as RunRecord NDJSON during the run, the terminal outcome is written, and the file is closed before teardown. Retry and escalation behavior remain outside this seam.

### Concrete wiring: default CLI run runtime

```go
type Config struct {
	TaskRoot         string
	Worktree         string
	ClaudeCLI        string
	ClaudeToken      string
	ClaudeOAuthToken string
	RunRecordPath    string
	RunTimeout       time.Duration
	MaxAttempts      int
	MaxAttemptsSet   bool
	PublishRemote    string
	GitCLI           string
	GitHubCLI        string
	GitToken         string
	GitHubToken      string

	// DispatchedTask (ADR 055 seam 2, task 119; ADR 067, task 189): when non-nil,
	// Run uses this single task as the worker's goal instead of calling the
	// recipe's file-based GoalSourceFactory, and skips tasksource.StatusWriter
	// markdown lookups so synthetic orchestrated sub-goal IDs (e.g. "goal-1-0")
	// never fail before OnRequireApproval fires. Nil for the single-task `run`
	// subcommand (file-discovery and StatusWriter unchanged).
	DispatchedTask *supervisor.Task

	// OnRequireApproval (ADR 065, task 170; ADR 067, task 189): optional hook
	// fired from Run's policy gate require_approval branch ONLY (never a genuine
	// deny), with the dispatched task and the halt reason, BEFORE Run returns nil.
	// Lets the orchestrator (when a RunStore is configured) persist a
	// runstore.PendingApproval, emit a sub-goal approval prompt, and pause further
	// dispatch until ResumeApproval runs. Nil for the single-task `run` subcommand:
	// the require_approval path is byte-for-byte unchanged (REQ-073-01 preserved).
	OnRequireApproval func(task supervisor.Task, reason string)

	// AuditSink (ADR 067, task 188): optional shared audit.Sink injected by
	// orchestrate/daemon (wrapped in a non-sealing worker view) so concurrent
	// workers and the orchestrator serialize onto one hash chain without premature
	// sealing when the first worker exits. When nil, Run constructs a BlockSink
	// from AuditRecordPath / AuditBin as before.
	AuditSink audit.Sink
}

func ConfigFromEnv(getenv func(string) string) (Config, error)
func Run(ctx context.Context, config Config, stdout io.Writer) error
func RunFromEnv(ctx context.Context, stdout io.Writer) error
```

- **`ctx` (ADR 054 §5, task 116):** the leading `context.Context` is the per-worker
  cancel context. `Run` threads it into `Supervisor.Run(ctx)`, where the run-loop
  `select` has a `case <-ctx.Done():` arm beside the wall-clock `case <-timer.C:` arm
  - cancelling `ctx` triggers the **same** `box.Kill`/`Teardown` path the timeout drives
  (`Run` returns `supervisor.ErrRunCancelled`, with any kill error `errors.Join`'d on as
  a teardown leak). The single-task CLI path passes `context.Background()` (no cancel
  trigger; the timeout is the only kill). The orchestrate path passes the goal's derived
  cancel context, so a `cancel <goalID>` tears down that goal's in-flight workers.
- **Goal-source seam (ADR 055 seam 2, task 119):** when `DispatchedTask` is non-nil,
  `Run` bypasses the recipe's file-based `GoalSourceFactory` and seeds a
  `singleTaskSource` from `*DispatchedTask` - the dispatched sub-goal drives the worker.
  When `DispatchedTask` is nil (the `run` subcommand path), `Run` calls the recipe's
  `GoalSourceFactory` as before (tasksource file-discovery, unchanged). The orchestrate
  dispatch closure validates that `Task.ID` and `Task.Spec` are non-blank before setting
  this field; a blank ID or Spec is a hard error that prevents the worker from starting.
- **Concurrent worker isolation (ADR 067, task 188):** when `AuditSink` is non-nil, `Run` reuses it directly rather than constructing an uncoordinated per-worker `BlockSink` over `AuditRecordPath`; `orchestrate`/`daemon` pass a `nonSealingSink` wrapper so worker `Supervisor.Run` calls do not seal the shared `0600` chain before orchestrator shutdown. When `VaultSocket` or `PolicySocket` is empty, `startVault` and `decideGate` allocate dedicated `os.MkdirTemp` socket directories (`ab-vault-*`, `ab-policy-*`) removed on daemon `Stop()` (never PID-named socket paths). When `RouterStatePath` is set and a router was constructed (`rtr != nil`), `Run` persists quota usage via `rtr.MergeAndSaveState(config.RouterStatePath)`; when an explicit `Config.Executor` is injected (`rtr == nil`), `Run` skips router state persistence cleanly without panicking.
- **Consumers:** `internal/cli` uses `RunFromEnv` as the default implementation of `agent-builder run`.
- **Collaborators:** `tasksource.Source` (run-subcommand path) / `singleTaskSource` (orchestrate path), `registry.Catalog` + `router.Router` (`executor.ClaudeCLI`, `executor.AntigravityCLI`, `executor.OllamaNative`, `executor.CodexCLI`, `executor.CompleterExecutor`), production `gate.Gate` / `generaltask.OutputArtifactGate`, `execsandbox.Runner` / `podman.Runner`, supervisor dispatch seams, `loop.RetryingLoop`, and `publisher.GitHubCLI` / `generaltask.ArtifactResultSink`.
- **Required behavior:** required configuration is validated before task selection mutates status or the Executor can start. The runtime selects at most one task, gives that task to the supervisor, publishes only after Executor success plus Gate pass plus non-empty branch capture, and records pick/attempt/verify/publish/finish evidence through the supervisor RunRecord streams when configured.

### Interface: branch publisher

```go
type Publisher interface {
	Publish(context.Context, Request) (Result, error)
}

type Request struct {
	Task     supervisor.Task
	Worktree string
	Branch   string
	Remote   string
}

type Result struct {
	Branch string
	PRURL  string
	PRID   string
}
```

- **Implementors:** `*publisher.GitHubCLI`; tests provide fake git/gh commands or fake publisher seams.
- **Consumers:** default run wiring after a retry outcome succeeds.
- **Stability:** governed by `docs/tasks/test-specs/034-branch-pr-publication-test-spec.md`.
- **Required behavior:** publication is attempted only for a non-blank branch and non-blank remote after the Gate has passed. Publisher failures return errors that make the run non-successful. Configured git/GitHub token values are redacted from externally-visible errors.

### Concrete publisher: `publisher.GitHubCLI`

```go
var (
	ErrBlankBranch   = errors.New("publisher: blank branch")
	ErrBlankRemote   = errors.New("publisher: blank remote")
	ErrInvalidBranch = errors.New("publisher: invalid branch")
	ErrInvalidRemote = errors.New("publisher: invalid remote")
)

type GitHubCLIConfig struct {
	GitPath     string
	GHPath      string
	Worktree    string
	Remote      string
	GitToken    string
	GitHubToken string
}

func NewGitHubCLI(config GitHubCLIConfig) *GitHubCLI
func (p *GitHubCLI) Publish(context.Context, publisher.Request) (publisher.Result, error)
```

- **Worktree and validation contract:** `Publish` resolves `request.Worktree` ahead of `GitHubCLIConfig.Worktree` and sets `cmd.Dir` to that resolved worktree on every `git` and `gh` invocation. Before invoking any subprocess, `Publish` validates `request.Branch` against git ref rules (rejecting leading `-`, `+`, `:`, `/`, `.`, trailing `/` or `.`, `..`, `//`, `@{`, control/whitespace characters, forbidden ref characters, `.lock` components, and protected/reserved targets `main`, `master`, `HEAD`, `@` with `ErrInvalidBranch`) and rejects flag-shaped remotes (`ErrInvalidRemote`).
- **Outbound calls:** `git check-ref-format --branch <branch>` confirms ref validity, followed by `git -c core.hooksPath=/dev/null push <remote> -- <branch>` so untrusted `.git/hooks` inside the worktree never execute on the host. Next, `gh pr view --head <branch> --json url,number,state` reuses an existing PR only when its parsed JSON `state` equals `"OPEN"`; `CLOSED` and `MERGED` PRs are ignored. If `ctx.Err()` is nil and no `OPEN` PR exists, `gh pr create --head <branch> --fill` creates a new PR artifact.
- **Auth and environment contract:** Subprocess `cmd.Env` is scrubbed to a minimal safe git/gh environment whitelist (`PATH`, `HOME`, `TMPDIR`, `USER`, `LOGNAME`, locale, `XDG_CONFIG_HOME`, `GH_CONFIG_DIR`, `GH_HOST`, `SSH_AUTH_SOCK`, TLS cert/proxy vars, plus `GIT_TERMINAL_PROMPT=0` and `GH_PROMPT_DISABLED=1`) so unrelated host secrets do not leak into `git` or `gh`. `GitToken`, when supplied, is passed as `GIT_TOKEN`. `GitHubToken`, when supplied, is passed as `GH_TOKEN` and `GITHUB_TOKEN`. Configured token values are redacted from command output embedded in errors.

### Interface: exec-sandbox `run()` adapter seam

```go
type Runner interface {
	Run(Request) (Result, int, error)
}

type Request struct {
	Command  []string
	Worktree string
	Limits   Limits
	Tier     string    // "bubblewrap" (default) or "gvisor" (ADR 035)
	Wiring   RunWiring // vault/proxy token-brokering wiring (ADR 036); zero value = empty wiring
}

type RunWiring struct {
	VaultSocket   string   // Unix socket path of the running vault daemon
	SecretRefs    []string // opaque vault handles to inject (never plaintext values)
	InjectionMode string   // "proxy" when vault wiring is active; "" otherwise
}

const (
	TierBubblewrap = "bubblewrap"
	TierGvisor     = "gvisor"
)

// ValidTier reports whether tier is a recognized exec-sandbox execution tier.
// The empty string is valid (it means "backend default").
func ValidTier(tier string) bool

type Limits struct {
	WallClockTimeout time.Duration
	MemoryBytes      int64
	CPUCount         int
	PidsLimit        int
	EgressAllowlist  []string
}

type Result struct {
	Stdout   string
	Stderr   string
	Duration time.Duration
}
```

- **Implementors:** `podman.Runner` for the rootless Podman execution-box (ADR 021) and `execsandbox.Runner` for the exec-sandbox block (ADR 035) are production backends wired into the default `agent-builder run` pipeline (runtime selects one based on binary availability); in-process `sandbox.FakeRunner` for tests; `sandboxruntime.Runner` for the retired rented `@anthropic-ai/sandbox-runtime` adapter remains in the tree for reference but is no longer wired into the run pipeline.
- **Consumers:** supervisor construction accepts the interface. Dispatch lifecycle code uses the interface when task execution is implemented.
- **Stability:** governed by ADR 020 and updated with any task that changes contained-run inputs, outputs, or error semantics.
- **Required behavior:** `Command` is argv-style and must contain a non-blank executable at index 0. `Worktree` is the target repo worktree path mounted or made available to the backend (non-empty, must exist, must be a directory). `Limits` is a typed struct, not a map, and carries wall-clock timeout, memory limit, CPU count, process ID limit, and egress allowlist values. `Result` captures stdout, stderr, and duration. The integer return is the process exit code. A non-zero exit code is returned with nil error when the backend ran the command; non-nil error means adapter/backend failure or invalid request.
- **Tier value validation (task 164):** `TierBubblewrap`/`TierGvisor` are the only two recognized tier values; `ValidTier` also accepts `""` (backend default). `internal/runtime`'s policy decide gate calls `ValidTier` on the `tier_select` obligation's value before constructing an allowed `gateOutcome`; an unrecognized tier is treated as a fail-closed halt (the request never reaches this seam), matching the fail-closed posture ADR 038 established for the rest of the policy-decide path.
- **Vault wiring contract (ADR 036, task 066):** `Request.Wiring` carries the vault token-brokering wiring from the trusted host into the box. The **zero-value `RunWiring`** produces empty `wiring.vault_socket`, empty `wiring.injection_mode`, and an empty `run.secret_refs` array — the ADR 035 deferred default, with no behavior change. When populated by `runtime` (only when `AGENT_BUILDER_VAULT_BIN` is set), `Wiring.VaultSocket` is the live vault daemon socket, `Wiring.SecretRefs` are **opaque vault handles** (never plaintext token values), and `Wiring.InjectionMode` is `"proxy"`. The `execsandbox.Runner` maps these onto `wiring.vault_socket`, `run.secret_refs`, and `wiring.injection_mode` in the block's JSON RunRequest; exec-sandbox calls `vault.inject` per handle at spawn time and the egress proxy injects the credential. The raw git/GitHub token values are therefore never present in the RunRequest JSON.

### Concrete backend: `sandboxruntime.Runner`

> **Retained out-of-graph, not in the run pipeline (ADR 021).** This adapter for the rented `@anthropic-ai/sandbox-runtime` (`srt`) backend was removed from the default `agent-builder run` wiring by ADR 021; `internal/runtime` no longer imports it and the `fitness-no-srt` check enforces its absence from the run graph. The interface below is documented for reference only — the live backends are `podman.Runner` and `execsandbox.Runner`.

```go
type Config struct {
	CLIPath string
}

func New(Config) *Runner
func (r *Runner) Run(sandbox.Request) (sandbox.Result, int, error)
```

- **Outbound call:** `srt --settings <temp-settings-json> <Command...>` with `cmd.Dir` set to the validated worktree.
- **Settings contract:** `Limits.EgressAllowlist` is converted from exact `host:port` entries to sandbox-runtime `network.allowedDomains` hostnames; an empty allowlist writes an empty `allowedDomains` list. Filesystem settings allow reads/writes for the worktree, allow writes to temp, deny writes to `.env`, and deny reads from common credential directories.
- **Failure contract:** invalid command, missing/non-directory worktree, malformed allowlist entries, missing `srt`, settings-file failure, and wall-clock timeout return non-nil adapter errors. A wrapped command that exits non-zero returns that exit code with nil adapter error.

### Concrete backend: `podman.Runner`

```go
func New() *Runner
func NewWithLauncher(path string) *Runner
func (r *Runner) Run(sandbox.Request) (sandbox.Result, int, error)
```

- **Outbound call:** `containment/execution-box/run.sh --worktree <path> [--egress-allowlist <tmpfile>] [--] <Command...>` with resource limits passed via environment variables `EXEC_BOX_CPUS`, `EXEC_BOX_MEMORY`, and `EXEC_BOX_PIDS_LIMIT`.
- **Egress allowlist contract:** each allowlist entry is written to a temporary file in `host:port # comment` format; non-commented entries cause the launcher to reject the allowlist. Zero values for memory, CPU, or process ID leave the corresponding env var unset (launcher uses its defaults).
- **Failure contract:** invalid command, blank/missing worktree, and wall-clock timeout return non-nil adapter errors. A launcher that exits non-zero returns that exit code with nil adapter error.

### Concrete backend: `execsandbox.Runner`

```go
func New(binPath string) *Runner
func (r *Runner) Run(sandbox.Request) (sandbox.Result, int, error)
```

- **Outbound call:** `<binary> run` with a JSON RunRequest struct on stdin containing `run.payload` (shell script), `run.profile` (limits and capabilities), `run.tier`, `run.workdir` (absolute host worktree path or "" for no mount), `run.env` (map of environment variables provisioned into the payload), `run.secret_refs` (opaque vault handles; empty array unless vault is enabled), and `wiring` (vault socket, audit socket, origin_map for egress routing, injection_mode). When vault is configured (`AGENT_BUILDER_VAULT_BIN` set), `wiring.vault_socket`, `run.secret_refs`, and `wiring.injection_mode="proxy"` are non-empty and carry the git/GitHub token brokering (ADR 036); otherwise they remain empty.
- **Command form contract:** `Request.Command` is processed by the adapter to extract shell-script bodies: the ADR 032 probe form `["-c", "<script>"]` and the `["/bin/sh", "-c", "<script>"]` form both extract `<script>` directly as the payload; all other forms are shell-quoted. This reflects the block's `/usr/bin/sh /payload.sh` execution model (ADR 032).
- **Toolchain forwarding contract:** when the Go toolchain is discoverable (via `go env GOROOT` or `AGENT_BUILDER_EXEC_SANDBOX_GOROOT`), the adapter adds a `FileRead` capability entry with the toolchain root path. When `AGENT_BUILDER_GATE_TOOLS` is set or the bundled gate-tools directory exists, it is also added to `FileRead.paths`. The adapter populates `run.env["PATH"]` with these directories plus the standard system PATH (`/usr/local/sbin:/usr/local/bin:/usr/sbin:/usr/bin:/sbin:/bin`), enabling in-box resolution of Go toolchain and gate tools (`go`, `gofmt`, `golangci-lint`, `dep-scan`, `code-scanner`).
- **Egress routing contract:** `Request.Limits.EgressAllowlist` entries are forwarded both to a `NetConnect` capability in `run.profile.capabilities` (for the block's egress gate) and to `wiring.origin_map`, which maps hostname → `[host, port]` pairs to allow the block's egress proxy to route allowlisted requests.
- **Worktree mapping contract:** `Request.Worktree` is validated to be an absolute existing directory, then forwarded to `run.workdir` on the block's JSON contract. The block mounts it read-write at `/work` inside the sandbox with the payload's initial working directory set to `/work` (so absolute paths and relative paths starting from repo root both work). An empty `Request.Worktree` is an error (matching Podman backend semantics).
- **Sandbox status contract:** the block returns `sandbox_status` containing `sandbox_id`, `tier`, `duration_ms`, `status` (clean/timeout/degraded/error), and `limits` with optional `degraded` field listing degraded resources. These are surfaced on `Result.SandboxID`, `Result.Tier`, `Result.Status`, and `Result.Degraded` respectively.
- **Failure contract:** invalid command, missing/non-directory worktree, non-executable binary, missing `AGENT_BUILDER_EXEC_SANDBOX_BIN`, malformed JSON, and block errors return non-nil adapter errors. A block that exits non-zero or returns an error field in its JSON output is a loud error. A wrapped command that exits non-zero is returned as exit code with nil adapter error.

### Interface: `tasksource.Source`

```go
func New(fsys fs.FS, roadmapPath string, taskDirs ...string) *Source
func NewMarkdownSource(root string) *Source

func (s *Source) Candidates() ([]Candidate, error)
func (s *Source) Next() (supervisor.Task, bool, error)
```

- **Implementors:** `*tasksource.Source`.
- **Consumers:** supervisor/agent-loop task picking code.
- **Stability:** governed by `docs/tasks/test-specs/010-roadmap-task-source-test-spec.md` and `docs/tasks/test-specs/196-harden-envelope-and-tasksource-test-spec.md`.
- **Required behavior:** the source reads through `fs.FS`, parses task files into deterministic numeric-prefix ID order (`099 < 101 < 1000`), normalizes primary status tokens (`completed`/`done`/`✅`, `active`/`in progress`/`🟡`/`⏳`, `blocked`/`⚠️`, `needs-human`, `ready`/`backlog`/`❌`/`◻️`) while rejecting negated phrases (`"not completed"`), returns the first ready task whose dependencies are completed, and exposes no write-side operation.

### Interface: `tasksource.StatusWriter`

```go
func NewStatusWriter(root string, taskDirs ...string) *StatusWriter

func (w *StatusWriter) WriteStatus(taskID string, status WritableStatus) (StatusWriteResult, error)
```

- **Implementors:** `*tasksource.StatusWriter`.
- **Consumers:** retrying loop status governance code.
- **Stability:** governed by `docs/tasks/test-specs/011-task-status-writer-test-spec.md` and `docs/tasks/test-specs/196-harden-envelope-and-tasksource-test-spec.md`.
- **Required behavior:** the writer exposes only a task ID plus constrained status marker mutation method. It accepts `WritableStatusDone`, `WritableStatusBlocked`, and `WritableStatusNeedsHuman`; it rejects every other status value before writing. It matches `**Status:**` case-insensitively, rewrites exactly one status line to `**Status:** <status>`, persists updates atomically via same-directory non-`.md` temporary file + `Chmod` + `Sync()` + `os.Rename` preserving file permissions, and has no API for arbitrary content replacement.

### Interface: `loop.TaskSource`

```go
type TaskSource interface {
	Next() (supervisor.Task, bool, error)
}
```

- **Implementors:** `*tasksource.Source` and test fakes.
- **Consumers:** `loop.Loop`.
- **Stability:** governed by ADR 012 and `docs/tasks/test-specs/012-agent-loop-test-spec.md`.
- **Required behavior:** returns one ready task plus `ok == true`, no task plus `ok == false`, or an error before any executor attempt begins.

### Interface: `loop.Loop`

```go
func New(source TaskSource, executor supervisor.Executor, verifier supervisor.Gate, worktreePath string) (*Loop, error)

func (l *Loop) RunOnce() (Outcome, error)
```

- **Implementors:** `*loop.Loop`.
- **Consumers:** callers that need one inside-the-box loop cycle and escalation-policy consumers.
- **Stability:** governed by ADR 012 and `docs/tasks/test-specs/012-agent-loop-test-spec.md`.
- **Required behavior:** `RunOnce` records explicit state transitions, invokes the Executor only after a task is picked, invokes the Gate only after a successful executor attempt, returns `done` with the Executor branch only when the Gate passes, and returns `fail` without retry or escalation policy decisions when the Executor or Gate fails.

### Interface: `ingestion` boundary

```go
type Guard interface {
	DecideContent(context.Context, ContentCandidate) (Decision, error)
	DecideToolCall(context.Context, ToolCallCandidate) (Decision, error)
}

func NewContentCandidate(ContentInput) (ContentCandidate, error)
func NewToolCallCandidate(ToolCallInput) (ToolCallCandidate, error)

func NewBroker(guard Guard, timeout time.Duration) Broker

func (b Broker) ReviewContent(context.Context, ContentCandidate) ContentReview
func (b Broker) ReviewToolCall(context.Context, ToolCallCandidate) ToolCallReview

func (r ContentReview) Release() (ContentCandidate, bool)
func (r ToolCallReview) Release() (ToolCallCandidate, bool)
```

- **Implementors:** `internal/ingestion.Broker`; fake guards in tests; the task 025 armor adapter implements `Guard`.
- **Concrete adapter:** `armor.Guard` implements this interface by invoking an external armor-compatible runner.
- **Consumers:** inside-the-box agent loop and executor-facing harness code when web-ingestion or tool-call events are exposed.
- **Stability:** governed by ADR 024, `docs/tasks/test-specs/024-ingestion-tool-call-boundary-test-spec.md`, and task 190.
- **Required behavior:** content candidates validate optional `SourceURI` (empty `SourceURI` denotes direct user input such as Telegram channel text routed to `armor check input --json`; non-empty `SourceURI` must use `http` or `https`), media type, content bytes, retrieval metadata, provenance, and stable correlation ID before executor context. `executorharness.HandleWebContent` enforces non-blank `SourceURI` (`ErrBlankSourceURI`) for web content events. Tool-call candidates validate tool name, JSON arguments, optional target URI, provenance, and stable correlation ID before execution. The broker invokes the configured guard and releases a candidate only for a valid `allow` decision matching the candidate kind and ID. Guard error, timeout, unavailable guard, malformed result, and explicit `block` or `quarantine` decisions never release the candidate.

### Interface: executor ingestion harness

```go
type TraceRecorder interface {
	RecordTrace(TraceEvent)
}

type ContentContinuation func(context.Context, ContentRelease) error
type ToolExecutor func(context.Context, ToolCallRelease) error

func New(executorharness.Config) executorharness.Harness
func NewArmorGuarded(executorharness.ArmorConfig) executorharness.Harness

func (h Harness) HandleWebContent(context.Context, WebContentEvent, ContentContinuation) ContentResult
func (h Harness) HandleToolCall(context.Context, ToolCallEvent, ToolExecutor) ToolCallResult

func (r ContentRelease) Candidate() (ingestion.ContentCandidate, error)
func (r ContentRelease) Content() ([]byte, error)
func (r ToolCallRelease) Candidate() (ingestion.ToolCallCandidate, error)
func (r ToolCallRelease) Arguments() (json.RawMessage, error)
```

- **Implementors:** `internal/executorharness.Harness`; tests provide fake guards, trace recorders, continuations, and tool executors.
- **Consumers:** inside-the-box executor-facing wiring that receives web content or tool-call requests before executor context/tool execution.
- **Stability:** governed by ADR 024, `docs/tasks/test-specs/027-executor-ingestion-tool-harness-test-spec.md`, and `docs/tasks/test-specs/026-armor-ingestion-wiring-test-spec.md`.
- **Required behavior:** each web-content event requires a non-blank `http`/`https` `SourceURI` and is converted to an `ingestion.ContentCandidate` before continuation, and each tool-call event is converted to an `ingestion.ToolCallCandidate` before execution. The harness calls the broker before any continuation/executor callback. Only matching `allow` decisions produce valid opaque release values. Invalid event inputs, fail-closed broker outcomes, nil callbacks, and externally constructed release values do not reach executor use. `NewArmorGuarded` wires the harness to `armor.NewGuard` and `ingestion.NewBroker` so armor `block`, `quarantine`, allow-with-findings, unavailable, or timeout results do not reach executor use.

### Interface: armor guard adapter

```go
type Runner interface {
	Run(context.Context, Request) (Response, error)
}

type ProcessRunner struct {
	Command        []string
	SubcommandMode bool
}

type Config struct {
	Runner         Runner
	Command        []string
	SubcommandMode bool
	Timeout        time.Duration
}

func NewGuard(Config) Guard

func ParseResponse([]byte) (Response, error)

func (g Guard) DecideContent(context.Context, ingestion.ContentCandidate) (ingestion.Decision, error)
func (g Guard) DecideToolCall(context.Context, ingestion.ToolCallCandidate) (ingestion.Decision, error)
```

- **Implementors:** `armor.Guard`; `armor.ProcessRunner`; test fakes implementing `armor.Runner`.
- **Consumers:** ingestion broker configuration, Telegram inbound `ContentGuard`, and executor-facing wiring.
- **Stability:** governed by ADR 024, `docs/tasks/test-specs/025-armor-guard-adapter-test-spec.md`, and tasks 180, 190.
- **Required behavior:** the adapter sends candidate data through an external invocation seam as JSON-compatible `armor.Request` or real `armor` CLI subcommands, consumes `armor.Response`, and returns `ingestion.Decision`. When `ProcessRunner.Command` has length 1 and basename `armor` (or `Config.SubcommandMode` / `ProcessRunner.SubcommandMode` is enabled), `ProcessRunner` passes real CLI subcommands (`check input --json` when `SourceURI` is empty, `check fetched --url <uri> --json` when `SourceURI` is non-empty, or `check tool --tool-name <name> --json` for tool calls) with raw content or tool arguments on stdin. For custom test scripts, `ProcessRunner` pipes bare `armor.Request` JSON to stdin. In either mode, exit code 100 with valid JSON stdout is treated as a valid policy block rather than an execution crash. `ParseResponse` and `mapResponse` support both legacy `{"decision": "allow"|"block"|"quarantine"}` and real `armor` CLI `{"verdict": "pass"|"advisory"|"block"|"error", "signal_id": ..., "message": ...}` shapes (`"pass"` and `"advisory"` map to `allow`; `"block"` maps to `block` with `signal_id`/`message` preserved as findings and reason; `"error"` or unknown verdicts fail closed). Missing command, runner error, context timeout, non-zero process exit (other than 100 with valid block JSON), malformed JSON, and explicit armor error responses map to fail-closed `block` decisions without returning adapter errors.

### Interface: `loop.RetryingLoop`

```go
type StatusWriter interface {
	WriteStatus(taskID string, status tasksource.WritableStatus) (tasksource.StatusWriteResult, error)
}

type EscalationHook func(EscalationRequest) (supervisor.Executor, error)

type EscalationRequest struct {
	Task            supervisor.Task
	Attempt         int
	Outcome         loop.Outcome
	CurrentExecutor supervisor.Executor
}

type RetryPolicy struct {
	MaxAttempts int
	Escalate    EscalationHook
}

func NewRetryPolicy(maxAttempts int, hook EscalationHook) (RetryPolicy, error)

func BootstrapEscalationHook(EscalationRequest) (supervisor.Executor, error)

func NewRetryingLoop(source TaskSource, executor supervisor.Executor, verifier supervisor.Gate, worktreePath string, statusWriter StatusWriter, policy RetryPolicy) (*RetryingLoop, error)

func (l *RetryingLoop) RunOnce() (RetryOutcome, error)
```

- **Implementors:** `*loop.RetryingLoop`; test fakes implement `loop.StatusWriter`, `supervisor.Executor`, and `supervisor.Gate`.
- **Consumers:** future inside-the-box runtime wiring and supervisor dispatch lifecycle.
- **Stability:** governed by ADR 013 and `docs/tasks/test-specs/013-escalation-retry-policy-test-spec.md`.
- **Required behavior:** `MaxAttempts` is non-negative. `MaxAttempts == 0` escalates immediately without Executor or Gate attempts. Positive values bound Executor attempts exactly. Failed non-terminal attempts invoke `EscalationHook`, and the returned Executor is used for the next attempt. Exhausted failures write `needs-human` through `StatusWriter`; success before exhaustion returns done without a status write.

---

## Extension points

- Gate checks are extended by registering additional `gate.Step` implementations with `gate.New(steps ...Step)`. Registration rejects nil, blank-name, and duplicate-name steps.
- Task-source input locations are supplied by constructing `tasksource.Source` with a different `fs.FS`, roadmap path, or task directory list.
- Retry escalation behavior is extended by providing a different `loop.EscalationHook`. `loop.BootstrapEscalationHook` returns the current Executor; router-like hooks can return a different Executor for the next attempt.

### Executable artifact: L6 host preflight doctor

```bash
scripts/l6-preflight.sh
make l6-preflight
```

- Operator-invoked diagnostic. Checks all prerequisites from `docs/plans/phase0-l6-verification-checklist.md` and emits a structured readiness report.
- **Not a gate prerequisite.** `make l6-preflight` is in `.PHONY` but is not listed as a prerequisite of `make check` or `make fitness`.
- **Output format:** one row per prerequisite: `PASS <name>`, `FAIL <name> - <hint>`, or `MISSING <name> - <hint>`. Final line is `READY` (exit 0) or `NOT READY` (exit 1).
- **Prerequisites checked (in order):** tool presence via `command -v` for `podman`, `runsc`, `bwrap`, `claude`, `gh`; rootless Podman via `podman info`; git remote configured via `git remote -v`; `make check` green; `make fitness` green.
- **rootless-Podman detection:** if `podman info` exits non-zero or prints a value other than `true`, the `podman-rootless` row reports `FAIL` with a rootless configuration hint.
- **Testability seam (REQ-043-05):** setting `L6_PREFLIGHT_PATH` to a directory of stub binaries replaces PATH entirely for the script's duration. This allows TC-043-01 through TC-043-04 to run with only stub binaries and no live host tooling.

### Executable artifact: L6 probe harness and evidence collector

```bash
scripts/l6-probe.sh [--dry-run] [--help]
make l6-probe
```

- Operator-invoked evidence collector. Runs (or in `--dry-run` simulates) all 10 Phase 0 L6 probe steps in the closing order from `docs/plans/phase0-l6-verification-checklist.md`: 014 -> 015 -> 016 -> 021 -> 030 (ledger) -> 022 -> 028 -> 033 -> 034 -> 032.
- **Not a gate prerequisite.** `make l6-probe` is in `.PHONY` but is not listed as a prerequisite of `make check` or `make fitness`.
- **Preflight gate:** calls `scripts/l6-preflight.sh` before running any real probes and exits non-zero with an informative message (referencing `make l6-preflight`) if preflight is NOT READY. `--dry-run` bypasses the preflight gate.
- **Gating rules (per-probe prerequisites):**
  - 014, 015, 016, 033: require `podman` on PATH and rootless Podman; 016 also requires `runsc`.
  - 021: requires `bwrap` (`srt` retired).
  - 022, 028: require `claude` CLI and either `ANTHROPIC_API_KEY` or `CLAUDE_CODE_OAUTH_TOKEN`.
  - 034: requires `gh` (authenticated) and a configured git remote.
  - 032: requires all of the above (capstone).
  - 030 (ledger update): requires 014, 015, 016, and 021 to have all completed without SKIP or FAIL; if any are SKIP, 030 is also SKIP.
- **SKIP semantics:** a missing prerequisite marks the probe as `SKIP` with a recorded reason; execution continues; exit 0. A SKIP is not a FAIL.
- **Evidence file:** written after each run (real or `--dry-run`) to a fixed path: `docs/plans/l6-evidence.txt` (override with `L6_EVIDENCE_FILE`). Contains 10 rows (one per closing-order step), pipe-delimited: `TASK-<id> | <command> | <output-line> | <status> [| SKIP-REASON: <reason>]`. Paste-ready for the `Verified by` column of `docs/tasks/test-specs/coverage-tracker.md`.
- **Output format (stdout):** one line per probe: `[<id>] <STATUS>   <detail>`.
- **Testability seam (REQ-044-05):** setting `L6_PROBE_PATH` to a directory of stub binaries replaces PATH entirely for the script's duration. `L6_EVIDENCE_FILE` overrides the evidence file path. `--dry-run` exercises all ordering, gating, and evidence-file logic without invoking real probe commands. TC-044-01 through TC-044-04 run with only stub binaries and no live host tooling.

### Executable artifact: execution-box launcher

```bash
containment/execution-box/run.sh [--worktree PATH] [--workload agent|dev] [--runtime runc|runsc|kata] [--gate-tools PATH] [--probe] [--egress-probe] [--egress-allowlist PATH] [--print-runtime-plan] [--print-egress-plan] [--print-toolchain-plan] [--name NAME] [--image IMAGE] [-- COMMAND...]
```

- `--worktree PATH` mounts the supplied repo worktree at `/work`; default is the current directory.
- `--workload agent|dev` selects the workload tier used for default OCI runtime mapping. `agent` defaults to `runsc`; `dev` defaults to `runc`.
- `--runtime runc|runsc|kata` overrides the workload default and is passed to Podman as `--runtime`. On the rootless egress (pod) path, the workload runtime resolves to `runc` regardless of the agent-tier `runsc` default or an explicit `--runtime` value (because gVisor's gofer cannot join a rootless pod userns — ADR 030). Non-networked paths (`--probe`, plain workload runs) keep the selected runtime unchanged. If an operator explicitly passes `--runtime runsc` together with an egress-path run (`--egress-probe` or a workload in an egress pod), the launcher fails loudly with an ADR-030 error message and does not launch any workload.
- `--gate-tools PATH` overrides the host artifact directory containing executable `golangci-lint`, `dep-scan`, and `code-scanner`. The launcher validates the directory before Podman starts and mounts it read-only at `/opt/agent-builder/gate-tools`.
- `--probe` runs the containment probe and prints `TC-001` through `TC-005` PASS/FAIL output plus host-side resource inspection for `TC-003` (load-bearing CPU/memory/PID/SHM limits verified via `podman inspect`; storage-quota state reported from the launcher's enforceability detection — `podman` 5.x does not portably expose `StorageOpt` via inspect on non-XFS hosts, so it is not inspected — see ADR 027), host-side runtime inspection for `TC-016`, in-box `TC-016-RUNTIME` output, and Gate tool path/version evidence for `go`, `gofmt`, `golangci-lint`, `dep-scan`, and `code-scanner`. When the runtime is `runsc`, the probe also runs a trivial `go build` and prints `TC-016-GO`. When the storage quota was applied, `TC-003 PASS` carries `storage quota applied (size=…)`; on non-XFS hosts it carries `storage quota not enforced on this host`. **In-box cap-visibility contract (TC-003, runtime-aware — ADR 028):** under `runc` (and any runtime that is not `runsc`) all three caps (cpu, memory, pids) must be visible in-box (`cpu.max`/`memory.max`/`pids.max` or their cgroup-v1 fallbacks); `TC-003 FAIL` is printed if any is absent. Under `runsc` (gVisor), the in-box check requires only the memory cap to be visible in-box; cpu and pids are verified by the launcher's authoritative host-side `podman inspect` (which already fails the probe if NanoCpus=0 or PidsLimit=-1). The `runsc` PASS line names cpu/pids as host-side-authoritative (`TC-003 PASS: memory cap visible in-box; cpu/pids caps verified host-side under runsc …`). The relaxed path is an explicit `runsc` allowlist — any other runtime (including `kata`, `unknown`, or future runtimes) takes the strict all-three-in-box path. **Probe-path launch-guard contract:** a podman launch failure on `podman start --attach` (exit 125) is reported as "container did not start"; an in-box probe non-zero exit (any exit ≠ 125) is reported as "probe failed: in-box probe exited non-zero" and is never mislabeled as a launch failure (ADR 028).
- `--egress-probe` runs the egress allowlist probe and prints allowlisted success (`TC-003`) and non-allowlisted/direct-IP denial (`TC-004`) lines. The sidecar applies an idempotent nftables ruleset and has write access to a transient per-run egress-state readiness directory for rootless pod operations (ADR 029). The workload runs under `runc` on the rootless egress path (gVisor unavailable per ADR 030). The allowlist entries are declared as `--add-host` on `podman pod create` (not on the workload member) so the pod resolves allowlisted hosts while the workload runs `--dns none`. If an operator passes `--runtime runsc` explicitly, the launcher fails loudly with an ADR-030 message before any workload launches.
- `--egress-allowlist PATH` overrides the plain-text allowlist file; `EXEC_BOX_EGRESS_ALLOWLIST` provides the default override.
- `--egress-allow-host HOST:PORT`, `--egress-deny-host HOST:PORT`, and `--egress-deny-ip HOST:PORT` override runtime egress probe targets.
- `--print-runtime-plan` validates and prints the resolved workload/runtime/source without requiring Podman.
- `--print-egress-plan` validates and prints the parsed allowlist without requiring Podman.
- `--print-toolchain-plan` validates and prints the Gate toolchain plan without requiring Podman.
- `--name NAME` sets the temporary container-name prefix.
- `--image IMAGE` overrides the local image tag; `EXEC_BOX_IMAGE` provides the default override.
- `COMMAND...` runs inside `/work`; when omitted, the launcher starts `/bin/sh`.
