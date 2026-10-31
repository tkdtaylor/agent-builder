# Task 183: Add a general non-coding sandboxed executor, `general-task` recipe, and clarify routing

**Project:** agent-builder
**Created:** 2026-10-31
**Status:** completed

## Goal

Enable `agent-builder` to run general (non-coding) custom agent tasks through the full security envelope (policy gate, sandbox, verification gate, audit trail, and result sink) without requiring a git repository worktree diff, `git push`, or `gh pr create`:
1. Add `CompleterExecutor` (`internal/executor/completer_executor.go`) implementing `supervisor.Executor` around a `Completer` + registry entry: it runs the prompt through the brain, writes the output artifact to `<worktree>/result.md` (creating `<worktree>` if needed), and returns a synthetic artifact reference (`"artifact/result.md"`).
2. Add the `"general-task"` recipe (`internal/recipe/generaltask/generaltask.go`), registered in `internal/cli/cli.go` and `internal/orchestrator/skills.go`, with:
   - `GoalSourceFactory`: reads `AGENT_BUILDER_GOAL_SPEC` (or `TaskRoot` task file if present),
   - `GateFactory`: a blocking `OutputArtifactGate` verifying `<worktree>/result.md` exists and is non-empty,
   - `ResultSinkFactory`: an `ArtifactResultSink` that writes the verified artifact path/summary (and copies `<worktree>/result.md` to `AGENT_BUILDER_OUTPUT_FILE` when set) without invoking `git` or `gh`,
   - `BlockWiring`: `map[string]interface{}{"executor_mode": "completer"}` so `internal/runtime` selects `CompleterExecutor` (and defaults `Worktree` to a temporary directory if `AGENT_BUILDER_WORKTREE` is unset) when executing `"general-task"`.
3. Update `HeuristicClarifier` (`internal/orchestrator/clarifier.go`) so goals prefixed with `general-task:` (or matching a registered skill whose `RecipeName == "general-task"`) are marked `Ready: true` without prompting `"Which repository should I work on?"`.

## Context

Today `agent-builder` has two disconnected execution paths:
- Sandboxed worker recipes (`coding-agent`, `docs-fix`), which always dispatch to git-branch-producing executors (`ClaudeCLI`, `AntigravityCLI`, `OllamaNative`) and require `AGENT_BUILDER_WORKTREE` and a repository diff.
- The `ask` / `KindAnswer` path, which uses `Completer` outside the supervisor, policy gate, sandbox, verification gate, and result sink.

Adding `CompleterExecutor` and the `"general-task"` recipe bridges that gap so any non-coding goal (`general-task: <spec>` or a custom skill mapped to `"general-task"`) executes inside the supervisor/policy/audit/gate pipeline and produces a verified artifact.

## Requirements

| Req ID | Description | Priority |
|--------|-------------|----------|
| REQ-183-01 | `CompleterExecutor` (`internal/executor/completer_executor.go`) implements `supervisor.Executor`, invokes `Completer.Complete(ctx, entry, prompt)`, writes the non-empty response to `<worktree>/result.md` (`0600`), and returns `"artifact/result.md"`; fails closed if `Complete` errors or returns blank text. | must have |
| REQ-183-02 | `internal/recipe/generaltask` registers the `"general-task"` recipe with `OutputArtifactGate` (`Blocks() == true`, verifying `<worktree>/result.md` is non-empty), `ArtifactResultSink` (recording the verified artifact and optionally writing to `AGENT_BUILDER_OUTPUT_FILE` without calling `git` or `gh`), and `BlockWiring["executor_mode"] == "completer"`. | must have |
| REQ-183-03 | `internal/runtime/run.go` checks the selected recipe's `BlockWiring["executor_mode"] == "completer"`: when set, it creates a temporary workspace directory if `cfg.Worktree` is empty (removing it on cleanup) and wraps the router-selected registry entry in `CompleterExecutor` instead of the git-worktree coding executor. | must have |
| REQ-183-04 | `internal/cli/cli.go` force-imports `internal/recipe/generaltask`, `internal/orchestrator/skills.go` registers `"general-task"`, and `HeuristicClarifier.Clarify` returns `Ready: true` (without asking `"Which repository should I work on?"`) when a goal starts with `general-task:` or resolves to `"general-task"`. | must have |
| REQ-183-05 | All fitness functions (including F-003, F-010, F-013, F-014, F-016) and `make check` pass. | must have |

## Readiness gate

- [x] Test spec `docs/tasks/test-specs/183-general-non-coding-executor-and-recipe-test-spec.md` exists
- [x] Task 178 planned/merged

## Implementation outline

1. Run `scripts/start-task.sh 183 general-non-coding-executor-and-recipe`.
2. Create `internal/executor/completer_executor.go` with `NewCompleterExecutor(entry registry.RegistryEntry, completer Completer, worktree string) *CompleterExecutor`.
3. Create `internal/recipe/generaltask/generaltask.go` registering `"general-task"` with `OutputArtifactGate`, `ArtifactResultSink`, `EnvOrTaskGoalSource`, and `BlockWiring: map[string]interface{}{"executor_mode": "completer"}`.
4. In `internal/runtime/run.go`, when `selectedRecipe.BlockWiring["executor_mode"] == "completer"`, allocate `os.MkdirTemp("", "agent-builder-general-*")` if `cfg.Worktree == ""` and build `CompleterExecutor` in `buildExecutorForEntry` / `resolveExecutor`. Also exempt `"general-task"` from requiring `PublishRemote` when `selectedRecipe.Name == "general-task"` (setting a default placeholder if `PublishRemote == ""` since `ArtifactResultSink` does not push to git).
5. In `internal/cli/cli.go`, force-import `internal/recipe/generaltask`. In `internal/orchestrator/skills.go`, register `"general-task"`. In `internal/orchestrator/clarifier.go`, skip the repo-URL question when the goal text has prefix `general-task:` (case-insensitive).
6. Add unit and L5 end-to-end tests in `internal/recipe/generaltask/generaltask_183_test.go` and `internal/runtime/general_task_183_test.go`.
7. Update `docs/spec/architecture.md`, `docs/spec/behaviors.md`, `docs/spec/configuration.md`, and `docs/spec/interfaces.md`.
8. Run `make check`.

## Acceptance criteria

- [ ] [REQ-183-01] TC-183-01: `CompleterExecutor.Run` invokes `Completer.Complete`, writes `<worktree>/result.md`, and returns `"artifact/result.md"`; empty output returns an error.
- [ ] [REQ-183-02] TC-183-02: `OutputArtifactGate` blocks (`Passed == false`) when `result.md` is missing or empty and passes (`Passed == true`) when `result.md` is non-empty; `ArtifactResultSink` writes to `AGENT_BUILDER_OUTPUT_FILE` without calling `git` or `gh`.
- [ ] [REQ-183-03] TC-183-03: `runtime.Run` with `RecipeName: "general-task"` and no git worktree runs `CompleterExecutor`, passes `OutputArtifactGate`, and publishes the artifact via `ArtifactResultSink`.
- [ ] [REQ-183-04] TC-183-04: `HeuristicClarifier.Clarify` marks `general-task: summarize security posture` as `Ready: true` with no repository question.
- [ ] [REQ-183-05] TC-183-05: `make check` (including F-013 `fitness-no-self-repo-sink`) passes.

## Verification plan

- **Highest level achievable:** L5 end-to-end `runtime.Run` execution of the `"general-task"` recipe through supervisor, sandbox, gate, and result sink.
- **Command:** `go test -race -count=1 ./internal/executor/... ./internal/recipe/generaltask/... ./internal/runtime/... ./internal/orchestrator/... && make check`
