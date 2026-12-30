# Test Spec 183: Add a general non-coding sandboxed executor, `general-task` recipe, and clarify routing

**Linked task:** [`docs/tasks/completed/183-general-non-coding-executor-and-recipe.md`](../completed/183-general-non-coding-executor-and-recipe.md)
**Written:** 2026-10-31
**Status:** ready for implementation

## Requirements coverage

| Req ID | Description | Test cases |
|--------|-------------|------------|
| REQ-183-01 | `CompleterExecutor` writes `<worktree>/result.md` and fails closed on empty/error completions. | TC-183-01 |
| REQ-183-02 | `"general-task"` recipe `OutputArtifactGate` and `ArtifactResultSink` validate and publish the output artifact without `git`/`gh`. | TC-183-02 |
| REQ-183-03 | `runtime.Run` executes `"general-task"` end-to-end without requiring a git repository worktree. | TC-183-03 |
| REQ-183-04 | `HeuristicClarifier` accepts `general-task:` goals without demanding a repository URL/path. | TC-183-04 |
| REQ-183-05 | All fitness checks and test suites pass. | TC-183-05 |

## Test cases

### TC-183-01: `CompleterExecutor` writes `result.md` and rejects empty output

- **Requirement:** REQ-183-01
- **Level:** L2 (`internal/executor/completer_executor_183_test.go`)
- **Step:** (a) Call `CompleterExecutor.Run` with a stub `Completer` returning `"audit report contents"`. (b) Call `CompleterExecutor.Run` with a stub `Completer` returning `"   "`.
- **Expected:** (a) returns `"artifact/result.md", nil` and writes `"audit report contents"` to `<worktree>/result.md`; (b) returns a non-nil error.

### TC-183-02: `OutputArtifactGate` and `ArtifactResultSink` behavior

- **Requirement:** REQ-183-02
- **Level:** L2 (`internal/recipe/generaltask/generaltask_183_test.go`)
- **Step:** Run `OutputArtifactGate.Check` on an empty directory (expect `Passed == false`), then write `result.md` and re-run (expect `Passed == true`). Run `ArtifactResultSink.Publish` with an output file path and verify the file receives `result.md`'s contents.

### TC-183-03: End-to-end `runtime.Run` with `"general-task"` recipe

- **Requirement:** REQ-183-03
- **Level:** L5 (`internal/runtime/general_task_183_test.go`)
- **Step:** Invoke `runtime.Run` with `RecipeName: "general-task"`, `DispatchedTask: &supervisor.Task{ID: "gen-1", Spec: "draft threat summary"}`, a stubbed `Completer` (or mock Ollama HTTP server), and `OutputFile` set to a temp file, with `Worktree` and `PublishRemote` left empty.
- **Expected:** `runtime.Run` succeeds (`Outcome.Status == "done"`), `OutputArtifactGate` passes, and `OutputFile` contains the completion output without any `git` or `gh` invocation.

### TC-183-04: `HeuristicClarifier` skips repository question on `general-task:` goals

- **Requirement:** REQ-183-04
- **Level:** L2 (`internal/orchestrator/clarifier_183_test.go`)
- **Step:** Call `NewHeuristicClarifier().Clarify(supervisor.Task{ID: "g1", Spec: "general-task: summarize the quarterly security metrics"})`.
- **Expected:** `Ready == true` and `len(Questions) == 0`.

### TC-183-05: Full fitness and test regression

- **Requirement:** REQ-183-05
- **Level:** L3
- **Step:** Run `make check` and confirm `All checks passed.`
