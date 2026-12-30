# Task 197: Add GitHub Actions CI, widen fitness checks, add binary E2E suite, and reconcile `docs/spec/` drift

**Project:** agent-builder
**Created:** 2026-12-30
**Status:** completed
**Model tier:** balanced

## Goal

Add automated GitHub Actions CI running `-race` and `make check`, close scan gaps in fitness checks (`F-002`, `F-010`) and `scripts/`, add compiled-binary E2E coverage for `ask`, `general-task`, `orchestrate` (stdin + Telegram), and `daemon` (scheduler + rehydration), and reconcile all remaining drift across `docs/spec/`, `docs/architecture/`, `docs/operating.md`, and `docs/tasks/test-specs/`.

## Context

1. `.github/workflows/` is absent despite `AGENTS.md` and `CONTRIBUTING.md` citing CI as Level 4 of the verification ladder, and `Makefile` runs `go test ./...` without `-race`.
2. `F-002` (`Makefile:57-110`) scans only `cmd/agent-builder` and `internal/gate` (missing `internal/cli`, `internal/runtime`, and `internal/recipe`); `F-010` checks `./internal/orchestrator` non-recursively; `.claude/scripts/spec-coverage-check.py:126-138` misses `internal/**/*_test.go` and `cmd/**/*_test.go`; and `scripts/l6-preflight.sh` + `scripts/l6-probe.sh` hard-block on removed `srt` and ignore `CLAUDE_CODE_OAUTH_TOKEN`.
3. `tests/e2e/` has zero compiled-binary E2E tests for `ask`, `general-task`, `orchestrate`, or scheduled/rehydrated `daemon`, and `filteredEnv()` (`tests/e2e/branch_pr_publication_test.go:231-260`) leaks newer `AGENT_BUILDER_*` env vars.
4. Sibling spec and doc files (`docs/spec/{SPEC,architecture,behaviors,interfaces,configuration,data-model}.md`, `docs/architecture/{diagrams,overview,tech-stack}.md`, `docs/operating.md`, `docs/plans/l6-operator-runbook.md`, and broken `../backlog/` links in `docs/tasks/test-specs/`) carry stale `srt`/stateless/signature claims and a duplicate `B-038` heading.

## Requirements

| Req ID | Description | Priority |
|--------|-------------|----------|
| REQ-197-01 | `.github/workflows/ci.yml` runs `gofmt -l .`, `golangci-lint run`, `go test -race -count=1 ./...`, `make fitness`, and `scripts/check-task-state.sh` on `push` and `pull_request`, and `Makefile` `test` includes `-race`. | must have |
| REQ-197-02 | `F-002` scans `cmd/agent-builder`, `internal/cli`, `internal/runtime`, `internal/gate`, and `internal/recipe`; `F-010` scans `./internal/orchestrator/...`; `.claude/scripts/spec-coverage-check.py` discovers `internal/` and `cmd/` tests; and `scripts/l6-preflight.sh` / `l6-probe.sh` drop retired `srt`/`gods` checks and honor `CLAUDE_CODE_OAUTH_TOKEN`. | must have |
| REQ-197-03 | `tests/e2e` `filteredEnv()` strips all ambient `AGENT_BUILDER_*` variables, and compiled-binary E2E tests exercise `ask`, `run` (`general-task`), `orchestrate` (stdin + Telegram stub round-trip), and `daemon` (scheduled goal + `RunStore` rehydration). | must have |
| REQ-197-04 | All `docs/spec/*`, `docs/architecture/*`, `docs/operating.md`, `docs/plans/l6-operator-runbook.md`, and `docs/tasks/test-specs/*` files reflect current post-196 code, carry unique `B-NNN` headings, resolve all relative links, and pass `F-009` (`make fitness-diagrams-render`). | must have |

## Readiness gate

- [x] Test spec `docs/tasks/test-specs/197-ci-fitness-e2e-and-spec-reconciliation-test-spec.md` exists
- [x] Tasks 185 through 196 merged

## Implementation outline

1. Run `scripts/start-task.sh 197 ci-fitness-e2e-and-spec-reconciliation`.
2. Add `.github/workflows/ci.yml` (Go + Python 3 + `golangci-lint`, running `make check` and `bash scripts/check-task-state.sh`) and update `Makefile` `test` to `go test -race ./...`.
3. Update `Makefile` (`fitness-gate-blocking` with `GATE_BLOCKING_DIRS ?= cmd/agent-builder internal/cli internal/runtime internal/gate internal/recipe`, `fitness-orchestrator-no-executor` scanning `./internal/orchestrator/...`, and `.gemini` pruned in `fitness-no-docker`), `.claude/scripts/spec-coverage-check.py` (`internal/**/*_test.go`, `cmd/**/*_test.go`, `.sh`), and `scripts/l6-preflight.sh` + `scripts/l6-probe.sh` + `scripts/validate-orchestrate-intake.sh`.
4. Harden `filteredEnv()` in `tests/e2e/branch_pr_publication_test.go` to strip `strings.HasPrefix(entry, "AGENT_BUILDER_")`, and add `tests/e2e/control_plane_197_e2e_test.go` testing `ask`, `run` (`general-task`), `orchestrate`, and `daemon`.
5. Reconcile `docs/spec/{SPEC,architecture,behaviors,interfaces,configuration,data-model,fitness-functions}.md`, `docs/architecture/{diagrams,overview,tech-stack}.md`, `docs/operating.md`, `docs/plans/l6-operator-runbook.md`, `AGENTS.md` (`gods` -> `dep-scan`), and stale `../backlog/` links in `docs/tasks/test-specs/*-test-spec.md`; add `internal/cli/doc_drift_197_test.go`.
6. Run `make check`, `bash scripts/tests/l6-probe-test.sh`, and `bash scripts/check-task-state.sh`.

## Acceptance criteria

- [x] [REQ-197-01] TC-197-01: `.github/workflows/ci.yml` is valid and `make check` runs with `-race` and 0 failures.
- [x] [REQ-197-02] TC-197-02/03: Widened `F-002`/`F-010`, `spec-coverage-check.py`, and `l6-preflight.sh`/`l6-probe.sh` pass all positive and negative tests.
- [x] [REQ-197-03] TC-197-04: Compiled-binary E2E suite passes for `ask`, `general-task`, `orchestrate`, and `daemon` with clean `filteredEnv` isolation.
- [x] [REQ-197-04] TC-197-05: Programmatic spec-drift assertions, relative-link checks, and `make fitness-diagrams-render` pass.

## Verification plan

- **Highest level achievable:** L5 compiled-binary E2E suite across all CLI subcommands plus `make check` (`-race` + lint + 16 fitness gates).
- **Command:** `go test -race -count=1 ./... && bash scripts/tests/l6-probe-test.sh && bash scripts/check-task-state.sh && make check`

## Spec/doc footprint (update in the feat commit)

- `docs/spec/SPEC.md`, `architecture.md`, `behaviors.md`, `interfaces.md`, `configuration.md`, `data-model.md`, `fitness-functions.md`
- `docs/architecture/diagrams.md`, `overview.md`, `tech-stack.md`
- `docs/operating.md`, `docs/plans/l6-operator-runbook.md`, `AGENTS.md`

## Dependencies

- **Blocks on:** Tasks 185, 186, 187, 188, 189, 190, 191, 192, 193, 194, 195, 196
- **Blocks:** none
