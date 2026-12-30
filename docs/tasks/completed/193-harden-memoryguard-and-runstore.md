# Task 193: Harden `memoryguard` daemon lifecycle, cross-restart `DurableStore`, and `RunStore` deep-copy/compaction

**Project:** agent-builder
**Created:** 2026-12-30
**Status:** completed
**Model tier:** balanced

## Goal

Stop `memory-guard serve` daemon and temp-socket leaks on CLI exit, persist `memory-guard` daemon state across restarts so `DurableStore` / `MemoryGuardPlanStore` never triggers false read denials or tamper halts, fix `DurableStore` lock/delete ordering and `runstore.FileStore` shallow-copy data races, and enable automatic journal compaction.

## Context

1. `memoryguard.newRealRunner` (`internal/memoryguard/memoryguard.go:104-110, 151-232`) relies solely on `runtime.SetFinalizer` (never executed on `os.Exit`), leaking `Setpgid: true` `memory-guard serve` background daemons and `/tmp/mg-sock-*` directories on every run; checks liveness via `Signal(0)` (true on zombies); sets no Unix-socket read/write deadline; and `assembleOrchestrate` (`internal/cli/orchestrate.go:605, 664`) skips `cleanup()` on two early error returns.
2. `ensureDaemon` (`memoryguard.go:163`) launches `memory-guard serve` with no persistent data path, so after a restart `DurableStore` queries old `StoredID`s against an empty daemon, failing `Get` with `ErrReadGateDenied` and `Delete` with false `ErrTamperDetected`.
3. `DurableStore.Put` (`internal/memoryguard/durable_store.go:180-198`) runs `ValidateWrite` outside `s.mu.Lock()`, and `Delete` (`lines 236-257`) removes `StoredID` from memory and journal before `VerifyDelete` runs.
4. `runstore.FileStore.Load` and `ListInFlight` (`internal/runstore/filestore.go:185-209`) return shallow-copied `Record` structs sharing backing arrays with `fs.index` (racing `SweepApprovalTimeouts` at `internal/orchestrator/runstore.go:313-339`), and `Compact()` is never called in either `FileStore` or `DurableStore`.

## Requirements

| Req ID | Description | Priority |
|--------|-------------|----------|
| REQ-193-01 | `memoryguard.Client`, `DurableStore`, and `MemoryGuardPlanStore` expose `Close() error` wired into `assembleOrchestrate` `cleanup` (called on all normal and error returns), reap child processes via `cmd.Wait()` rather than `Signal(0)`, enforce Unix-socket deadlines, and pass a persistent store directory to `memory-guard serve` so `Get` and `Delete` work across restarts. | must have |
| REQ-193-02 | `DurableStore.Put` holds `s.mu` across `ValidateWrite` and journal append, `Get` enforces exact key scoping / redacted content checks, and `Delete` calls `VerifyDelete` before erasing `StoredID` from memory and journal on transport errors. | must have |
| REQ-193-03 | `runstore.FileStore` deep-copies `Record` slices (`Attempts`, `Pending`, `Plan`) on `Save`, `Load`, and `ListInFlight`, `SweepApprovalTimeouts` holds `o.runStoreMu`, and both `FileStore` and `DurableStore` auto-compact past a journal threshold with parent-directory `Sync()`. | must have |
| REQ-193-04 | Leaf isolation (`F-012`, `F-015`) and `-race` tests pass. | must have |

## Readiness gate

- [x] Test spec `docs/tasks/test-specs/193-harden-memoryguard-and-runstore-test-spec.md` exists

## Implementation outline

1. Run `scripts/start-task.sh 193 harden-memoryguard-and-runstore`.
2. In `internal/memoryguard/memoryguard.go` and `internal/memoryguard/durable_store.go`:
   - Add `Close() error` to `Client` and `DurableStore[P]`; track child process exit via a background `cmd.Wait()` goroutine + atomic flag (killing `-pgid` and removing `tempDir` in `Close()` and before respawn); add `conn.SetDeadline` (configurable, default `10s`) in `dialUnixSocket`.
   - Pass a persistent storage path (under `DurableStore`'s configured `dir`) to `memory-guard serve` (e.g. `--store` / `--data-dir` or working directory matching the real `memory-guard` binary contract; verify against the binary contract and Task 181 tests).
   - Hold `s.mu.Lock()` across `ValidateWrite` + `appendLine` in `DurableStore.Put`; run `VerifyDelete` before erasing `s.index[key]` on transport errors (while still handling genuine tamper fail-closed); trigger `Compact()` automatically past a configurable journal-ops threshold (default e.g. `256`) and `Sync()` parent dir after `os.Rename`.
3. In `internal/orchestrator/memoryguard.go` and `internal/cli/orchestrate.go`:
   - Expose `Close() error` on `MemoryGuardPlanStore`, register store closure inside `assembleOrchestrate`'s `cleanup`, and invoke `cleanup()` on ALL error returns in `assembleOrchestrate` (including lines 605 and 664).
4. In `internal/runstore/filestore.go` and `internal/orchestrator/runstore.go`:
   - Add `cloneRecord(rec Record) Record` deep-copying `Plan`, `Attempts`, and `Pending` on `Save`, `Load`, and `ListInFlight`; auto-compact past a journal-ops threshold with parent-dir `Sync()`; and guard `SweepApprovalTimeouts` RMW under `o.runStoreMu` (reporting outside the lock after persisting `Escalated = true`).
5. Add tests per Test Spec 193, update `docs/spec/{data-model,interfaces}.md`, and run `make check`.

## Acceptance criteria

- [x] [REQ-193-01] TC-193-01/02: `memory-guard` daemon exits cleanly on `cleanup()`, reaps exited children, bounds socket hangs, and preserves `PlanStore` `Get`/`TryDelete` across daemon restarts.
- [x] [REQ-193-02] TC-193-03: Concurrent `DurableStore.Put` stays consistent with `memory-guard` state and transient `VerifyDelete` errors do not destroy `StoredID`.
- [x] [REQ-193-03] TC-193-04/05: `FileStore` deep-copies `Record` slices (race-free under `SweepApprovalTimeouts`) and both stores auto-compact.
- [x] [REQ-193-04] TC-193-06: `F-012`, `F-015`, `-race` tests, and `make check` pass.

## Verification plan

- **Highest level achievable:** L5 cross-restart daemon + disk store verification under `-race`.
- **Command:** `go test -race -count=1 ./internal/memoryguard/... ./internal/runstore/... ./internal/orchestrator/... ./internal/cli/... && make check`

## Spec/doc footprint (update in the feat commit)

- `docs/spec/interfaces.md` (`Client.Close`, `DurableStore.Close`, `MemoryGuardPlanStore.Close`)
- `docs/spec/data-model.md` (automatic journal compaction and persistent `memory-guard` store lifecycle)

## Dependencies

- **Blocks on:** none
- **Blocks:** Task 194, Task 197
