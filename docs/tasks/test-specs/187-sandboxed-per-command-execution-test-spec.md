# Test Spec 187: Execute executors and gate steps per command inside `sandbox.Runner` and stop retries on cancel

**Linked task:** [`docs/tasks/completed/187-sandboxed-per-command-execution.md`](../completed/187-sandboxed-per-command-execution.md)
**Written:** 2026-12-30
**Status:** ready for implementation

## Context

`runtime.Run` currently passes a `sandboxBox` that runs `/bin/sh -c true` once during `Create` and then executes every CLI executor (`claude`, `agy --dangerously-skip-permissions`, `codex --approval-policy never-require`), `ollamatoolset` shell tool, and `Gate` command directly on the host OS. Separately, `Loop.RunOnce` and `RetryingLoop.RunOnce` convert context cancellation and timeouts into retryable `OutcomeFail` results, burning retry quota and writing `needs-human` on cancel.

## Requirements coverage

| Req ID | Description | Test cases |
|--------|-------------|------------|
| REQ-187-01 | CLI executors (`ClaudeCLI`, `AntigravityCLI`, `CodexCLI`) and `ollamatoolset` `run_command` execute through an injected `sandbox.Runner` with populated `Limits`, `Tier`, and `Wiring` when assembled by `runtime.Run`; unsandboxed host calls never pass `--dangerously-skip-permissions` or `--approval-policy never-require` or leak unrelated host env vars. | TC-187-01, TC-187-02 |
| REQ-187-02 | Production `Gate` steps assembled in `runtime.Run` execute inside `sandbox.Runner` invocations separate from the executor invocation, preserving `F-003` supervisor isolation. | TC-187-03 |
| REQ-187-03 | `ollamatoolset` prevents symlink-ancestor directory creation outside `worktree`, rejects host-escape `go`/`git`/`golangci-lint` flags, threads `context.Context` into tool calls, and deletes `.agent-branch` before `OllamaNative` commits. | TC-187-04, TC-187-05 |
| REQ-187-04 | `Loop.RunOnce` and `RetryingLoop.RunOnce` abort immediately when `ctx.Err() != nil` without running further retry attempts, invoking the escalation hook, recording extra dispatches, or marking the task `needs-human`. | TC-187-06 |
| REQ-187-05 | All fitness checks (including `F-003`, `F-004`, `F-008`) and `-race` tests pass. | TC-187-07 |

## Test cases

### TC-187-01: `runtime.Run` routes CLI executor commands through `sandbox.Runner` with policy tier and Vault wiring

- **Requirement:** REQ-187-01
- **Level:** L5 (`internal/runtime/sandbox_exec_187_test.go`)
- **Step:** Configure `runtime.Run` with a recording `sandbox.Runner` (via fake `exec-sandbox` binary), `PolicyBin` returning `tier_select="gvisor"`, and `VaultBin` returning brokered handles; run once with a `claude-cli` entry and once with an `antigravity-cli` entry.
- **Expected:** The recording `exec-sandbox` binary receives the actual `claude -p ...` and `agy --print ...` commands (not merely `sh -c true`), carrying `tier == "gvisor"`, non-empty `VaultWiring`, and configured `WallClockTimeout` / egress allowlist. Mutation check: removing the runner injection from `buildExecutorForEntry` causes zero executor commands to reach the fake `exec-sandbox` binary and fails the test.

### TC-187-02: Unsandboxed `AntigravityCLI` and `CodexCLI` refuse or omit skip-permission flags and scrub host env

- **Requirement:** REQ-187-01
- **Level:** L2 (`internal/executor/sandbox_runner_187_test.go`)
- **Step:** Construct `AntigravityCLI` and `CodexCLI` directly without a `sandbox.Runner` while setting `AGENT_BUILDER_TELEGRAM_BOT_TOKEN=secret-tg` and `GITHUB_TOKEN=secret-gh` in env, and invoke `Run`.
- **Expected:** Direct host execution fails closed requiring a `sandbox.Runner` (or omits `--dangerously-skip-permissions` / `--approval-policy never-require` when an explicit unsandboxed test seam is used), never forwards `AGENT_BUILDER_TELEGRAM_BOT_TOKEN` or `GITHUB_TOKEN`, and omits `"--model", ""` when `ModelID` is blank.

### TC-187-03: `runtime.Run` runs `Gate` verification commands inside fresh `sandbox.Runner` calls

- **Requirement:** REQ-187-02
- **Level:** L5 (`internal/runtime/sandbox_exec_187_test.go`)
- **Step:** Drive `runtime.Run` against a fixture worktree and fake `exec-sandbox` binary that logs every `RunRequest` JSON line.
- **Expected:** After the executor `RunRequest` finishes, each gate step (`code-scanner`, `dep-scan`, `go build`, `go vet`, `go test`, `gofmt`, `golangci-lint`) appears as a subsequent `exec-sandbox` `RunRequest` targeting the worktree; `make fitness-supervisor-isolation` passes.

### TC-187-04: `ollamatoolset` blocks symlink-ancestor `MkdirAll` escape and dangerous tool flags

- **Requirement:** REQ-187-03
- **Level:** L2 (`internal/executor/ollamatoolset/toolset_187_test.go`)
- **Step:** (a) Create symlink `<worktree>/escape -> <outsideDir>`, then call `write_file` with path `"escape/newsubdir/pwn.txt"`. (b) Call `run_command` with `["go", "run", "."]`, `["go", "test", "-exec=sh", "./..."]`, `["go", "generate", "./..."]`, `["git", "-C/tmp", "status"]`, `["git", "-ccore.sshCommand=id", "fetch"]`, and `["git", "--git-dir=/tmp/.git", "status"]`.
- **Expected:** (a) `write_file` rejects the path and `<outsideDir>/newsubdir` does not exist on disk. (b) Every listed `run_command` invocation is rejected before process execution, and allowed commands execute via the configured `sandbox.Runner` / `context.Context`.

### TC-187-05: `OllamaNative` removes `.agent-branch` before committing worktree changes

- **Requirement:** REQ-187-03
- **Level:** L5 (`internal/executor/ollama_native_187_test.go`)
- **Step:** Run `OllamaNative.Run` against a real `git init` temp worktree with a scripted `Chatter` that edits `foo.go` and calls `finish_branch` (`"task/187-clean"`).
- **Expected:** `Result{Branch: "task/187-clean", OK: true}`, `git show --name-only HEAD` lists `foo.go` and does not include `.agent-branch`, and `<worktree>/.agent-branch` does not remain on disk.

### TC-187-06: Context cancellation or timeout halts `RetryingLoop` immediately without burning retries or writing `needs-human`

- **Requirement:** REQ-187-04
- **Level:** L5 (`internal/runtime/cancel_retry_187_test.go`)
- **Step:** Run `Supervisor.Run(ctx)` with `MaxAttempts: 3`, a 2-entry router catalog (`tier-1`, `tier-2`), a recording `StatusWriter`, and an executor that blocks until `ctx.Done()`; cancel `ctx` (sub-case A) or let a `50ms` `RunTimeout` fire (sub-case B).
- **Expected:** Total executor invocations == `1` (not `3`), `tier-2` receives `0` dispatches (`Usage == 0`), `StatusWriter` receives `0` `needs-human` writes, and `Supervisor.Run` returns `ErrRunCancelled` (A) or `ErrRunTimedOut` (B).

### TC-187-07: Full fitness and test regression

- **Requirement:** REQ-187-05
- **Level:** L3
- **Step:** Run `go test -race -count=1 ./internal/executor/... ./internal/loop/... ./internal/runtime/... ./internal/supervisor/... && make check`.
- **Expected:** All tests and fitness checks pass (`All checks passed.`).

## Verification plan

- **Highest level achievable:** L5 end-to-end `runtime.Run` and `Supervisor.Run` tests against a recording `exec-sandbox` binary shim and real git worktrees.
- **Command:** `go test -race -count=1 ./internal/executor/... ./internal/loop/... ./internal/runtime/... ./internal/supervisor/... && make check`
