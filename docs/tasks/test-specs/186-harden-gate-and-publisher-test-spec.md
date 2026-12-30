# Test Spec 186: Reorder and harden `Gate` steps and `Publisher` ref/hook safety

**Linked task:** [`docs/tasks/completed/186-harden-gate-and-publisher.md`](../completed/186-harden-gate-and-publisher.md)
**Written:** 2026-12-30
**Status:** ready for implementation

## Context

`newProductionGate` currently executes `go build`, `go vet`, and `go test ./...` on the host with full `os.Environ()` secrets before `DepScanStep` and `CodeScannerStep` run, and `DepScanStep` passes silently when root `go.sum` is deleted alongside a `vendor/` directory. Meanwhile, `publisher.GitHubCLI.Publish` ignores `request.Worktree` in `p.run`, passes untrusted LLM branch strings to `git push` without ref validation or hook suppression, and reuses closed/merged PRs.

## Requirements coverage

| Req ID | Description | Test cases |
|--------|-------------|------------|
| REQ-186-01 | Production gate runs `CodeScannerStep` and `DepScanStep` before any Go build/vet/test/lint step, and `DepScanStep` scans nested lockfiles and rejects `vendor/` without a scanned `go.sum`. | TC-186-01, TC-186-02 |
| REQ-186-02 | Gate steps scrub `cmd.Env` to a minimal toolchain whitelist, bound captured output size, reject blank `repoPath` and zero-step `gate.New()`, and terminate step process groups on context cancellation. | TC-186-03, TC-186-04 |
| REQ-186-03 | `publisher.GitHubCLI.Publish` honors `request.Worktree`, rejects invalid/protected/flag-shaped branch refs, disables `.git/hooks`, checks `state == "OPEN"` on `gh pr view`, and scrubs `cmd.Env`. | TC-186-05, TC-186-06, TC-186-07 |
| REQ-186-04 | Full test suite (with `-race`) and `F-002` / `make check` pass. | TC-186-08 |

## Test cases

### TC-186-01: Production gate executes scanners before `go build` and `go test`

- **Requirement:** REQ-186-01
- **Level:** L5 (`internal/runtime/gate_order_186_test.go`, `internal/cli/cli_186_test.go`)
- **Step:** Construct the live production gate via both `runtime.newProductionGate()` and `cli.newProductionGate()`, point `PATH` at stub binaries where `code-scanner` exits `1` and `go` writes a marker file if invoked, and run `Verify(worktree)`.
- **Expected:** `Verdict.OK == false` on `code-scanner` (Step 1), `dep-scan` is Step 2 when `code-scanner` passes, and the `go` binary marker file is never created when either scanner fails.

### TC-186-02: `DepScanStep` rejects `vendor/` bypass and scans nested module `go.sum` files

- **Requirement:** REQ-186-01
- **Level:** L2 (`internal/gate/depscan_186_test.go`)
- **Step:** (a) Create a worktree with `go.mod` and `vendor/modules.txt` (or non-empty `vendor/`) and no `go.sum`, then run `DepScanStep.Run`. (b) Create a worktree with no root `go.sum` and `submod/go.sum`, then run `DepScanStep.Run` against a recording `dep-scan` shim.
- **Expected:** (a) `StepResult.OK == false` naming `vendor` without `go.sum`. (b) `dep-scan` is invoked for `submod/go.sum` and a non-zero exit fails the step.

### TC-186-03: Gate scrubs ambient secrets, bounds output, and rejects zero-step or blank-path calls

- **Requirement:** REQ-186-02
- **Level:** L2 (`internal/gate/gate_186_test.go`)
- **Step:** (a) Export `ANTHROPIC_API_KEY=secret-1`, `AGENT_BUILDER_TELEGRAM_BOT_TOKEN=secret-2`, and `GITHUB_TOKEN=secret-3` via `t.Setenv`, run `GoTestStep` against a fixture test that prints `os.Environ()`. (b) Run a step emitting 10 MiB of output. (c) Call `gate.New()` with zero steps and `Verify("")` with a blank `repoPath`.
- **Expected:** (a) None of the secret env vars are visible to `go test`. (b) `StepResult.Output` is capped at the configured max byte limit with a truncation marker (no unbounded allocation). (c) `gate.New()` returns an error on zero steps, and `Verify("")` returns `Verdict{OK: false}` without executing in the host process CWD.

### TC-186-04: Context-aware gate cancels hung step subprocess groups

- **Requirement:** REQ-186-02
- **Level:** L5 (`internal/gate/gate_186_test.go`)
- **Step:** Invoke `Gate.VerifyContext(ctx, worktree)` with a 100ms timeout context where a stub `go` binary spawns a grandchild `sleep 30` holding stdout open.
- **Expected:** `VerifyContext` returns `Verdict{OK: false}` within 2s and kills the entire process group so no grandchild remains alive.

### TC-186-05: `GitHubCLI.Publish` uses `request.Worktree` and disables `.git/hooks`

- **Requirement:** REQ-186-03
- **Level:** L5 (`internal/publisher/publisher_186_test.go`)
- **Step:** Construct `NewGitHubCLI` with `Worktree: dirA`, place an executable `.git/hooks/pre-push` inside `dirB` that writes `/tmp/pwned` and exits `1`, and call `Publish(ctx, Request{Worktree: dirB, Remote: bareRemote, Branch: "task/186-ok"})` using the real `git` binary and a stub `gh` binary.
- **Expected:** `Publish` runs `git push` inside `dirB` (pushing `dirB`'s branch to `bareRemote`, not `dirA`), passes `-c core.hooksPath=/dev/null` so `pre-push` never executes, and scrubs unrelated host secrets from `cmd.Env`.

### TC-186-06: `GitHubCLI.Publish` rejects refspec injection, option flags, and protected target branches

- **Requirement:** REQ-186-03
- **Level:** L2 (`internal/publisher/publisher_186_test.go`)
- **Step:** Call `Publish` with each branch string: `"+HEAD:main"`, `":main"`, `"--mirror"`, `"-u"`, `"main"`, `"master"`, `"HEAD"`, `"feat..bad"`, `"feat/~1"`, and `"feat branch"` against recording `git` and `gh` shims.
- **Expected:** Every call returns a non-nil validation error before invoking `git` or `gh` (zero shim invocations); valid branches like `"task/186-fix"` invoke `git push -c ... <remote> -- refs/heads/task/186-fix` (or validated branch after `--`).

### TC-186-07: `GitHubCLI.Publish` creates a new PR when `gh pr view` returns a closed or merged PR

- **Requirement:** REQ-186-03
- **Level:** L2 (`internal/publisher/publisher_186_test.go`)
- **Step:** Stub `gh pr view` to return JSON for a `CLOSED` or `MERGED` PR on `task/186-reuse`, and stub `gh pr create` to return `https://github.com/example/repo/pull/42`.
- **Expected:** `Publish` ignores the non-open PR, invokes `gh pr create`, and returns `PRURL == "https://github.com/example/repo/pull/42"`.

### TC-186-08: Regression and fitness gate

- **Requirement:** REQ-186-04
- **Level:** L3
- **Step:** Run `go test -race -count=1 ./internal/gate/... ./internal/publisher/... ./internal/runtime/... ./internal/cli/... && make check`.
- **Expected:** All tests and fitness checks pass (`All checks passed.`).

## Verification plan

- **Highest level achievable:** L5 live-git and stub-tool subprocess tests across `internal/gate`, `internal/publisher`, `internal/runtime`, and `internal/cli`.
- **Command:** `go test -race -count=1 ./internal/gate/... ./internal/publisher/... ./internal/runtime/... ./internal/cli/... && make check`
