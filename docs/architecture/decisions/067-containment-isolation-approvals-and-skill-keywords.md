# ADR 067: Per-command sandbox execution, worker worktree isolation, unified approval grammar, and skill keywords

**Status:** accepted
**Date:** 2026-12-30

**Motivated by:** the post-Task-184 codebase completeness and security audit (Tasks 185 through 197), which surfaced four architectural gaps across containment, concurrent orchestration, human approval routing, and skill selection (including the ADR 066 `SelectForGoal` re-evaluation trigger).

## Context

1. **Host-side executor and gate execution despite sandbox probing.** `sandboxBox.Create` in `internal/runtime/run.go` previously ran `sandbox.Runner.Run` once with `/bin/sh -c true` and then ran `Executor.Run` (including autonomous CLI harnesses) and `Gate.Verify` directly on the host OS. `exec-sandbox run` is a stateless one-shot CLI runner rather than a persistent daemon container.
2. **Shared mutable workspace and control-plane state under concurrency.** Under `MAX_GOALS > 1` or `MAX_WORKERS > 1`, concurrent workers mutated one shared `Worktree` checkout, swapped one global `*planScopedPolicy` daemon, collided on PID-derived Unix socket filenames, opened competing `audit.BlockSink` writers on one hash-chain file, and truncated router quota state non-atomically.
3. **Disconnected approval checkpoints and Telegram plaintext friction.** Plan-level `pauseForApproval` had no live caller for `Orchestrator.ResumeWithFold`, sub-goal `require_approval` collided with `ConfirmAndPlanToCompletion` retry loops and `runControlLoop` switch routing, `authz.DecidePairing` hijacked `approve`/`deny` in Telegram pairing mode, and Telegram plaintext modes (`allowlist`, `pairing`, `open`) unnecessarily demanded five Ed25519/X25519 hex keys while failing to cache outbound bot prompt `message_id`s.
4. **ADR 066 skill-selection re-evaluation trigger.** Once `docs-fix` (Task 178) and `general-task` (Task 183) joined `coding-agent`, `skill.SelectForGoal`'s full-`Description` substring scan failed to match natural-language prompts that did not repeat the literal manifest description verbatim.

## Decision

### 1. Per-command `sandbox.Runner` execution from the host control loop (Tasks 185, 186, 187)

Keep `Supervisor`, `RetryingLoop`, `Vault`, `Policy`, `AuditSink`, and `GitHubCLI.Publish` on the host (`F-003` preserved), and invoke `sandbox.Runner.Run` per command for untrusted execution:

- Each CLI executor invocation (`ClaudeCLI`, `AntigravityCLI`, `CodexCLI`) and each `ollamatoolset` `run_command` call dispatches through `sandbox.Runner.Run` carrying `Limits`, policy `tier_select`, and `Vault` `RunWiring`.
- Each `Gate` verification step executes in a fresh `sandbox.Runner.Run` invocation after the executor returns, with `CodeScannerStep` and `DepScanStep` ordered ahead of Go build and test steps.

### 2. Per-sub-goal worktrees, per-plan policy daemons, and one shared non-sealing audit sink (Task 188)

Isolate concurrent goals and workers across four seams:

- Orchestrated coding sub-goals allocate an ephemeral detached git worktree (`git worktree add --detach`) removed on completion (`git worktree remove --force`), and `general-task` sub-goals allocate a dedicated `os.MkdirTemp` directory per sub-goal.
- `planScopedPolicy` maintains per-`GoalID` policy daemons in temporary socket directories, and per-worker `Vault` and `Policy` instances use unique `os.MkdirTemp` Unix sockets when explicit socket paths are unset.
- `assembleOrchestrate` injects one shared `audit.Sink` into workers via a non-sealing wrapper (`Seal()` runs once at orchestrator shutdown), and `Router.SaveState` writes atomically under path-synchronized read-modify-write locking.

### 3. Arity-disambiguated approval grammar and keyless Telegram plaintext replies (Tasks 189, 190)

Separate clarification, plan approval, sub-goal approval, and sender pairing into distinct grammars:

- `confirm <goalID>` remains dedicated to `StateClarifying -> StatePlanning`.
- 2-token `approve <goalID>` / `deny <goalID>` (or bare `approve` / `deny` reply-to on Telegram) resolves plan-level `StateAwaitingApproval` via `Orchestrator.ResumeWithFold`.
- 3-token `approve <goalID> <taskID>` / `deny <goalID> <taskID>` (or `approve <taskID>` / `deny <taskID>` reply-to on Telegram) resolves sub-goal `require_approval` via `Orchestrator.ResumeApproval` and continues remaining halted sibling sub-goals.
- Telegram sender onboarding in `ModePairing` uses `pair approve <userID>` and `pair deny <userID>`.
- Telegram `allowlist`, `pairing`, and `open` modes require no envelope keys, deliver UTF-8 4096-rune-chunked plaintext replies to the originating `chat_id`, and cache outbound `(chatID, message_id) -> goalID` mappings for reply threading. Sealed `ReplyAdapter` and the five hex keys apply only to `envelope` mode.

### 4. Word-boundary `Manifest.Keywords` on the `internal/skill` leaf (Task 191)

Extend `skill.Manifest` with `Keywords []string` while keeping `internal/skill` a stdlib-only leaf (`F-016`):

- `SelectForGoal` matches case-insensitive keywords on word/phrase boundaries in deterministic skill order, evaluating specialized non-fallback skills ahead of the fallback skill.
- Explicit `<recipe>:` sub-goal prefixes and `LLMPlanner` recipe assignments continue to bypass keyword fallback.

## Consequences

- Untrusted code and toolchain steps run inside `exec-sandbox` or `podman` per command without introducing a persistent container daemon or adding executor dependencies to `internal/supervisor`.
- Parallel goals and workers can execute concurrently in `orchestrate` and `daemon` without git worktree corruption, policy socket collisions, early audit sealing, or lost quota increments.
- Operators get one consistent approval vocabulary across stdin and Telegram, and plaintext Telegram deployments no longer require generating unused Ed25519/X25519 keys.
- `internal/skill` resolves natural-language non-coding and docs goals deterministically without breaking `F-016` leaf isolation.
