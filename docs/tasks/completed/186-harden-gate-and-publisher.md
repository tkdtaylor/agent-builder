# Task 186: Reorder and harden `Gate` steps and `Publisher` ref/hook safety

**Project:** agent-builder
**Created:** 2026-12-30
**Status:** completed
**Model tier:** balanced

## Goal

Ensure malware and supply-chain scanners execute before any Go build or test step, isolate Gate subprocess environments and cancellation process groups, and harden `publisher.GitHubCLI` against untrusted branch refspecs, `.git/hooks` host execution, ignored `request.Worktree` values, and closed-PR reuse.

## Context

1. Both `runtime.newProductionGate` (`internal/runtime/run.go:1760-1774`) and `cli.newProductionGate` (`internal/cli/cli.go:297-311`) run `GoBuildStep`, `GoVetStep`, and `GoTestStep` (with `cmd.Env == nil` inheriting all host secrets) before `DepScanStep` and `CodeScannerStep`. `DepScanStep` (`internal/gate/go_steps.go:98-106`) also skips scanning whenever root `go.sum` is absent, even if `vendor/` or nested `go.sum` files exist.
2. `gate` steps accept no `context.Context`, buffer unbounded output, and accept empty `repoPath` and 0-step `gate.New()`.
3. `publisher.GitHubCLI.Publish` (`internal/publisher/publisher.go:87-142`) normalizes `request.Worktree` at line 88 and then overwrites `cmd.Dir` with `p.worktree` at line 116; passes unvalidated LLM `request.Branch` strings directly to `git push` (allowing `+HEAD:main`, `:main`, `--mirror`) without `-c core.hooksPath=/dev/null` (executing untrusted `.git/hooks/pre-push` on the host); reuses closed/merged PRs from `gh pr view`; and forwards full `os.Environ()`.

## Requirements

| Req ID | Description | Priority |
|--------|-------------|----------|
| REQ-186-01 | Production gate runs `CodeScannerStep` and `DepScanStep` before `GoFmtStep`, `GoBuildStep`, `GoVetStep`, `GoTestStep`, and `GolangciLintStep`; `DepScanStep` scans all `go.sum` files in the worktree and fails closed when `vendor/` exists without a corresponding `go.sum`. | must have |
| REQ-186-02 | Gate step execution scrubs `cmd.Env` to a minimal toolchain whitelist, bounds captured output size, rejects zero-step `gate.New()` and blank `repoPath`, and supports `VerifyContext(ctx, repoPath)` with process-group termination on cancellation. | must have |
| REQ-186-03 | `publisher.GitHubCLI.Publish` executes in `request.Worktree`, validates `request.Branch` (git ref format, rejecting leading `-`/`+`/`:` and `main`/`master`/`HEAD`), passes `-c core.hooksPath=/dev/null` and `--` to `git push`, requires `state == "OPEN"` on `gh pr view`, and scrubs `cmd.Env`. | must have |
| REQ-186-04 | All gate, publisher, runtime, and CLI tests (`-race`) plus `F-002` and `make check` pass. | must have |

## Readiness gate

- [x] Test spec `docs/tasks/test-specs/186-harden-gate-and-publisher-test-spec.md` exists

## Implementation outline

1. Run `scripts/start-task.sh 186 harden-gate-and-publisher`.
2. In `internal/gate/gate.go` and `internal/gate/go_steps.go`:
   - Reject `len(steps) == 0` in `gate.New` and blank `repoPath` in `Verify` / `VerifyContext`.
   - Add `VerifyContext(ctx context.Context, repoPath string) Verdict` (with `Verify` delegating to `context.Background()`), running step commands with `SysProcAttr{Setpgid: true}`, process-group kill on cancel, a bounded output buffer, and a scrubbed toolchain `cmd.Env` (`PATH`, `HOME`, `TMPDIR`, `GOPATH`, `GOMODCACHE`, `GOCACHE`, `GOROOT`, `GOFLAGS`, `GOPROXY`, `GOSUMDB`).
   - Update `DepScanStep` to discover root and nested `go.sum` files and fail closed when a `vendor/` directory exists without a `go.sum`.
3. Reorder `newProductionGate` in `internal/runtime/run.go` and `internal/cli/cli.go` so `CodeScannerStep` and `DepScanStep` run first (updating any existing step-order test assertions intentionally).
4. In `internal/publisher/publisher.go`:
   - Thread `request.Worktree` into `p.run`, validate `request.Branch` (rejecting leading `-`, `+`, `:`, `..`, control/space chars, `@{`, `.lock`, `main`, `master`, `HEAD`, and confirming `git check-ref-format --branch`), run `git -c core.hooksPath=/dev/null push <remote> -- <branch>`, filter `gh pr view --json url,number,state` to `state == "OPEN"`, check `ctx.Err()` before fallback `gh pr create`, and scrub `commandEnv()` to safe git/gh variables.
5. Add tests in `internal/gate/`, `internal/publisher/`, `internal/runtime/`, and `internal/cli/`.
6. Update `docs/spec/behaviors.md` (`B-001`, `B-005`, `B-020`) and `docs/spec/interfaces.md`, then run `make check`.

## Acceptance criteria

- [x] [REQ-186-01] TC-186-01/02: `CodeScannerStep` and `DepScanStep` execute before `go` steps; `vendor/` without `go.sum` fails closed and nested `go.sum` files are scanned.
- [x] [REQ-186-02] TC-186-03/04: Gate scrubs ambient secrets, caps output size, rejects 0-step gates and blank paths, and kills hung step process groups on cancel.
- [x] [REQ-186-03] TC-186-05/06/07: `Publisher` uses `request.Worktree`, disables `.git/hooks`, blocks refspec/flag injection and protected branches, and skips closed/merged PRs.
- [x] [REQ-186-04] TC-186-08: `-race` tests and `make check` pass.

## Verification plan

- **Highest level achievable:** L5 live-git and stub-binary verification across `internal/gate`, `internal/publisher`, `internal/runtime`, and `internal/cli`.
- **Command:** `go test -race -count=1 ./internal/gate/... ./internal/publisher/... ./internal/runtime/... ./internal/cli/... && make check`

## Spec/doc footprint (update in the feat commit)

- `docs/spec/behaviors.md` (`B-001`, `B-005`, `B-020`)
- `docs/spec/interfaces.md` (`Gate` and `GitHubCLI` contracts)

## Dependencies

- **Blocks on:** none
- **Blocks:** Task 187, Task 197
