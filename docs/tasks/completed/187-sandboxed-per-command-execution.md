# Task 187: Execute executors and gate steps per command inside `sandbox.Runner` and stop retries on cancel

**Project:** agent-builder
**Created:** 2026-12-30
**Status:** completed
**Model tier:** deep

## Goal

Replace the `/bin/sh -c true` containment facade in `internal/runtime` with genuine per-command `sandbox.Runner.Run` execution for CLI executors, `ollamatoolset` shell commands, and `Gate` verification steps (carrying `Limits`, policy `tier_select`, and `Vault` `RunWiring`), harden `ollamatoolset` path/command confinement, and stop `RetryingLoop` immediately on context cancellation or timeout.

## Context

`sandboxBox.Create` (`internal/runtime/run.go:1454-1480`) currently invokes `b.runner.Run` only once with `sh -c true` and then runs `Executor.Run` (including `agy --dangerously-skip-permissions` and `codex --approval-policy never-require`) and `Gate.Verify` directly on the host OS. Because `exec-sandbox run` is a stateless one-shot command runner, the clean composition is keeping `Supervisor`, `RetryingLoop`, `Vault`, `Policy`, `AuditSink`, and `Publisher` on the host while routing each executor subprocess and each gate verification command through `sandbox.Runner.Run`.

Separately, `Loop.RunOnce` (`internal/loop/loop.go:132-140`) wraps `ctx.Err()` into a retryable `OutcomeFail`, causing `RetryingLoop.RunOnce` (`internal/loop/retry_policy.go:144-192`) to loop through all remaining attempts, burn router quota, and mark the task `needs-human` on cancellation or wall-clock timeout.

## Requirements

| Req ID | Description | Priority |
|--------|-------------|----------|
| REQ-187-01 | When assembled by `runtime.Run`, CLI executors (`ClaudeCLI`, `AntigravityCLI`, `CodexCLI`) and `ollamatoolset` `run_command` execute through the configured `sandbox.Runner` with populated `Limits`, `Tier`, and `Vault` `RunWiring`; unsandboxed direct invocations never pass `--dangerously-skip-permissions` or `--approval-policy never-require` and scrub unrelated host env vars. | must have |
| REQ-187-02 | `runtime.Run` executes `Gate` verification steps through `sandbox.Runner.Run` in fresh sandbox invocations after the executor attempt returns, preserving `F-003` supervisor isolation. | must have |
| REQ-187-03 | `ollamatoolset` evaluates symlinks on the deepest existing ancestor before `os.MkdirAll`, blocks `go run` / `go test -exec` / `go generate` / glued `-C` & `-c` / `--git-dir` / `--work-tree` flags, threads `context.Context` into tool dispatch, and deletes `.agent-branch` before `OllamaNative` commits. | must have |
| REQ-187-04 | `Loop.RunOnce` and `RetryingLoop.RunOnce` check `ctx.Err()` immediately and return the cancellation/deadline error without invoking the escalation hook, consuming retry attempts, or writing `needs-human`. | must have |
| REQ-187-05 | All fitness functions (`F-003`, `F-004`, `F-008`, `F-010`) and `-race` tests pass. | must have |

## Readiness gate

- [x] Test spec `docs/tasks/test-specs/187-sandboxed-per-command-execution-test-spec.md` exists
- [x] Task 185 merged
- [x] Task 186 merged

## Implementation outline

1. Run `scripts/start-task.sh 187 sandboxed-per-command-execution`.
2. Add an optional `sandbox.Runner` + `sandbox.Request` template seam to CLI executors (`ClaudeCLI`, `AntigravityCLI`, `CodexCLI`), `ollamatoolset.ToolSet`, and `gate` command execution:
   - When `Runner != nil`, invoke commands via `Runner.Run` (forwarding necessary provider credentials in minimal env/wiring, omitting `"--model", ""` when `ModelID == ""`, and using `SysProcAttr{Setpgid: true}` on subprocesses).
   - When `Runner == nil`, `AntigravityCLI` and `CodexCLI` refuse `--dangerously-skip-permissions` / `--approval-policy never-require` unless explicitly overridden in unit-test stubs, and all CLI executors scrub ambient host secrets.
3. In `internal/runtime/run.go`:
   - Resolve `runner`, `limits` (populating `WallClockTimeout` and egress allowlist), `startVault` `wiring`, and `decideGate` `tierOverride` before constructing the executor and gate (or bind a late-resolved `sandboxInvocationConfig` pointer populated before `Supervisor.Run`) so both executor attempts (initial and escalated) and gate steps dispatch through `runner.Run` with the active `Tier` and `Wiring`.
4. In `internal/executor/ollamatoolset/toolset.go` and `internal/executor/ollama_native.go`:
   - Walk up to the deepest existing ancestor directory and validate `filepath.EvalSymlinks` confinement before `os.MkdirAll` in `writeFile`; normalize `worktree` with `EvalSymlinks` in `NewToolSet`.
   - Harden `checkCommandArgs` against `go run`, `go test -exec`, `go generate`, glued `-C...` / `-c...`, `--git-dir`, `--work-tree`, and `golangci-lint -c`; thread `ctx` through `ToolDispatcher.Dispatch`.
   - Remove `<worktree>/.agent-branch` in `ExtractBranch` / before `commitWorktree` runs `git add -A`, and reject whitespace-only branch names.
5. In `internal/loop/loop.go` and `internal/loop/retry_policy.go`:
   - When `ctx.Err() != nil` (before or after `Executor.Run` / `Gate.VerifyContext`), return `ctx.Err()` immediately without escalating or calling `markNeedsHuman`.
6. Add tests in `internal/runtime/`, `internal/executor/`, and `internal/loop/`, update `docs/spec/{architecture,behaviors,interfaces}.md`, and run `make check`.

## Acceptance criteria

- [x] [REQ-187-01] TC-187-01/02: `runtime.Run` sends actual executor commands through `sandbox.Runner` with policy `Tier` and `VaultWiring`; unsandboxed calls scrub host env and block skip-permission flags.
- [x] [REQ-187-02] TC-187-03: `runtime.Run` executes gate verification commands through fresh `sandbox.Runner` calls with `F-003` intact.
- [x] [REQ-187-03] TC-187-04/05: `ollamatoolset` blocks symlink-ancestor `MkdirAll` and dangerous tool flags, threads `ctx`, and never commits `.agent-branch`.
- [x] [REQ-187-04] TC-187-06: Cancel/timeout stops `RetryingLoop` after 1 attempt with 0 escalations and 0 `needs-human` writes.
- [x] [REQ-187-05] TC-187-07: `-race` tests and `make check` pass.

## Verification plan

- **Highest level achievable:** L5 end-to-end `runtime.Run` and `Supervisor.Run` harnesses against recording `exec-sandbox` binary shims and real git repositories.
- **Command:** `go test -race -count=1 ./internal/executor/... ./internal/loop/... ./internal/runtime/... ./internal/supervisor/... && make check`

## Spec/doc footprint (update in the feat commit)

- `docs/spec/architecture.md` (`sandboxBox` and executor/gate containment description)
- `docs/spec/behaviors.md` (`B-011`, `B-013`, `B-019`)
- `docs/spec/interfaces.md` (`Executor` and `ToolDispatcher` context/runner contracts)

## Dependencies

- **Blocks on:** Task 185, Task 186
- **Blocks:** Task 197
