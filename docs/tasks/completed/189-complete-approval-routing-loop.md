# Task 189: Complete end-to-end plan and sub-goal approval routing loop

**Project:** agent-builder
**Created:** 2026-12-30
**Status:** completed
**Model tier:** deep

## Goal

Connect both human approval checkpoints (2-token `approve <goalID>` / `deny <goalID>` for plan-level `AwaitingApproval` and 3-token `approve <goalID> <taskID>` / `deny <goalID> <taskID>` for sub-goal `require_approval`) end to end through `parseMessageLine`, `runControlLoop`, `goalActor`, `ConfirmAndPlanToCompletion`, `runtime.Run`, and `Orchestrator`.

## Context

Both human approval gates are currently dead-ended on live `orchestrate` and `daemon` runs:

1. Plan-level `pauseForApproval` (enabled by default via `AGENT_BUILDER_REQUIRE_APPROVAL=true`): `Orchestrator.Resume` and `ResumeWithFold` have zero callers outside tests, `parseMessageLine` rejects 2-token `approve <goalID>`, parked goal actors hold `MAX_GOALS` admission slots indefinitely, and `confirmAndPlanOnce` writes `StatusRunning` to `RunStore` before `pauseForApproval` (causing a daemon restart to dispatch the unapproved plan).
2. Sub-goal `require_approval` (Tasks 170-171): `runtime.Run` errors out on `statusWriter.WriteStatus("goal-1-0", ...)` when `TaskRoot != ""` before firing `OnRequireApproval`; `ConfirmAndPlanToCompletion` treats `"awaiting approval"` as a terminal failure, looping 3 times and wiping `Record.Pending`; `runControlLoop` omits `MsgApprove` and `MsgDeny` from its `switch`; `drainPostHandle` exits immediately because it checks `PlanStore` (`HasPendingPlan`) instead of `RunStore`; and `ResumeApproval` dispatches only `targetSub`, leaving halted sibling sub-goals stuck at `StatusRunning`.

## Requirements

| Req ID | Description | Priority |
|--------|-------------|----------|
| REQ-189-01 | `parseMessageLine` parses 2-token `approve <goalID>` / `deny <goalID>` (`TaskID == ""`) for plan-level approvals and 3-token `approve <goalID> <taskID>` / `deny <goalID> <taskID>` for sub-goal approvals; `confirm <goalID>` stays dedicated to `StateClarifying`. | must have |
| REQ-189-02 | `runControlLoop` routes `MsgApprove` and `MsgDeny` to the goal mailbox; `goalActor` routes empty-`TaskID` messages to `Orchestrator.ResumeWithFold` and non-empty-`TaskID` messages to `Orchestrator.ResumeApproval`, keeps `drainPostHandle` alive while either plan or sub-goal approvals are pending without wedging `MAX_GOALS` admission slots, and runs periodic idle `SweepApprovalTimeouts`. | must have |
| REQ-189-03 | `pauseForApproval` persists `StatusAwaitingApproval` in `RunStore`; `runtime.Run` skips markdown status-file lookup for synthetic dispatched tasks before firing `OnRequireApproval` and reports an explicit approval prompt; `ConfirmAndPlanToCompletion` returns immediately when `HasPendingApproval()` is true; and `ResumeApproval` dispatches remaining halted sibling sub-goals and finalizes `StatusRegistry`, `Reporter`, and fleet audit state. | must have |
| REQ-189-04 | All `-race` tests and `make check` pass. | must have |

## Readiness gate

- [x] Test spec `docs/tasks/test-specs/189-complete-approval-routing-loop-test-spec.md` exists

## Implementation outline

1. Run `scripts/start-task.sh 189 complete-approval-routing-loop`.
2. In `internal/cli/router.go` (`parseMessageLine`):
   - Accept 2 tokens (`approve <goalID>`, `deny <goalID>` -> `TaskID: ""`) or 3 tokens (`approve <goalID> <taskID>`, `deny <goalID> <taskID>` -> `TaskID: fields[2]`), returning `ErrMalformedInput` on 1 token or `>= 4` tokens.
3. In `internal/cli/orchestrate.go` (`runControlLoop`) and `internal/cli/goal_actor.go`:
   - Add `supervisor.MsgApprove, supervisor.MsgDeny` to `case supervisor.MsgInfo, supervisor.MsgCancel, supervisor.MsgConfirm:` at `orchestrate.go:875`.
   - Release the active-compute `admit` slot while a goal actor lingers in `drainPostHandle` awaiting human approval, re-acquiring it before resume dispatch so parked approvals never block new goal intake.
   - Keep `drainPostHandle` alive while `orch.HasPendingPlan(goalID) || orch.HasPendingSubGoalApproval(goalID)`, and add a ticker arm in `drainPostHandle` (or `runControlLoop`) invoking `SweepApprovalTimeouts`.
   - In `applyApproval`: when `taskID == ""`, call `orch.ResumeWithFold(ctx, orchestrator.Approval{From: "operator", To: "orchestrator", GoalID: a.goal.ID, Approved: approved}, a.goal)` (and if `ConfirmAndPlanToCompletion` budget > 1 applies on failure, continue cleanly); when `taskID != ""`, call `orch.ResumeApproval(ctx, a.goal.ID, taskID, approved)`.
4. In `internal/runtime/run.go`, `internal/orchestrator/orchestrator.go`, `internal/orchestrator/runtocompletion.go`, and `internal/orchestrator/runstore.go`:
   - When `config.DispatchedTask != nil` (synthetic sub-goal ID), skip `tasksource.StatusWriter` file mutation on `require_approval` / retry exhaustion when no matching markdown file exists so `OnRequireApproval` always fires; emit a clear sub-goal approval prompt over `o.reporter` in `dispatchOne`.
   - Persist `StatusAwaitingApproval` in `RunStore` inside `pauseForApproval` (and guard `ResumeFromRecord` against auto-dispatching `StatusAwaitingApproval`).
   - Add `PlanResult.HasPendingApproval()` and return `(result, nil)` immediately in `ConfirmAndPlanToCompletion` before `HasTerminalFailure()`.
   - Update `ResumeApproval` so approving a sub-goal also dispatches any sibling sub-goals whose attempts were skipped due to the pause, updates `StatusRegistry`, emits `ActionCompletion`, and reports the final `PlanResult`.
5. Add tests per Test Spec 189, update `docs/spec/{behaviors,configuration,interfaces}.md` and `README.md:118`, and run `make check`.

## Acceptance criteria

- [x] [REQ-189-01] TC-189-01: 2-token and 3-token `approve`/`deny` parse cleanly; invalid arities return `ErrMalformedInput`.
- [x] [REQ-189-02] TC-189-02/03/05: Live `runControlLoop` routes both plan-level and sub-goal approvals end to end, does not wedge `MAX_GOALS` on parked approvals, and sweeps idle approval timeouts.
- [x] [REQ-189-03] TC-189-03/04/06: `pauseForApproval` records `StatusAwaitingApproval`, `ConfirmAndPlanToCompletion` preserves `PendingApproval` without burning retries, and `ResumeApproval` drives remaining siblings to completion (or finalizes failure on `deny`).
- [x] [REQ-189-04] TC-189-07: `-race` tests and `make check` pass.

## Verification plan

- **Highest level achievable:** L5 end-to-end `assembleOrchestrate` + `runControlLoop` verification across plan and sub-goal pause/resume/deny/timeout cycles.
- **Command:** `go test -race -count=1 ./internal/orchestrator/... ./internal/runtime/... ./internal/cli/... && make check`

## Spec/doc footprint (update in the feat commit)

- `docs/spec/interfaces.md` and `docs/spec/configuration.md` (2-token plan + 3-token sub-goal `approve`/`deny` grammar)
- `docs/spec/behaviors.md` (`B-043`, `B-044`, `B-045`)
- `README.md` (replace `confirm goal-1` plan-approval comment with `approve goal-1`)

## Dependencies

- **Blocks on:** none
- **Blocks:** Task 190, Task 194, Task 197
