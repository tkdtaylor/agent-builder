# Task 184: Reconcile `agent-builder` top-level documentation and spec drift through Task 183

**Project:** agent-builder
**Created:** 2026-10-31
**Status:** completed

## Goal

Update `README.md`, `AGENTS.md`, `docs/spec/SPEC.md`, and `docs/plans/roadmap.md` so they accurately reflect the implemented and verified capabilities through Task 183, removing stale claims that features built in Tasks 135 through 183 are unbuilt or unsupported.

## Context

Our ecosystem review identified six concrete documentation drift items in `agent-builder`:
1. `README.md`, `docs/spec/architecture.md`, `docs/spec/configuration.md`, and `docs/spec/interfaces.md` still state that cloud brains (`claude-cli`, `antigravity-cli`) fail closed with `ErrSingleShotUnsupported` on `Completer` / `LLMPlanner`, whereas ADR 059 (Tasks 135, 136, 143) implemented cloud `Completer` support for both `claude-cli` and `antigravity-cli`.
2. `README.md` and `docs/plans/roadmap.md` list `memory-guard` as `"targeted, not yet composed"`, whereas Tasks 084, 165, 172, 173, and 181 wired `memory-guard` as the read/write/delete-gated durable `PlanStore` (`AGENT_BUILDER_MEMORY_GUARD_BIN`).
3. `README.md`, `AGENTS.md`, and `docs/plans/roadmap.md` list persistent cross-session memory, the always-on daemon (`agent-builder daemon` + `AGENT_BUILDER_SCHEDULE_PATH`), the skill system (`internal/skill`), and non-coding execution (`general-task`) as not yet built.
4. `README.md` omits `agent-builder daemon` from the CLI subcommands list.
5. `AGENTS.md` and `docs/spec/SPEC.md` omit the F-015 and F-016 fitness functions (`fitness-skill-isolation`) and the new `internal/` packages (`runstore`, `skill`, `recipe/generaltask`).

## Requirements

| Req ID | Description | Priority |
|--------|-------------|----------|
| REQ-184-01 | `README.md` building-blocks table marks `memory-guard` as `✅ durable PlanStore (read/write/delete gate)` and `agent-mesh` as `✅ wire-compatible envelope signing/verification`, documents `daemon` and `general-task`, and corrects the `LLMPlanner` / `Completer` cloud-brain note. | must have |
| REQ-184-02 | `AGENTS.md` and `docs/spec/SPEC.md` reflect the current capability set (including `daemon`, durable `RunStore` and `PlanStore`, `internal/skill`, `general-task` recipe, and fitness functions through F-016). | must have |
| REQ-184-03 | `docs/plans/roadmap.md` records Tasks 164 through 184 as completed (`✅`). | must have |
| REQ-184-04 | Automated doc-drift test (`internal/cli/doc_drift_184_test.go`) verifies `README.md`, `SPEC.md`, and `roadmap.md` are free of the stale claims, and `make check` (including `make fitness-diagrams-render`) passes. | must have |

## Readiness gate

- [x] Test spec `docs/tasks/test-specs/184-reconcile-agent-builder-docs-and-spec-drift-test-spec.md` exists
- [x] Tasks 178 through 183 completed

## Implementation outline

1. Run `scripts/start-task.sh 184 reconcile-agent-builder-docs-and-spec-drift`.
2. Update `README.md`, `AGENTS.md`, `docs/spec/SPEC.md`, `docs/plans/roadmap.md`, `docs/spec/architecture.md`, `docs/spec/configuration.md`, and `docs/spec/interfaces.md`.
3. Add `internal/cli/doc_drift_184_test.go` asserting the key drift items remain resolved.
4. Run `make check`.

## Acceptance criteria

- [x] [REQ-184-01] TC-184-01: `README.md` documents `memory-guard` composition, `daemon`, `general-task`, and cloud `Completer` support.
- [x] [REQ-184-02] TC-184-02: `docs/spec/SPEC.md` lists fitness functions through F-016 and current system summary.
- [x] [REQ-184-03] TC-184-03: `docs/plans/roadmap.md` records the general-agent and ecosystem seam tasks through 184 as completed.
- [x] [REQ-184-04] TC-184-04: `make check` passes.

## Verification plan

- **Highest level achievable:** L2/L3 automated doc-drift assertions + `make check`.
- **Command:** `go test -race -count=1 ./internal/cli/... -run TestTC184 && make check`
