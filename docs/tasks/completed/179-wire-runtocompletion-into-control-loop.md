# Task 179: Wire `Orchestrator.RunToCompletion` sustained-autonomy loop into the CLI control loop

**Project:** agent-builder
**Created:** 2026-10-31
**Status:** completed

## Goal

Connect `AGENT_BUILDER_GOAL_MAX_ATTEMPTS` (`oc.goalMaxAttempts`, parsed in `internal/cli/orchestrate.go:248-252`) to the live goal execution path in `internal/cli/goal_actor.go` and `internal/orchestrator/runtocompletion.go`, so confirmed goals in both `orchestrate` and `daemon` automatically re-plan and retry failed sub-goals up to `goalMaxAttempts` before escalating with `ErrGoalAttemptsExhausted`.

## Context

Task 169 implemented `Orchestrator.RunToCompletion(ctx, goal, maxAttempts)` (`internal/orchestrator/runtocompletion.go:57-121`) and `internal/cli/orchestrate.go:248-252` parsed `AGENT_BUILDER_GOAL_MAX_ATTEMPTS` into `oc.goalMaxAttempts` with the comment `"The control loop's use of it is a follow-on (task 174/175)"`. However, Tasks 174 and 175 never wired `oc.goalMaxAttempts` into `goalActor`: `goalActor.run` (`internal/cli/goal_actor.go:102-151`) and `goalActor.drainClarifying` (`goal_actor.go:274-334`) call `ConfirmAndPlan` once and stop after a single attempt.

## Requirements

| Req ID | Description | Priority |
|--------|-------------|----------|
| REQ-179-01 | `Orchestrator` exposes `ConfirmAndPlanToCompletion(ctx context.Context, goal supervisor.Task, maxAttempts int) (PlanResult, error)` (or `ConfirmAndPlan` uses a configured `WithMaxAttempts(maxAttempts)` option) that runs the same bounded re-plan loop as `RunToCompletion` (re-planning failed sub-goals via `FoldGoalText`, incrementing `Record.Attempt` in `RunStore`, stopping immediately on success, pause-for-approval, or context cancellation, and escalating once with `ErrGoalAttemptsExhausted` when all attempts fail). | must have |
| REQ-179-02 | `assembleOrchestrate` in `internal/cli/orchestrate.go` wires `oc.goalMaxAttempts` into `Orchestrator` / `goalActor` so both `AGENT_BUILDER_INTAKE=auto` and interactive `confirm <goalID>` on `orchestrate` and `daemon` execute the bounded retry loop. | must have |
| REQ-179-03 | When `maxAttempts == 1`, single-attempt behavior is preserved; when `maxAttempts > 1` (default 3) and a sub-goal fails on attempt 1 but succeeds on attempt 2, the goal finishes in `StateDone` without escalating. | must have |
| REQ-179-04 | When all `maxAttempts` fail on the live `orchestrate` control loop path, the reporter emits the `needs-human` escalation message once and the goal transitions to `StateFailed`. | must have |
| REQ-179-05 | All existing unit and fitness checks (`make check`) pass. | must have |

## Readiness gate

- [x] Test spec `docs/tasks/test-specs/179-wire-runtocompletion-into-control-loop-test-spec.md` exists
- [x] Task 169 merged (`internal/orchestrator/runtocompletion.go` exists)

## Implementation outline

1. Run `scripts/start-task.sh 179 wire-runtocompletion-into-control-loop`.
2. In `internal/orchestrator/runtocompletion.go` and `orchestrator.go`, add `WithGoalMaxAttempts(n int)` on `Orchestrator` (or `ConfirmAndPlanToCompletion`) and make `ConfirmAndPlan` (when `goalMaxAttempts > 1`) iterate up to `goalMaxAttempts` on `result.HasTerminalFailure()` using the shared retry/fold/persist/escalate logic from `RunToCompletion`. Ensure `StateAwaitingApproval` (`len(result.Outcomes) == 0 && err == nil`) returns immediately without consuming retry attempts.
3. In `internal/cli/orchestrate.go`, pass `orchestrator.WithGoalMaxAttempts(oc.goalMaxAttempts)` when constructing `orch` in `assembleOrchestrate` (only when `oc.goalMaxAttempts > 0` and for `ConfirmAndPlan`, keeping single-shot test callers that do not set `WithGoalMaxAttempts` at default 1 unless configured, or wiring `goalActor` to invoke `ConfirmAndPlanToCompletion(ctx, goal, a.goalMaxAttempts)`).
4. Write unit and L5 control-loop tests in `internal/cli/orchestrate_179_test.go` and `internal/orchestrator/runtocompletion_179_test.go`.
5. Update `docs/spec/behaviors.md` and `docs/spec/configuration.md` if needed, then run `make check`.

## Acceptance criteria

- [x] [REQ-179-01] TC-179-01: `ConfirmAndPlanToCompletion` re-plans on terminal sub-goal failure, persists `Attempt` in `RunStore`, and does not retry when paused in `StateAwaitingApproval`.
- [x] [REQ-179-02] TC-179-02: Live `runControlLoop` (`orchestrate`) with `AGENT_BUILDER_GOAL_MAX_ATTEMPTS=2` retries a failing worker on attempt 1 and succeeds on attempt 2.
- [x] [REQ-179-03] TC-179-03: Live `runControlLoop` with `AGENT_BUILDER_GOAL_MAX_ATTEMPTS=2` where both attempts fail emits the `needs-human` escalation report once and records `Attempt == 2` in `RunStore`.
- [x] [REQ-179-04] TC-179-04: `AGENT_BUILDER_GOAL_MAX_ATTEMPTS=1` runs exactly one attempt and does not re-plan on failure.
- [x] [REQ-179-05] TC-179-05: `make check` passes.

## Verification plan

- **Highest level achievable:** L5 end-to-end control-loop test through `runControlLoop` + `RunStore`.
- **Command:** `go test -race -count=1 ./internal/orchestrator/... ./internal/cli/... -run TestTC179 && make check`
