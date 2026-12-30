# Test Spec 191: Fix `StructuredPlanner` fold preservation, `targetsOwnRepo` base-config check, and skill keyword matching

**Linked task:** [`docs/tasks/completed/191-planner-fold-brightline-and-skill-keywords.md`](../completed/191-planner-fold-brightline-and-skill-keywords.md)
**Written:** 2026-12-30
**Status:** ready for implementation

## Context

Four planning and intake defects undermine goal routing and safety:

1. `StructuredPlanner.Plan` breaks out of its line loop at `"Additional information:"` without attaching the folded notes to `SubGoal.Task.Spec`, silently dropping operator `info` clarifications and `RunToCompletion` retry failure feedback.
2. `targetsOwnRepo` checks only `SubGoal.{TargetRepo, Sink}` and `Task.Repo` (all empty on `StructuredPlanner` goals from stdin/Telegram/scheduler) and ignores `baseConfig.PublishRemote` and `baseConfig.Worktree`, allowing workers to target `github.com/tkdtaylor/agent-builder` via env defaults.
3. `skill.SelectForGoal` matches only the full multi-word `Manifest.Description` substring (`"generaltask artifact synthesis"`, `"docsfix markdown lint"`), so natural-language goals never select non-coding skills.
4. `LLMGoalAnalyzer.parse` returns `KindCoding, nil` on arbitrary non-JSON prose (defeating fallback to `HeuristicGoalAnalyzer`), `LLMPlanner` iterates `KnownRecipes` map keys non-deterministically, `Planner`/`Clarifier`/`GoalAnalyzer` drop `context.Context`, and `goalActor` has an unsynchronized race on `a.goal.Spec` (`TestTC128_06_ClarifyingLingerLoop`) plus `EndConversation` overwriting `StateCancelled`.

## Requirements coverage

| Req ID | Description | Test cases |
|--------|-------------|------------|
| REQ-191-01 | `StructuredPlanner.Plan` appends any `"Additional information:"` section produced by `FoldGoalText` onto each emitted `SubGoal.Task.Spec` without splitting the folded bullets into extra sub-goals; `goalActor` synchronizes `a.goal.Spec` updates and preserves `StateCancelled` when ending a conversation. | TC-191-01, TC-191-02 |
| REQ-191-02 | `targetsOwnRepo` denies dispatch whenever `SubGoal` fields, goal text repo references, `baseConfig.PublishRemote`, or `baseConfig.Worktree`'s configured remote point to `github.com/tkdtaylor/agent-builder` (including stacked URL schemes). | TC-191-03 |
| REQ-191-03 | `skill.Manifest` gains `Keywords []string` (preserving stdlib-only `F-016` leaf isolation); `SelectForGoal` matches case-insensitive keywords/phrases cleanly, and built-in manifests register natural-language keywords so non-coding and docs goals route accurately. | TC-191-04 |
| REQ-191-04 | `LLMGoalAnalyzer.parse` fails on non-JSON prose so `Analyze` falls back to `HeuristicGoalAnalyzer`; `LLMPlanner` sorts recipe names deterministically; and `Planner`, `Clarifier`, and `GoalAnalyzer` thread `context.Context` down to LLM invocations. | TC-191-05, TC-191-06 |
| REQ-191-05 | Full `-race` suite (including 50 iterations of `TestTC128_06_ClarifyingLingerLoop`) and fitness checks (`F-010`, `F-013`, `F-014`, `F-016`) pass. | TC-191-07 |

## Test cases

### TC-191-01: `StructuredPlanner.Plan` preserves folded `Additional information:` on sub-goal specs without creating spurious sub-goals

- **Requirement:** REQ-191-01
- **Level:** L2 (`internal/orchestrator/planner_fold_191_test.go`)
- **Step:** Fold `["target repo is github.com/example/svc", "prior gate failed: missing unit test"]` into a 2-line goal (`"coding-agent: add handler\ndocs-fix: update README"`) via `FoldGoalText`, then call `NewStructuredPlanner().Plan`.
- **Expected:** `len(plan.SubGoals) == 2` (the folded bullets do not become sub-goals 3 and 4), and both `plan.SubGoals[0].Task.Spec` and `plan.SubGoals[1].Task.Spec` include the `"Additional information:"` block and both bullet lines. Verify end to end via `RunToCompletion` that attempt 2's dispatched worker `DispatchedTask.Spec` contains attempt 1's failure detail.

### TC-191-02: `goalActor` `a.goal.Spec` is race-free under concurrent `info` + `confirm` and `cancel` preserves `StateCancelled`

- **Requirement:** REQ-191-01
- **Level:** L5 (`internal/cli/goal_actor_191_test.go`)
- **Step:** (a) Run `go test -race -count=50 ./internal/cli/... -run 'TestTC128_06|TestTC191_02'` interleaving rapid `MsgInfo` and `MsgConfirm` deliveries. (b) Start a `KindAnswer` goal (`StateConversing`), deliver `MsgCancel`, and inspect `registry.Get(goalID).State` after the actor exits.
- **Expected:** (a) Zero data races across all 50 iterations (fixing both `goalActor` synchronization and any unsynchronized test double fields). (b) Final state is `StateCancelled` (not overwritten with `StateDone`).

### TC-191-03: `targetsOwnRepo` blocks `StructuredPlanner` sub-goals when `PublishRemote`, `Worktree` remote, or goal spec targets `agent-builder`

- **Requirement:** REQ-191-02
- **Level:** L2 (`internal/orchestrator/brightline_191_test.go`)
- **Step:** Construct `Orchestrator` with `StructuredPlanner` and test three configurations: (a) `baseConfig.PublishRemote = "https://github.com/tkdtaylor/agent-builder.git"` with bare goal `"fix lint issue"`; (b) `baseConfig.PublishRemote = "origin"` where `baseConfig.Worktree` is a git repo whose `origin` URL is `git@github.com:tkdtaylor/agent-builder.git`; (c) `SubGoal.TargetRepo = "git+https://github.com/tkdtaylor/agent-builder"` (stacked scheme).
- **Expected:** In all three cases `decideSpawnWorker` returns `DecisionDeny` naming the self-repo bright line and zero workers dispatch.

### TC-191-04: `skill.SelectForGoal` keyword matching routes natural-language `general-task` and `docs-fix` goals

- **Requirement:** REQ-191-03
- **Level:** L2 (`internal/skill/select_191_test.go`, `internal/orchestrator/skills_191_test.go`)
- **Step:** Using the live skill registry (`liveSkillRegistry()`), resolve natural-language prompts: (a) `"Write a threat model report summarizing authentication risks"` -> expect `"general-task"` (and `HeuristicClarifier.Clarify` returns `Ready == true` with zero repo questions); (b) `"Fix markdown lint formatting in docs/operating.md"` -> expect `"docs-fix"`; (c) `"Implement retry backoff in internal/client/http.go for github.com/example/app"` -> expect `"coding-agent"`. Also verify word-boundary safety so unrelated substrings do not misfire.
- **Expected:** Each prompt selects the expected recipe and `make fitness-skill-isolation` (`F-016`) passes.

### TC-191-05: `LLMGoalAnalyzer` falls back to `HeuristicGoalAnalyzer` on non-JSON prose

- **Requirement:** REQ-191-04
- **Level:** L2 (`internal/orchestrator/planner/analyzer_191_test.go`)
- **Step:** Configure `LLMGoalAnalyzer` with a stub `Invoker` returning `"Sorry, I cannot output JSON right now"` for question `"What does the verification gate check?"`.
- **Expected:** `parse` returns a non-nil error, triggering `HeuristicGoalAnalyzer` fallback, which classifies the question as `KindAnswer` (rather than erroneously returning `KindCoding`).

### TC-191-06: `Planner`, `Clarifier`, and `GoalAnalyzer` propagate `context.Context` cancellation and deterministic recipe lists

- **Requirement:** REQ-191-04
- **Level:** L2 (`internal/orchestrator/planner/context_191_test.go`)
- **Step:** (a) Pass a cancelled `ctx` into `Orchestrator.BeginGoal(ctx, goal)` and `ConfirmAndPlan(ctx, goal)` configured with `LLMGoalAnalyzer`, `LLMClarifier`, and `LLMPlanner` whose `Invoker` blocks on `<-invCtx.Done()`. (b) Call `LLMPlanner.Plan` 20 times with `KnownRecipes: map[string]bool{"z": true, "a": true, "m": true}` and capture the rendered prompt.
- **Expected:** (a) `invCtx.Done()` is already closed / unblocks immediately on cancellation. (b) All 20 rendered prompts are byte-for-byte identical (`"a, m, z"`).

### TC-191-07: Regression and fitness gate

- **Requirement:** REQ-191-05
- **Level:** L3
- **Step:** Run `go test -race -count=1 ./internal/skill/... ./internal/orchestrator/... ./internal/cli/... && make check`.
- **Expected:** All tests and fitness checks pass (`All checks passed.`).

## Verification plan

- **Highest level achievable:** L5 `runControlLoop` / `RunToCompletion` integration tests and 50-run `-race` stress tests.
- **Command:** `go test -race -count=1 ./internal/skill/... ./internal/orchestrator/... ./internal/cli/... && make check`
