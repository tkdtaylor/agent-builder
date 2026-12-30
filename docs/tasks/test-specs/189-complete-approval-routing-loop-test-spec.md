# Test Spec 189: Complete end-to-end plan and sub-goal approval routing loop

**Linked task:** [`docs/tasks/completed/189-complete-approval-routing-loop.md`](../completed/189-complete-approval-routing-loop.md)
**Written:** 2026-12-30
**Status:** ready for implementation

## Context

Both human approval gates are currently severed on the live CLI control loop:

- Plan-level `AwaitingApproval` (default `AGENT_BUILDER_REQUIRE_APPROVAL=true`): `Orchestrator.Resume` and `ResumeWithFold` have zero non-test callers, `parseMessageLine` rejects 2-token `approve <goalID>`, parked actors hold `admit` slots forever, and `confirmAndPlanOnce` persists `StatusRunning` to `RunStore` before `pauseForApproval` (enabling a crash-restart approval bypass).
- Sub-goal `require_approval` (Tasks 170-171): `runtime.Run` fails on `statusWriter.WriteStatus` for synthetic sub-goal IDs before firing `OnRequireApproval`; `ConfirmAndPlanToCompletion` treats `"awaiting approval"` as a terminal failure and wipes `Record.Pending` across 3 immediate re-plans; `runControlLoop` drops `MsgApprove` and `MsgDeny` at `default:`; `drainPostHandle` checks only `PlanStore` (`HasPendingPlan`) and exits immediately; and `ResumeApproval` leaves halted sibling sub-goals stuck at `StatusRunning`.

## Requirements coverage

| Req ID | Description | Test cases |
|--------|-------------|------------|
| REQ-189-01 | `parseMessageLine` parses 2-token `approve <goalID>` / `deny <goalID>` (plan-level `TaskID == ""`) and 3-token `approve <goalID> <taskID>` / `deny <goalID> <taskID>` (sub-goal-level), while `confirm <goalID>` remains strictly for `StateClarifying`. | TC-189-01 |
| REQ-189-02 | `runControlLoop` routes `MsgApprove` and `MsgDeny` to the goal mailbox; `goalActor` routes empty-`TaskID` approvals to `Orchestrator.ResumeWithFold` and non-empty-`TaskID` approvals to `Orchestrator.ResumeApproval`, keeps `drainPostHandle` alive for both plan and sub-goal pauses without wedging `MAX_GOALS` admission slots, and sweeps approval timeouts periodically. | TC-189-02, TC-189-03 |
| REQ-189-03 | `pauseForApproval` persists `StatusAwaitingApproval` in `RunStore`; `runtime.Run` fires `OnRequireApproval` without failing on synthetic task-file lookups and emits an operator prompt; `ConfirmAndPlanToCompletion` returns immediately on `HasPendingApproval()` without burning retries; and `ResumeApproval` dispatches remaining halted sibling sub-goals and finalizes registry, audit, and `PlanResult` reports. | TC-189-04, TC-189-05, TC-189-06 |
| REQ-189-04 | Full `-race` suite and fitness checks pass. | TC-189-07 |

## Test cases

### TC-189-01: Two-level `approve`/`deny` CLI grammar and `confirm` separation

- **Requirement:** REQ-189-01
- **Level:** L2 (`internal/cli/approval_loop_189_test.go`)
- **Step:** Parse `"approve goal-1"`, `"deny goal-1"`, `"approve goal-1 goal-1-0"`, `"deny goal-1 goal-1-0"`, `"approve"`, and `"approve a b c"` via `parseMessageLine`.
- **Expected:** 2-token lines return `MsgApprove`/`MsgDeny` with `GoalID: "goal-1", TaskID: ""`; 3-token lines populate `TaskID: "goal-1-0"`; 1-token or `>= 4`-token lines return `ErrMalformedInput` (never `MsgNewGoal`).

### TC-189-02: End-to-end live `runControlLoop` plan approval (`clarify -> confirm -> approve <goalID> -> dispatch`)

- **Requirement:** REQ-189-02, REQ-189-03
- **Level:** L5 (`internal/cli/approval_loop_189_test.go`)
- **Step:** Drive the real `assembleOrchestrate` + `runControlLoop` with default `AGENT_BUILDER_REQUIRE_APPROVAL=true`, `AGENT_BUILDER_RUN_STORE_DIR` set, and scripted stdin messages: (1) `"fix bug in github.com/example/repo"`, (2) `"confirm goal-1"`, (3) `"info goal-1 add regression test"`, (4) `"approve goal-1"` (and a negative sub-test sending `"deny goal-1"`).
- **Expected:** After `"confirm goal-1"`, the plan pauses in `StateAwaitingApproval` and `RunStore` records `StatusAwaitingApproval` (never `StatusRunning`). After `"approve goal-1"`, `ResumeWithFold` folds `"add regression test"`, dispatches the worker once, marks `StateDone` and `StatusCompleted`, and reports the `PlanResult`. Under `"deny goal-1"`, zero workers dispatch and the goal transitions cleanly to terminal state. Also verify 9 paused goals under `MAX_GOALS=2` do not deadlock new goal intake waiting for human approval.

### TC-189-03: End-to-end live `runControlLoop` sub-goal `require_approval` pause and `approve <goalID> <taskID>` resume

- **Requirement:** REQ-189-02, REQ-189-03
- **Level:** L5 (`internal/cli/approval_loop_189_test.go`)
- **Step:** Drive `assembleOrchestrate` + `runControlLoop` with `AGENT_BUILDER_REQUIRE_APPROVAL=false`, `AGENT_BUILDER_GOAL_MAX_ATTEMPTS=3`, `AGENT_BUILDER_MAX_WORKERS=1`, `TaskRoot` set to a real directory (containing no `"goal-1-0"` markdown file), a 2-sub-goal plan (`goal-1-0`, `goal-1-1`), and a worker policy returning `require_approval` on the first `run-task` call for `goal-1-0` and `allow` thereafter. Then feed `"approve goal-1 goal-1-0"` over the message source.
- **Expected:** (a) On initial run, `runtime.Run` fires `OnRequireApproval` without failing on `StatusWriter`, `ConfirmAndPlanToCompletion` pauses at `Attempt == 1` (never looping 3 times or wiping `Record.Pending`), `Reporter` emits a sub-goal approval prompt naming `goal-1` and `goal-1-0`, and `goalActor` stays alive in `drainPostHandle`. (b) On `"approve goal-1 goal-1-0"`, `runControlLoop` delivers `MsgApprove`, `ResumeApproval` executes BOTH `goal-1-0` and the previously halted sibling `goal-1-1`, updates `StatusRegistry` to `StateDone`, emits `ActionCompletion`, and marks `RunStore` `StatusCompleted`.

### TC-189-04: Sub-goal `deny <goalID> <taskID>` marks sub-goal `needs-human` and finalizes goal `StatusFailed`

- **Requirement:** REQ-189-03
- **Level:** L5 (`internal/cli/approval_loop_189_test.go`)
- **Step:** Repeat TC-189-03's pause setup, then send `"deny goal-1 goal-1-0"` through `runControlLoop`.
- **Expected:** Neither `goal-1-0` nor halted `goal-1-1` dispatches after denial, `RunStore` transitions to `StatusFailed` with empty `Pending`, `StatusRegistry` transitions to `StateFailed`, and `Reporter` emits the final failure summary once.

### TC-189-05: Periodic idle timeout sweep escalates overdue pending approvals without inbound commands

- **Requirement:** REQ-189-02
- **Level:** L5 (`internal/cli/approval_loop_189_test.go`)
- **Step:** Run `runControlLoop` with `approvalTimeout: 30 * time.Millisecond`, pause `goal-1-0` on `require_approval`, and send zero subsequent commands for `150ms`.
- **Expected:** The background sweep escalates the timed-out approval over `Reporter` exactly once (`PendingApproval.Escalated == true`) without requiring an unrelated inbound command.

### TC-189-06: Plan-level `pauseForApproval` does not auto-dispatch on crash restart

- **Requirement:** REQ-189-03
- **Level:** L5 (`internal/orchestrator/approval_189_test.go`)
- **Step:** Admit a plan with `requireApproval: true` and a real `runstore.FileStore`, confirm `pauseForApproval` ran, then construct a fresh `Orchestrator` over the same `FileStore` and inspect `RehydrateInFlight`.
- **Expected:** The persisted record has `Status == runstore.StatusAwaitingApproval` (not `StatusRunning`), and calling `ResumeFromRecord` refuses to dispatch unapproved sub-goals.

### TC-189-07: Regression and fitness gate

- **Requirement:** REQ-189-04
- **Level:** L3
- **Step:** Run `go test -race -count=1 ./internal/orchestrator/... ./internal/runtime/... ./internal/cli/... && make check`.
- **Expected:** All tests and fitness checks pass (`All checks passed.`).

## Verification plan

- **Highest level achievable:** L5 end-to-end `assembleOrchestrate` + `runControlLoop` harnesses driving real `RunStore`, `PlanStore`, and worker policy gates.
- **Command:** `go test -race -count=1 ./internal/orchestrator/... ./internal/runtime/... ./internal/cli/... && make check`
