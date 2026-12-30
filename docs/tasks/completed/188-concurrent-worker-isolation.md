# Task 188: Isolate concurrent worker worktrees, policy/vault sockets, shared audit chain, and router quota state

**Project:** agent-builder
**Created:** 2026-12-30
**Status:** ready
**Model tier:** deep

## Goal

Eliminate shared-state races across concurrent goals and workers in `orchestrate`, `daemon`, and `runtime.Run` by provisioning a dedicated git worktree (or temp scratch dir) per dispatched sub-goal, per-plan policy daemons and per-invocation temp Unix sockets, a single non-sealing shared `audit.Sink`, and atomic synchronized router quota persistence.

## Context

Under concurrent execution (`MAX_GOALS=8`, `MAX_WORKERS=4`), five shared resources collide inside one OS process:

1. All coding workers mutate `baseConfig.Worktree` simultaneously, while `general-task` workers overwrite `<baseConfig.Worktree>/result.md`.
2. A single `*planScopedPolicy` (`internal/cli/orchestrate.go:1209-1246`) stops Goal A's policy daemon whenever Goal B calls `ConfigureForPlan(planB)`, and `Resume` / `ResumeWithFold` / `ResumeApproval` / `ResumeFromRecord` never call `ConfigureForPlan`.
3. `startVault` (`internal/runtime/run.go:1042`) and `decideGate` (`run.go:1144`) default to `os.Getpid()` socket filenames, unlinking each other's Unix sockets on teardown.
4. Every worker constructs its own `*audit.BlockSink` (`run.go:1272`) over `AGENT_BUILDER_AUDIT_RECORD`, racing `audit-trail emit` subprocesses across separate mutexes (`BlockSink` also drops `PolicyDecision`, `PolicyReason`, `Reason`, and `TamperDetected` details, and `auditSinkFromEnv` omits `0600` tightening).
5. `Router.SaveState` (`internal/router/router.go:334`) truncates in place with `os.WriteFile` while isolated per-worker `Router` instances overwrite each other's usage counts; `run.go:1016` panics on nil `rtr` when `config.Executor != nil`; and `Router.escalated` lacks mutex synchronization.

## Requirements

| Req ID | Description | Priority |
|--------|-------------|----------|
| REQ-188-01 | Orchestrated coding sub-goals run inside isolated `git worktree add --detach` checkouts removed on teardown (`git worktree remove --force`), and `general-task` sub-goals always run inside dedicated per-sub-goal `os.MkdirTemp` directories. | must have |
| REQ-188-02 | Concurrent plans use isolated per-plan policy daemons (never stopping an active sibling plan's daemon), resume paths re-establish plan policy scope before dispatch, and per-worker `startVault` / `decideGate` allocate unique `os.MkdirTemp` Unix sockets when socket env vars are unset. | must have |
| REQ-188-03 | `runtime.Config` accepts a shared `AuditSink` wrapped in a non-sealing worker view so concurrent workers and the orchestrator serialize onto one hash chain (`0600`), and `BlockSink` preserves policy/tamper event detail fields. | must have |
| REQ-188-04 | `Router.SaveState` writes atomically via temp-file + `fsync` + `os.Rename`, `Router.escalated` is mutex-guarded, `runtime.Run` guards `rtr != nil` and serializes quota-file read-modify-write across concurrent in-process workers. | must have |
| REQ-188-05 | All `-race` tests and fitness checks pass. | must have |

## Readiness gate

- [x] Test spec `docs/tasks/test-specs/188-concurrent-worker-isolation-test-spec.md` exists

## Implementation outline

1. Run `scripts/start-task.sh 188 concurrent-worker-isolation`.
2. Per-sub-goal workspace isolation (`internal/cli/orchestrate_seams.go`, `internal/runtime/run.go`):
   - For coding recipes dispatched by `orchestrate`/`daemon`, create a temp dir and run `git -C <baseWorktree> worktree add --detach <subWorktree> HEAD`, set `cfg.Worktree = subWorktree`, and `defer` `git -C <baseWorktree> worktree remove --force <subWorktree>` + `os.RemoveAll`.
   - For completer-mode (`general-task`) dispatches, allocate a dedicated `os.MkdirTemp` per sub-goal when dispatched from `orchestrate` so `baseConfig.Worktree` is never touched.
3. Policy and Vault socket isolation (`internal/cli/orchestrate.go`, `internal/orchestrator/`, `internal/runtime/run.go`):
   - Replace the single mutable daemon inside `planScopedPolicy` with a `GoalID`-keyed map of per-plan daemons (each in its own `os.MkdirTemp` socket dir, stopped when the plan completes/cancels and on `cleanup()`), and ensure `Resume`, `ResumeWithFold`, `ResumeApproval`, and `ResumeFromRecord` call `ConfigureForPlan`.
   - In `startVault` and `decideGate`, allocate `os.MkdirTemp("", "ab-vault-*")` / `os.MkdirTemp("", "ab-policy-*")` socket paths when `VaultSocket` / `PolicySocket` is empty and remove the temp dir on `Stop()`.
4. Shared `AuditSink` and `BlockSink` metadata (`internal/audit/blocksink.go`, `internal/runtime/run.go`, `internal/cli/orchestrate.go`, `internal/cli/orchestrate_seams.go`):
   - Add `AuditSink audit.Sink` to `runtime.Config` and pass a `nonSealingSink{inner: auditSink}` from `newTransportDispatch` so worker `Supervisor.Run` appends under the single shared `BlockSink` mutex without sealing it early; call `Seal()` in `assembleOrchestrate`'s `cleanup`.
   - Tighten `auditSinkFromEnv` permissions to `0600` and include `PolicyDecision`, `PolicyReason`, `Reason`, and `TamperDetected` in `BlockSink` event emission; also guard `RunRecordWriter.Close()` with `w.mu` and `0600` file creation.
5. Router concurrency (`internal/router/router.go`, `internal/runtime/run.go`):
   - Guard `Router.escalated` with a `sync.Mutex`, write `SaveState` via temp-file + `Sync()` + `os.Rename`, guard `if config.RouterStatePath != "" && rtr != nil`, and serialize in-process `RouterStatePath` load/delta/save updates under a package-level path-keyed mutex (or shared `Router` seam) so concurrent workers never drop `Usage` increments.
6. Add tests per Test Spec 188, update `docs/spec/{architecture,data-model,interfaces}.md`, and run `make check`.

## Acceptance criteria

- [ ] [REQ-188-01] TC-188-01: Concurrent coding and `general-task` workers execute in isolated directories with clean teardown.
- [ ] [REQ-188-02] TC-188-02/03: Concurrent plans never clobber sibling policy daemons, resume paths configure plan policy, and parallel workers use distinct Unix sockets.
- [ ] [REQ-188-03] TC-188-04: Orchestrator and workers share one serialized `0600` audit sink without early seal and preserve policy/tamper details.
- [ ] [REQ-188-04] TC-188-05/06: Concurrent workers accumulate exact router `Usage` atomically without torn reads or nil panics.
- [ ] [REQ-188-05] TC-188-07: `-race` suite and `make check` pass.

## Verification plan

- **Highest level achievable:** L5 multi-goroutine concurrency tests under `-race` with real git worktrees, fake policy/vault/audit binaries, and on-disk router state.
- **Command:** `go test -race -count=1 ./internal/audit/... ./internal/router/... ./internal/runtime/... ./internal/orchestrator/... ./internal/cli/... && make check`

## Spec/doc footprint (update in the feat commit)

- `docs/spec/architecture.md` (per-worker worktree and shared non-sealing audit sink)
- `docs/spec/interfaces.md` (`runtime.Config.AuditSink`)
- `docs/spec/data-model.md` (`Router.SaveState` atomicity and `RunRecord` `0600` permissions)

## Dependencies

- **Blocks on:** none
- **Blocks:** Task 192, Task 194, Task 195, Task 197
