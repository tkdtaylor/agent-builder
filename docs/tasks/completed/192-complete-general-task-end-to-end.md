# Task 192: Complete `general-task` recipe end to end across `run`, `orchestrate`, and `daemon`

**Project:** agent-builder
**Created:** 2026-12-30
**Status:** completed
**Model tier:** balanced

## Goal

Make the `"general-task"` non-coding artifact recipe work end to end across `run`, `orchestrate`, and `daemon` without requiring coding-only repository env vars at control-plane startup, without deleting or discarding `result.md` when `AGENT_BUILDER_OUTPUT_FILE` is unset, and with completer-capable router filtering, markdown task-body loading, and `PriorFailure` retry feedback.

## Context

Task 183 added `CompleterExecutor` and `internal/recipe/generaltask`, leaving four live integration gaps:

1. `assembleOrchestrate` (`internal/cli/orchestrate.go:498`) calls `runtime.ConfigFromEnv` at startup with default recipe `"coding-agent"`, failing startup whenever `AGENT_BUILDER_TASK_ROOT`, `AGENT_BUILDER_WORKTREE`, or `AGENT_BUILDER_PUBLISH_REMOTE` is unset.
2. When `Worktree` and `OutputFile` are unset on `agent-builder run`, `ArtifactResultSink.Publish` (`internal/recipe/generaltask/generaltask.go:117-128`) copies nothing and `runtime.Run`'s `defer os.RemoveAll(tmpWorktree)` (`internal/runtime/run.go:793-795`) deletes `result.md`. On `orchestrate`, `newTransportDispatch` discards worker `stdout` and never delivers the artifact content or path over `Reporter`.
3. `resolveExecutor` and `newRouterEscalationHook` (`run.go:552, 590`) select across all catalog entries without checking completer support, failing with `ErrSingleShotUnsupported` when a cheaper `codex-cli` entry is enabled.
4. `generaltask`'s `TaskRoot` markdown fallback (`generaltask.go:168-172`) passes the file path instead of file contents to tool-free `Completer.Complete`, and `CompleterExecutor.Run` (`internal/executor/completer_executor.go:49`) ignores `task.PriorFailure`.

## Requirements

| Req ID | Description | Priority |
|--------|-------------|----------|
| REQ-192-01 | `assembleOrchestrate` and `daemon` start cleanly without coding-only `AGENT_BUILDER_TASK_ROOT`, `AGENT_BUILDER_WORKTREE`, or `AGENT_BUILDER_PUBLISH_REMOTE`; coding-required fields are checked per dispatched worker only for non-completer recipes. | must have |
| REQ-192-02 | `general-task` never loses its produced artifact: `ArtifactResultSink.Publish` writes to `AGENT_BUILDER_OUTPUT_FILE` when set and always populates `PublishResult` / `stdout` / `Reporter` (or a persisted artifact path) before temporary worktree cleanup. | must have |
| REQ-192-03 | Completer-mode routing and escalation select only completer-capable entries (`ollama-native`, `claude-cli`, `antigravity-cli`), `TaskRoot` markdown tasks load the markdown file contents into the prompt, and `CompleterExecutor.Run` includes `task.PriorFailure` on retries. | must have |
| REQ-192-04 | All `-race` tests and `F-013` / `make check` pass. | must have |

## Readiness gate

- [x] Test spec `docs/tasks/test-specs/192-complete-general-task-end-to-end-test-spec.md` exists
- [x] Task 188 merged
- [x] Task 191 merged

## Implementation outline

1. Run `scripts/start-task.sh 192 complete-general-task-end-to-end`.
2. In `internal/runtime/run.go` and `internal/cli/orchestrate.go`:
   - Add `BaseConfigFromEnv(getenv)` (or relax `ConfigFromEnv` for control-plane assembly) that validates `RunTimeout` / `MaxAttempts` / deprecated `srt` at startup while deferring `TaskRoot`, `Worktree`, and `PublishRemote` validation to `runtime.Run` after `recipe.SelectRecipe(config.RecipeName)` determines `isCompleterMode`.
   - When `isCompleterMode` is true, filter `resolveExecutor` and `newRouterEscalationHook` candidates to harnesses supporting single-shot `Completer` (skipping `codex-cli` and `gemini-cli`), and skip container `sh -c true` probes when neither `ExecSandboxBin` nor an explicit custom `ExecBoxLauncher` is configured for pure single-shot inference.
3. In `internal/recipe/generaltask/generaltask.go`, `internal/executor/completer_executor.go`, and `internal/cli/orchestrate_seams.go`:
   - In `CompleterExecutor.Run`, append `task.PriorFailure` to `task.Spec` when non-empty.
   - In `newGeneralTaskRecipe`'s `TaskRoot` markdown fallback, wrap `tasksource` so `Next()` reads the selected markdown file contents into `Task.Spec`.
   - In `ArtifactResultSink.Publish` (and `runtime.Run` / `newTransportDispatch`), surface the verified artifact output (writing to `OutputFile` when configured, printing/recording the artifact summary on `stdout` and `PublishResult`, and reporting the artifact text or path over `orchestrate`'s `Reporter`).
   - Also ensure importing `internal/runtime` or `internal/orchestrator` registers built-in recipes consistently without relying solely on `internal/cli` blank imports (where acyclic, or via a shared recipe-registration package).
4. Add tests per Test Spec 192, update `docs/spec/{behaviors,configuration,interfaces}.md`, and run `make check`.

## Acceptance criteria

- [x] [REQ-192-01] TC-192-01: Repo-less `orchestrate` starts without `TaskRoot`/`Worktree`/`PublishRemote` and executes `general-task` goals end to end while failing coding sub-goals cleanly at dispatch.
- [x] [REQ-192-02] TC-192-02: `runtime.Run` with `general-task` and unset `Worktree`/`OutputFile` surfaces the generated artifact without silent deletion.
- [x] [REQ-192-03] TC-192-03/04: Completer routing skips `codex-cli`, `TaskRoot` markdown tasks pass file contents to `Completer`, and `CompleterExecutor` injects `PriorFailure` on retry.
- [x] [REQ-192-04] TC-192-05: `-race` suite and `make check` pass.

## Verification plan

- **Highest level achievable:** L5 end-to-end `runtime.Run` and `assembleOrchestrate` + `runControlLoop` execution against a mock Ollama HTTP server.
- **Command:** `go test -race -count=1 ./internal/executor/... ./internal/recipe/generaltask/... ./internal/runtime/... ./internal/cli/... && make check`

## Spec/doc footprint (update in the feat commit)

- `docs/spec/configuration.md` (`AGENT_BUILDER_TASK_ROOT`, `AGENT_BUILDER_WORKTREE`, `AGENT_BUILDER_PUBLISH_REMOTE`, `AGENT_BUILDER_OUTPUT_FILE`)
- `docs/spec/interfaces.md` (`CompleterExecutor` exact 3-arg Go signature and `ArtifactResultSink` contract)
- `docs/spec/behaviors.md` (`general-task` artifact delivery and completer-filtered routing)

## Dependencies

- **Blocks on:** Task 188, Task 191
- **Blocks:** Task 197
