# Test Spec 192: Complete `general-task` recipe end to end across `run`, `orchestrate`, and `daemon`

**Linked task:** [`docs/tasks/completed/192-complete-general-task-end-to-end.md`](../completed/192-complete-general-task-end-to-end.md)
**Written:** 2026-12-30
**Status:** ready for implementation

## Context

The `"general-task"` non-coding artifact recipe introduced in Task 183 has four live-path gaps:

1. `assembleOrchestrate` calls `runtime.ConfigFromEnv` at startup with default recipe `"coding-agent"`, failing startup unless coding-only `AGENT_BUILDER_TASK_ROOT`, `AGENT_BUILDER_WORKTREE`, and `AGENT_BUILDER_PUBLISH_REMOTE` are set.
2. When both `AGENT_BUILDER_WORKTREE` and `AGENT_BUILDER_OUTPUT_FILE` are unset on `agent-builder run`, `ArtifactResultSink.Publish` writes nothing outside `tmpWorktree`, and `runtime.Run`'s `defer os.RemoveAll(tmpWorktree)` deletes the only copy of `result.md`. On `orchestrate`, `newTransportDispatch` also discards `stdout` and never surfaces the artifact path or text over `Reporter`.
3. `resolveExecutor` and `newRouterEscalationHook` do not filter out non-completer entries (`codex-cli`, `gemini-cli`) when `executor_mode == "completer"`, aborting with `ErrSingleShotUnsupported` instead of selecting a completer-capable brain.
4. `general-task`'s `TaskRoot` markdown fallback passes the file path (not file contents) to tool-free `Completer.Complete`, `CompleterExecutor.Run` ignores `task.PriorFailure` on retries, and `general-task` invokes `sandboxBox.Create` (`Podman`/`exec-sandbox` probe) even when running pure HTTP/CLI single-shot completion without a container runtime configured.

## Requirements coverage

| Req ID | Description | Test cases |
|--------|-------------|------------|
| REQ-192-01 | `assembleOrchestrate` (and `daemon`) starts cleanly without `AGENT_BUILDER_TASK_ROOT`, `AGENT_BUILDER_WORKTREE`, or `AGENT_BUILDER_PUBLISH_REMOTE`; coding-only fields are validated per sub-goal dispatch only when the selected recipe requires them. | TC-192-01 |
| REQ-192-02 | `general-task` never silently loses `result.md`: when `AGENT_BUILDER_OUTPUT_FILE` is unset, `ArtifactResultSink.Publish` persists the artifact to a durable output path (or emits the verified artifact content/location in `PublishResult` and `stdout` / `Reporter`) before `tmpWorktree` cleanup. | TC-192-02 |
| REQ-192-03 | Completer-mode router selection and retry escalation skip entries that do not support `Completer`, `TaskRoot` markdown tasks load the task file body into the prompt, and `CompleterExecutor.Run` injects `task.PriorFailure` on retry attempts `N >= 2`. | TC-192-03, TC-192-04 |
| REQ-192-04 | Full `-race` suite and `F-013` / `make check` pass. | TC-192-05 |

## Test cases

### TC-192-01: Repo-less `orchestrate` startup and `general-task` execution succeed without coding env vars

- **Requirement:** REQ-192-01, REQ-192-02
- **Level:** L5 (`internal/cli/general_task_orchestrate_192_test.go`)
- **Step:** Leave `AGENT_BUILDER_TASK_ROOT`, `AGENT_BUILDER_WORKTREE`, and `AGENT_BUILDER_PUBLISH_REMOTE` unset, configure a mock Ollama HTTP server entry (`local-ollama`), `AGENT_BUILDER_REQUIRE_APPROVAL=false`, and `AGENT_BUILDER_INTAKE=auto`, then feed `"general-task: draft incident postmortem template"` into `assembleOrchestrate` + `runControlLoop`. Also feed a `"coding-agent: fix bug"` sub-goal in the same repo-less session.
- **Expected:** `assembleOrchestrate` succeeds; the `general-task` goal executes end to end and reports the produced artifact over `Reporter`; the `coding-agent` sub-goal fails cleanly at worker dispatch naming the missing `AGENT_BUILDER_WORKTREE` / `AGENT_BUILDER_TASK_ROOT` without crashing the control plane.

### TC-192-02: `agent-builder run` with `AGENT_BUILDER_RECIPE=general-task` and unset `Worktree`/`OutputFile` preserves and reports output

- **Requirement:** REQ-192-02
- **Level:** L5 (`internal/runtime/general_task_192_test.go`)
- **Step:** Run `runtime.Run` with `RecipeName: "general-task"`, `GoalSpec: "list three threat vectors"`, `Worktree: ""`, and `OutputFile: ""` (unset), capturing `stdout`.
- **Expected:** `Run` returns `nil`, temporary worktree directory is removed, and the generated artifact content (or a persisted artifact file that still exists on disk after `Run` returns) is surfaced in `stdout` / `PublishResult` so zero output is lost. When `OutputFile` IS set, the file exists at `0600` with the exact completion output.

### TC-192-03: Completer-mode routing skips `codex-cli` entries to select a completer-capable brain

- **Requirement:** REQ-192-03
- **Level:** L5 (`internal/runtime/general_task_192_test.go`)
- **Step:** Register a cheaper `codex-cli` entry (`CostWeight: 1, CapabilityTier: 2`) alongside an `ollama-native` entry (`CostWeight: 2, CapabilityTier: 2`) and run `runtime.Run` with `RecipeName: "general-task"`.
- **Expected:** `resolveExecutor` (and retry escalation) skips `codex-cli` and dispatches `general-task` to `ollama-native` instead of failing with `ErrSingleShotUnsupported`.

### TC-192-04: `TaskRoot` markdown prompt loading and `CompleterExecutor` `PriorFailure` retry injection

- **Requirement:** REQ-192-03
- **Level:** L2 (`internal/executor/completer_executor_192_test.go`, `internal/recipe/generaltask/generaltask_192_test.go`)
- **Step:** (a) Create `<taskRoot>/docs/plans/roadmap.md` and `<taskRoot>/docs/tasks/backlog/001-report.md` containing `"Summarize the Q4 audit findings in bullet form"`, leave `GoalSpec` empty, and run `general-task` with a recording `Completer`. (b) Call `CompleterExecutor.Run` with `Task{ID: "g1", Spec: "write summary", PriorFailure: "gate step output-artifact failed: missing section"}`.
- **Expected:** (a) The prompt sent to `Completer.Complete` contains `"Summarize the Q4 audit findings in bullet form"` (not merely the relative path `"docs/tasks/backlog/001-report.md"`). (b) The prompt sent to `Completer.Complete` includes `PriorFailure` feedback.

### TC-192-05: Regression and fitness gate

- **Requirement:** REQ-192-04
- **Level:** L3
- **Step:** Run `go test -race -count=1 ./internal/executor/... ./internal/recipe/generaltask/... ./internal/runtime/... ./internal/cli/... && make check`.
- **Expected:** All tests and fitness checks pass (`All checks passed.`).

## Verification plan

- **Highest level achievable:** L5 end-to-end `runtime.Run` and `assembleOrchestrate` + `runControlLoop` tests against a local mock Ollama HTTP server.
- **Command:** `go test -race -count=1 ./internal/executor/... ./internal/recipe/generaltask/... ./internal/runtime/... ./internal/cli/... && make check`
