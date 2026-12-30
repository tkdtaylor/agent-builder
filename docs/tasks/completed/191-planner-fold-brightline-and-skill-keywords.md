# Task 191: Fix `StructuredPlanner` fold preservation, `targetsOwnRepo` base-config check, and skill keyword matching

**Project:** agent-builder
**Created:** 2026-12-30
**Status:** completed
**Model tier:** balanced

## Goal

Preserve folded `Additional information:` notes on `StructuredPlanner` sub-goals, enforce the self-repo bright line against `baseConfig.PublishRemote` and `Worktree` git remotes, add keyword-based skill matching in `internal/skill`, fix `LLMGoalAnalyzer` non-JSON fallback and context propagation, and eliminate the `goalActor` `a.goal.Spec` data race.

## Context

1. `StructuredPlanner.Plan` (`internal/orchestrator/planner.go:86-111`) breaks at `"Additional information:"` without appending the folded block to `SubGoal.Task.Spec`, discarding operator `info` clarifications and `RunToCompletion` retry failure feedback.
2. `targetsOwnRepo` (`internal/orchestrator/containment.go:208-234`) inspects only `SubGoal` fields (empty on `StructuredPlanner` goals) and ignores `o.baseConfig.PublishRemote` and `o.baseConfig.Worktree`, letting goals dispatch against `github.com/tkdtaylor/agent-builder` via env defaults.
3. `skill.SelectForGoal` (`internal/skill/select.go:27-35`) requires the full multi-word `Description` substring verbatim (`"generaltask artifact synthesis"`), so natural-language non-coding goals never match `"general-task"` or `"docs-fix"`.
4. `LLMGoalAnalyzer.parse` (`internal/orchestrator/planner/analyzer_llm.go:179-202`) returns `KindCoding, nil` on arbitrary non-JSON prose (bypassing heuristic fallback), `LLMPlanner` iterates `KnownRecipes` map keys in random order, `Planner`/`Clarifier`/`GoalAnalyzer` drop `context.Context`, and `goalActor` races `a.goal.Spec` between `run` and `applyInfo` (`TestTC128_06_ClarifyingLingerLoop`) while `EndConversation` overwrites `StateCancelled` with `StateDone`.

## Requirements

| Req ID | Description | Priority |
|--------|-------------|----------|
| REQ-191-01 | `StructuredPlanner.Plan` appends any `"Additional information:"` section onto every emitted `SubGoal.Task.Spec` without turning folded bullets into separate sub-goals; `goalActor` synchronizes `a.goal` access under a mutex and preserves `StateCancelled` on conversation teardown. | must have |
| REQ-191-02 | `targetsOwnRepo` checks `SubGoal` fields, goal-text repo references, `o.baseConfig.PublishRemote`, and `o.baseConfig.Worktree`'s git remote URL (stripping stacked URL schemes) so no `StructuredPlanner` sub-goal can target `github.com/tkdtaylor/agent-builder`. | must have |
| REQ-191-03 | `skill.Manifest` adds `Keywords []string` (preserving `F-016` stdlib-only isolation); `SelectForGoal` matches case-insensitive keywords on word/phrase boundaries, and `internal/orchestrator/skills.go` registers natural-language keywords for built-in skills. | must have |
| REQ-191-04 | `LLMGoalAnalyzer.parse` returns an error when no valid JSON classification object is present (triggering `HeuristicGoalAnalyzer` fallback), `LLMPlanner` sorts `KnownRecipes`, and `Planner`, `Clarifier`, and `GoalAnalyzer` thread `context.Context`. | must have |
| REQ-191-05 | 50 `-race` iterations of `TestTC128_06_ClarifyingLingerLoop` and `make check` (`F-010`, `F-013`, `F-014`, `F-016`) pass. | must have |

## Readiness gate

- [x] Test spec `docs/tasks/test-specs/191-planner-fold-brightline-and-skill-keywords-test-spec.md` exists

## Implementation outline

1. Run `scripts/start-task.sh 191 planner-fold-brightline-and-skill-keywords`.
2. In `internal/orchestrator/planner.go`:
   - Split `goal.Spec` at the first `"Additional information:"` line into `(headerPart, foldSuffix)`, parse sub-goals from `headerPart` as today, and append `"\n\n" + foldSuffix` onto each `SubGoal.Task.Spec` when `foldSuffix != ""`.
3. In `internal/cli/goal_actor.go` (and `goal_actor_test.go`) + `internal/orchestrator/conversation.go`:
   - Guard `a.goal` reads/writes with `a.goalMu` (and mutex-guard `spyClarifier` in `goal_actor_test.go`); in `EndConversation`, do not overwrite `StateCancelled` with `StateDone`.
4. In `internal/orchestrator/containment.go`:
   - Loop scheme stripping in `CanonicalizeRepo`; extend `decideSpawnWorker` / `targetsOwnRepo` to inspect `o.baseConfig.PublishRemote`, resolved git remote of `o.baseConfig.Worktree` when `PublishRemote` is a remote alias (e.g. `"origin"`), and repo URLs embedded in `sub.Task.Spec`.
5. In `internal/skill/manifest.go`, `internal/skill/select.go`, and `internal/orchestrator/skills.go`:
   - Add `Keywords []string` to `skill.Manifest`; match `Name`, `Keywords` (word/phrase boundary), and `Description` in deterministic sorted-skill order (evaluating specialized non-fallback skills ahead of generic fallback keywords); populate clear keywords for `general-task` (e.g. `"summarize"`, `"report"`, `"threat model"`, `"draft"`, `"briefing"`, `"analyze"`, `"postmortem"`), `docs-fix` (`"markdown"`, `"readme"`, `"docs"`, `"documentation"`, `"typo"`), and `agent-builder-worker`.
6. In `internal/orchestrator/{planner,clarifier,analyzer}.go` and `internal/orchestrator/planner/*.go`:
   - Thread `ctx context.Context` (or context-aware methods bridged cleanly), remove the permissive non-JSON `KindCoding` catch-all in `LLMGoalAnalyzer.parse` so invalid prose returns an error and falls back to `HeuristicGoalAnalyzer`, and sort `knownRecipeNames()` in `LLMPlanner`.
7. Add tests per Test Spec 191, update `docs/spec/{behaviors,interfaces,data-model}.md`, and run `make check`.

## Acceptance criteria

- [x] [REQ-191-01] TC-191-01/02: `StructuredPlanner` preserves folded `Additional information:` on sub-goal specs, `TestTC128_06` passes 50 `-race` runs, and `cancel` keeps `StateCancelled`.
- [x] [REQ-191-02] TC-191-03: `targetsOwnRepo` blocks `agent-builder` targets configured via `PublishRemote`, git `origin`, or stacked URL schemes.
- [x] [REQ-191-03] TC-191-04: Natural-language non-coding and docs goals select `"general-task"` and `"docs-fix"` with `F-016` green.
- [x] [REQ-191-04] TC-191-05/06: `LLMGoalAnalyzer` falls back on non-JSON prose, `LLMPlanner` orders recipes deterministically, and `ctx` cancellation aborts in-flight LLM planning/analysis.
- [x] [REQ-191-05] TC-191-07: `-race` suite and `make check` pass.

## Verification plan

- **Highest level achievable:** L5 `RunToCompletion` / `goalActor` harnesses and 50-run `-race` verification.
- **Command:** `go test -race -count=1 ./internal/skill/... ./internal/orchestrator/... ./internal/cli/... && go test -race -count=50 ./internal/cli/... -run TestTC128_06 && make check`

## Spec/doc footprint (update in the feat commit)

- `docs/spec/interfaces.md` (`skill.Manifest.Keywords`, context-aware `Planner`/`Clarifier`/`GoalAnalyzer`)
- `docs/spec/behaviors.md` (`StructuredPlanner` fold preservation and self-repo bright-line scope)

## Dependencies

- **Blocks on:** none
- **Blocks:** Task 192, Task 197
