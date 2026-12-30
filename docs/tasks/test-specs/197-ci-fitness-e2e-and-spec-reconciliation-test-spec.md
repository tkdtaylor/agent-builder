# Test Spec 197: Add GitHub Actions CI, widen fitness checks, add binary E2E suite, and reconcile `docs/spec/` drift

**Linked task:** [`docs/tasks/backlog/197-ci-fitness-e2e-and-spec-reconciliation.md`](../backlog/197-ci-fitness-e2e-and-spec-reconciliation.md)
**Written:** 2026-12-30
**Status:** ready for implementation

## Context

Even after Tasks 185-196 land, four repository-level verification and documentation gaps remain:

1. `.github/workflows/` does not exist, and `Makefile` `test` runs `go test ./...` without `-race`.
2. `F-002` (`fitness-gate-blocking`) scans only `cmd/agent-builder` and `internal/gate` (missing `internal/cli`, `internal/runtime`, and `internal/recipe`), `F-010` scans `./internal/orchestrator` non-recursively, `.claude/scripts/spec-coverage-check.py` omits `internal/**/*_test.go` and `cmd/**/*_test.go`, and `scripts/l6-preflight.sh` + `scripts/l6-probe.sh` hard-block on removed `srt` and ignore `CLAUDE_CODE_OAUTH_TOKEN`.
3. `tests/e2e/` lacks binary E2E coverage for `ask`, `run` with `general-task`, `orchestrate` (interactive approvals + Telegram round-trip), and `daemon` (scheduler + crash rehydration), while `filteredEnv()` leaks newer `AGENT_BUILDER_*` env vars.
4. `docs/spec/{SPEC,architecture,behaviors,interfaces,configuration,data-model}.md`, `docs/architecture/{diagrams,overview,tech-stack}.md`, `docs/operating.md`, and `docs/tasks/test-specs/` contain stale `srt`/stateless/signature entries, duplicate `B-038`, and broken `../backlog/` relative links.

## Requirements coverage

| Req ID | Description | Test cases |
|--------|-------------|------------|
| REQ-197-01 | `.github/workflows/ci.yml` runs formatting, `golangci-lint`, `go test -race -count=1 ./...`, `make fitness`, and `scripts/check-task-state.sh` on push and pull_request, and `make test` / `make check` runs with `-race`. | TC-197-01 |
| REQ-197-02 | `F-002` covers `internal/cli`, `internal/runtime`, and `internal/recipe`; `F-010` covers `./internal/orchestrator/...`; `.claude/scripts/spec-coverage-check.py` discovers `internal/` and `cmd/` Go tests; and `scripts/l6-preflight.sh` / `l6-probe.sh` remove `srt`/`gods` checks and accept `CLAUDE_CODE_OAUTH_TOKEN`. | TC-197-02, TC-197-03 |
| REQ-197-03 | `tests/e2e` `filteredEnv()` strips all ambient `AGENT_BUILDER_*` vars, and new binary E2E tests exercise `ask`, `run` (`general-task`), `orchestrate` (stdin + Telegram stub approval round-trip), and `daemon` (scheduled goal + runstore rehydration). | TC-197-04 |
| REQ-197-04 | `docs/spec/*`, `docs/architecture/*`, `docs/operating.md`, and `docs/tasks/test-specs/*` reconcile all post-184 contracts with unique `B-NNN` IDs, valid links, and valid GitHub Mermaid diagrams (`F-009`). | TC-197-05 |

## Test cases

### TC-197-01: CI workflow validation and `-race` enabled in `make check`

- **Requirement:** REQ-197-01
- **Level:** L3 (`tests/e2e/ci_workflow_197_test.go`)
- **Step:** Parse `.github/workflows/ci.yml` and assert trigger events (`push`, `pull_request`), Go toolchain version matching `go.mod`, and steps running `gofmt`, `golangci-lint`, `go test -race`, `make fitness`, and `scripts/check-task-state.sh`; run `make check`.
- **Expected:** Workflow YAML is valid and complete, and `make check` executes `-race` cleanly with 0 flakes.

### TC-197-02: Widened `F-002` and `F-010` catch violations in `internal/cli`, `internal/runtime`, `internal/recipe`, and `internal/orchestrator/...`

- **Requirement:** REQ-197-02
- **Level:** L3 (`tests/e2e/fitness_197_test.go`)
- **Step:** Point `F-002`'s scan target override (or temp fixture) at a Go file under `internal/cli`, `internal/runtime`, and `internal/recipe` containing `--skip-verify` or `SKIP_CODE_SCANNER`; verify non-zero exit. Verify `F-010` inspects `./internal/orchestrator/...` and `make fitness` passes on the real tree.
- **Expected:** All negative fixtures fail `F-002` non-zero, and the clean working tree passes `make fitness`.

### TC-197-03: `spec-coverage-check.py` finds `internal/` tests and `l6-preflight.sh` / `l6-probe.sh` succeed without `srt` and with `CLAUDE_CODE_OAUTH_TOKEN`

- **Requirement:** REQ-197-02
- **Level:** L2 (`scripts/tests/l6-probe-test.sh`, `tests/e2e/scripts_197_test.go`)
- **Step:** (a) Run `.claude/scripts/spec-coverage-check.py` against a spec whose `TC-` markers live solely in already-committed `internal/**/*_test.go` files. (b) Run `bash scripts/tests/l6-probe-test.sh` with `srt` and `gods` absent from `PATH` and `CLAUDE_CODE_OAUTH_TOKEN` set (`ANTHROPIC_API_KEY` unset).
- **Expected:** (a) Hook exits `0` recognizing committed `internal/` tests. (b) Preflight and probe dry-run pass without demanding `srt` or `gods`, and OAuth credentials do not cause false skips.

### TC-197-04: Binary E2E tests for `ask`, `run` (`general-task`), `orchestrate`, `daemon`, and clean `filteredEnv`

- **Requirement:** REQ-197-03
- **Level:** L5 (`tests/e2e/control_plane_197_e2e_test.go`)
- **Step:** Build the real `cmd/agent-builder` binary once and execute four subprocess E2E scenarios (even when `AGENT_BUILDER_EXEC_SANDBOX_BIN=/nonexistent` is exported in the parent test process to prove `filteredEnv` isolation):
  1. `agent-builder ask --entry local-ollama "ping"` against an `httptest` Ollama server -> prints answer, exits `0`.
  2. `agent-builder run` with `AGENT_BUILDER_RECIPE=general-task` and `AGENT_BUILDER_OUTPUT_FILE` -> writes verified `0600` artifact, exits `0`.
  3. `agent-builder orchestrate` over both stdin (`clarify -> confirm -> approve <goalID> -> completion`) and an `httptest` Telegram server (`plaintext` mode round-trip) -> replies delivered, exits `0`.
  4. `agent-builder daemon` with `AGENT_BUILDER_SCHEDULE_PATH` and a pre-seeded `AGENT_BUILDER_RUN_STORE_DIR` record -> rehydrates, fires scheduled goal, and exits `0` on `SIGTERM` removing its lock file.
- **Expected:** All four binary E2E tests pass with zero ambient env leakage.

### TC-197-05: Spec drift assertions across `docs/spec/`, `docs/architecture/`, and `docs/tasks/test-specs/`

- **Requirement:** REQ-197-04
- **Level:** L2/L3 (`internal/cli/doc_drift_197_test.go`)
- **Step:** Assert programmatically that: (a) `docs/spec/behaviors.md` has zero duplicate `### B-NNN:` headings and zero active `sandbox-runtime-backed` claims in `B-019`; (b) `docs/spec/data-model.md` documents durable stores and current `runtime.Config` without `SandboxRuntime`; (c) `docs/spec/interfaces.md` matches `NewCompleterExecutor`'s actual Go signature and lists `ask` and `daemon` in the CLI synopsis; (d) `docs/spec/architecture.md` has zero `internal/scheduler` references and lists all four built-in skills; (e) `docs/spec/configuration.md` documents `AGENT_BUILDER_INTAKE` and the 2-level `approve`/`pair approve` grammars; (f) every relative task link in `docs/tasks/test-specs/*-test-spec.md` resolves to an existing file on disk; and (g) `make fitness-diagrams-render` passes.
- **Expected:** All assertions and `make check` pass (`All checks passed.`).

## Verification plan

- **Highest level achievable:** L5 compiled-binary E2E suite across all CLI subcommands plus `make check` with `-race`.
- **Command:** `go test -race -count=1 ./... && bash scripts/tests/l6-probe-test.sh && bash scripts/check-task-state.sh && make check`
