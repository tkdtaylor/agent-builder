# Test Spec 179: Wire `Orchestrator.RunToCompletion` sustained-autonomy loop into the CLI control loop

**Linked task:** [`docs/tasks/completed/179-wire-runtocompletion-into-control-loop.md`](../completed/179-wire-runtocompletion-into-control-loop.md)
**Written:** 2026-10-31
**Status:** ready for implementation

## Requirements coverage

| Req ID | Description | Test cases |
|--------|-------------|------------|
| REQ-179-01 | `ConfirmAndPlanToCompletion` retries on terminal sub-goal failure, folds failure details, updates `RunStore.Attempt`, and pauses cleanly on `StateAwaitingApproval`. | TC-179-01 |
| REQ-179-02 | `assembleOrchestrate` / `goalActor` wires `oc.goalMaxAttempts` on the live `runControlLoop` path. | TC-179-02 |
| REQ-179-03 | Exhausted attempts on `runControlLoop` escalate once and persist final attempt count. | TC-179-03 |
| REQ-179-04 | `AGENT_BUILDER_GOAL_MAX_ATTEMPTS=1` disables re-planning retries. | TC-179-04 |
| REQ-179-05 | Full test and fitness suite passes. | TC-179-05 |

## Test cases

### TC-179-01: `ConfirmAndPlanToCompletion` retries on terminal failure and respects approval pause

- **Requirement:** REQ-179-01
- **Level:** L2 (`internal/orchestrator/runtocompletion_179_test.go`)
- **Step:** (a) Run `ConfirmAndPlanToCompletion` with `maxAttempts=3` where attempt 1 fails and attempt 2 succeeds; assert `planner` is called twice with folded failure text on call 2 and `RunStore` records `Attempt == 2`. (b) Run `ConfirmAndPlanToCompletion` with `WithRequireApproval(true)`; assert it pauses in `StateAwaitingApproval` after 1 planner call without looping.

### TC-179-02: Live `runControlLoop` recovers on attempt 2 when `AGENT_BUILDER_GOAL_MAX_ATTEMPTS=2`

- **Requirement:** REQ-179-02
- **Level:** L5 (`internal/cli/orchestrate_179_test.go`)
- **Step:** Drive `runOrchestrate` with `AGENT_BUILDER_GOAL_MAX_ATTEMPTS=2`, `AGENT_BUILDER_INTAKE=auto`, `AGENT_BUILDER_REQUIRE_APPROVAL=false`, and a worker dispatch seam that fails on call 1 and succeeds on call 2.
- **Expected:** The worker seam is invoked twice, the second call succeeds, `RunStore` records `Attempt == 2` and `StatusCompleted`, and the goal finishes in `StateDone`.

### TC-179-03: Live `runControlLoop` escalates once when all `AGENT_BUILDER_GOAL_MAX_ATTEMPTS=2` attempts fail

- **Requirement:** REQ-179-03
- **Level:** L5 (`internal/cli/orchestrate_179_test.go`)
- **Step:** Drive `runOrchestrate` with `AGENT_BUILDER_GOAL_MAX_ATTEMPTS=2` and a worker dispatch seam that always fails.
- **Expected:** The worker seam is invoked exactly twice, the reporter receives the `needs-human` escalation report, and `RunStore` records `Attempt == 2` and `StatusFailed`.

### TC-179-04: `AGENT_BUILDER_GOAL_MAX_ATTEMPTS=1` stops after one failed attempt

- **Requirement:** REQ-179-04
- **Level:** L2 (`internal/cli/orchestrate_179_test.go`)
- **Step:** Drive `runOrchestrate` with `AGENT_BUILDER_GOAL_MAX_ATTEMPTS=1` and a failing worker seam.
- **Expected:** The worker seam is invoked once (no second re-plan call).

### TC-179-05: Full regression

- **Requirement:** REQ-179-05
- **Level:** L3
- **Step:** Run `make check` and confirm `All checks passed.`
