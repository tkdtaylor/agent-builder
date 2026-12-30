# Test Spec 188: Isolate concurrent worker worktrees, policy/vault sockets, shared audit chain, and router quota state

**Linked task:** [`docs/tasks/completed/188-concurrent-worker-isolation.md`](../completed/188-concurrent-worker-isolation.md)
**Written:** 2026-12-30
**Status:** ready for implementation

## Context

`orchestrate` and `daemon` run up to `MAX_GOALS=8` concurrent goals and `MAX_WORKERS=4` concurrent sub-goal workers inside one OS process, yet workers currently share one git `Worktree`, one clobbered `planScopedPolicy` daemon, PID-named Unix sockets (`agent-builder-policy-<pid>.sock`, `agent-builder-vault-<pid>.sock`), separate unserialized `*audit.BlockSink` instances over one hash-chain file, and non-atomic `os.WriteFile` truncations on `AGENT_BUILDER_ROUTER_STATE_PATH`.

## Requirements coverage

| Req ID | Description | Test cases |
|--------|-------------|------------|
| REQ-188-01 | Dispatched coding sub-goals run in isolated `git worktree add --detach` directories cleaned up after execution; `general-task` sub-goals always get isolated per-sub-goal temp directories. | TC-188-01 |
| REQ-188-02 | Concurrent goals and workers use isolated policy daemons and per-invocation temp Unix sockets (never `os.Getpid()` collisions or cross-goal allowlist clobbering), and `Resume` / `ResumeWithFold` / `ResumeApproval` / `ResumeFromRecord` configure plan-scoped policy before dispatch. | TC-188-02, TC-188-03 |
| REQ-188-03 | Orchestrator and concurrent workers share one mutex-serialized, non-sealing worker view of `audit.Sink` (enforcing `0600` permissions and preserving policy/tamper event details in `BlockSink`). | TC-188-04 |
| REQ-188-04 | Router quota state updates are atomic (temp+fsync+rename), nil-safe when `config.Executor != nil`, and race-free without lost usage counts across concurrent workers. | TC-188-05, TC-188-06 |
| REQ-188-05 | Full `-race` suite and fitness checks pass. | TC-188-07 |

## Test cases

### TC-188-01: Concurrent coding and `general-task` sub-goals execute in distinct worktrees

- **Requirement:** REQ-188-01
- **Level:** L5 (`internal/cli/concurrent_isolation_188_test.go`)
- **Step:** Seed a real `git init` repo as `AGENT_BUILDER_WORKTREE`, assemble `orchestrate`, and dispatch a plan with 3 concurrent coding sub-goals plus 2 concurrent `general-task` sub-goals whose executors record their `Worktree` and barrier-wait so all 4 `MAX_WORKERS` overlap.
- **Expected:** Every sub-goal observes a distinct `Worktree` directory path, zero `.git/index.lock` or `result.md` collisions occur, pushed branches land on the bare remote, and all ephemeral `git worktree` directories are removed once `dispatchPlan` returns.

### TC-188-02: Concurrent goals do not clobber each other's plan-scoped policy allowlist

- **Requirement:** REQ-188-02
- **Level:** L5 (`internal/cli/concurrent_isolation_188_test.go`)
- **Step:** Run two concurrent goals (`goal-A` using `coding-agent`, `goal-B` using `docs-fix`) through `assembleOrchestrate` against the fake policy-engine binary where `goal-A` pauses right before `decideSpawnWorker` while `goal-B` runs `ConfigureForPlan(planB)`.
- **Expected:** Both `goal-A` and `goal-B` evaluate against their own plan-derived allowlists and succeed; `goal-A` is never denied or disconnected when `goal-B` starts its policy scope. In addition, resuming a paused/rehydrated plan (`ResumeWithFold`, `ResumeApproval`, `ResumeFromRecord`) configures policy for that plan and allows its declared sub-goals.

### TC-188-03: Parallel `runtime.Run` workers allocate distinct Vault and Policy socket paths

- **Requirement:** REQ-188-02
- **Level:** L5 (`internal/runtime/socket_isolation_188_test.go`)
- **Step:** Launch 4 concurrent `runtime.Run` goroutines in one process with `PolicyBin` and `VaultBin` set (and `PolicySocket` / `VaultSocket` unset), where fake daemons log their `--socket` path and stay open for 100ms.
- **Expected:** All 4 runs use distinct socket paths, zero `ENOENT` or premature socket-unlink errors occur when the fastest worker finishes, and all temp socket directories are cleaned up on return.

### TC-188-04: Shared `audit.Sink` serializes concurrent orchestrator and worker events without premature `Seal`

- **Requirement:** REQ-188-03
- **Level:** L5 (`internal/cli/concurrent_isolation_188_test.go`, `internal/audit/blocksink_188_test.go`)
- **Step:** Run `assembleOrchestrate` with 3 concurrent sub-goals and `AGENT_BUILDER_AUDIT_RECORD` pointing to a logfile backed by a strict hash-chaining `audit-trail` shim that fails if two `emit` processes overlap or if an event arrives after sealing; also emit `ActionPolicyDecision` and `ActionTamper` events.
- **Expected:** All orchestrator and worker audit events are serialized through one shared lock (`0600` file mode), no worker `Supervisor.Run` seals the fleet sink mid-plan, `PolicyDecision`/`PolicyReason`/`Reason`/`TamperDetected` details are preserved in `BlockSink` args, and chain verification passes.

### TC-188-05: Concurrent workers update `AGENT_BUILDER_ROUTER_STATE_PATH` atomically without lost counts or torn reads

- **Requirement:** REQ-188-04
- **Level:** L5 (`internal/runtime/router_state_188_test.go`)
- **Step:** Run 8 concurrent `runtime.Run` goroutines sharing one `AGENT_BUILDER_ROUTER_STATE_PATH` against an entry with `Budget.Limit = 20`.
- **Expected:** Zero JSON parse/corruption errors under `-race`, and after all 8 workers return, loading `RouterStatePath` reports `Usage == 8` (never `< 8` from lost updates).

### TC-188-06: `runtime.Run` with injected `config.Executor` and `RouterStatePath` does not panic

- **Requirement:** REQ-188-04
- **Level:** L2 (`internal/runtime/router_state_188_test.go`)
- **Step:** Call `runtime.Run` with `Config{Executor: fakeExec, RouterStatePath: filepath.Join(t.TempDir(), "state.json"), ...}`.
- **Expected:** `Run` completes cleanly with `err == nil` and zero nil-pointer dereference.

### TC-188-07: Regression and fitness gate

- **Requirement:** REQ-188-05
- **Level:** L3
- **Step:** Run `go test -race -count=1 ./internal/audit/... ./internal/router/... ./internal/runtime/... ./internal/orchestrator/... ./internal/cli/... && make check`.
- **Expected:** All tests and fitness checks pass (`All checks passed.`).

## Verification plan

- **Highest level achievable:** L5 multi-goroutine integration tests under `-race` exercising real `assembleOrchestrate`, `runtime.Run`, git worktrees, fake policy/vault/audit binaries, and on-disk router state.
- **Command:** `go test -race -count=1 ./internal/audit/... ./internal/router/... ./internal/runtime/... ./internal/orchestrator/... ./internal/cli/... && make check`
