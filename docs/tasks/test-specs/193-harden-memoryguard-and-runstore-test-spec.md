# Test Spec 193: Harden `memoryguard` daemon lifecycle, cross-restart `DurableStore`, and `RunStore` deep-copy/compaction

**Linked task:** [`docs/tasks/completed/193-harden-memoryguard-and-runstore.md`](../completed/193-harden-memoryguard-and-runstore.md)
**Written:** 2026-12-30
**Status:** ready for implementation

## Context

`internal/memoryguard` and `internal/runstore` exhibit four storage and subprocess lifecycle defects:

1. `memoryguard.newRealRunner` relies exclusively on `runtime.SetFinalizer` (never run on `os.Exit`), leaking `memory-guard serve` background daemons and `/tmp/mg-sock-*` directories on every `orchestrate`/`daemon` invocation, uses `Signal(0)` (true on zombies), sets no Unix-socket read/write deadline, and `assembleOrchestrate` omits `cleanup()` on two early-return errors.
2. `ensureDaemon` starts `memory-guard serve` with no persistent data path, so after a process restart `DurableStore` queries old `StoredID`s against a fresh empty daemon, failing `Get` with `ErrReadGateDenied` and `Delete` with false `ErrTamperDetected`.
3. `DurableStore.Put` runs `ValidateWrite` outside `s.mu.Lock()`, `Get` discards `content_redacted`, and `Delete` erases `StoredID` from memory and journal before `VerifyDelete` runs.
4. `runstore.FileStore.Load` and `ListInFlight` return shallow-copied `Record` slices sharing backing arrays with `fs.index` (racing with `SweepApprovalTimeouts`), and `Compact()` is never invoked in either `FileStore` or `DurableStore`.

## Requirements coverage

| Req ID | Description | Test cases |
|--------|-------------|------------|
| REQ-193-01 | `memoryguard.Client`, `DurableStore`, and `MemoryGuardPlanStore` expose `Close() error` wired into `assembleOrchestrate` `cleanup` (called on every exit and assembly-error path), reap crashed daemons via `cmd.Wait()` rather than `Signal(0)`, enforce Unix-socket I/O deadlines, and persist daemon storage under `AGENT_BUILDER_PLAN_STORE_DIR` so `Get` and `Delete` succeed across daemon restarts. | TC-193-01, TC-193-02 |
| REQ-193-02 | `DurableStore.Put` serializes `ValidateWrite` + journal write under lock, `Get` honors redacted content / exact key scoping, and `Delete` calls `VerifyDelete` before committing tombstones or dropping `StoredID` on transient transport errors. | TC-193-03 |
| REQ-193-03 | `runstore.FileStore` deep-copies `Record` slices on `Save`, `Load`, and `ListInFlight`, `SweepApprovalTimeouts` synchronizes under `o.runStoreMu`, and both `FileStore` and `DurableStore` auto-compact past a journal entry threshold with parent-directory `Sync()`. | TC-193-04, TC-193-05 |
| REQ-193-04 | Leaf isolation fitness checks (`F-012`, `F-015`) and `-race` tests pass. | TC-193-06 |

## Test cases

### TC-193-01: `memory-guard` daemon is cleanly terminated on `Close()` / `assembleOrchestrate` cleanup, reaps crashed children, and bounds socket hangs

- **Requirement:** REQ-193-01
- **Level:** L5 (`internal/memoryguard/lifecycle_193_test.go`, `internal/cli/cleanup_193_test.go`)
- **Step:** (a) Start `MemoryGuardPlanStore` against a fake `memory-guard` daemon script that writes its PID and socket dir, call `Put`, then call `cleanup()` from `assembleOrchestrate` (both normal return and simulated `parseGoalMaxAttempts` / `runstore` assembly error). (b) Have the fake daemon exit unexpectedly after the first request, then issue a second request. (c) Have a wedged Unix socket server accept connections without writing a newline, and call `ValidateRead` with a 150ms socket timeout.
- **Expected:** (a) Daemon process is dead and `/tmp/mg-sock-*` is removed immediately upon `cleanup()` without waiting for GC finalizers. (b) Exited child is reaped (not treated as alive via zombie `Signal(0)`) and respawned cleanly. (c) `ValidateRead` fails closed within 1s instead of hanging forever.

### TC-193-02: `MemoryGuardPlanStore` survives full process + daemon restart without false `ErrReadGateDenied` or `ErrTamperDetected`

- **Requirement:** REQ-193-01
- **Level:** L5 (`internal/orchestrator/memoryguard_restart_193_test.go`)
- **Step:** Construct `store1` on `planStoreDir` backed by a persistent-dir fake (or real, when present) `memory-guard` daemon, `TryPut(plan)`, and `Close()` `store1` (killing daemon 1). Construct `store2` on the same `planStoreDir` (spawning daemon 2), call `Get(plan.GoalID)`, and then `TryDelete(plan.GoalID)`.
- **Expected:** `store2.Get` returns `(plan, true)` and `store2.TryDelete` returns `nil` (zero false `ErrReadGateDenied` or `ErrTamperDetected`).

### TC-193-03: `DurableStore` concurrent `Put` ordering and non-destructive `Delete` on transient socket error

- **Requirement:** REQ-193-02
- **Level:** L2 (`internal/memoryguard/durable_store_193_test.go`)
- **Step:** (a) Run 20 concurrent `Put("same-key", val_i)` goroutines under `-race` and compare the final `DurableStore` value and `StoredID` with the last write recorded by the mock `memory-guard` server. (b) Inject a transient socket dial error on `VerifyDelete`, then restore the server and retry `Delete`.
- **Expected:** (a) `DurableStore` index, journal tail, and `memory-guard` server hold the exact same winning `(StoredID, value)`. (b) The failed `Delete` leaves `StoredID` intact so the retry succeeds and confirms deletion.

### TC-193-04: `runstore.FileStore` deep-copy isolation under concurrent `SweepApprovalTimeouts` and worker saves

- **Requirement:** REQ-193-03
- **Level:** L2 (`internal/runstore/deepcopy_193_test.go`, `internal/orchestrator/runstore_race_193_test.go`)
- **Step:** (a) Load `rec` from `FileStore`, mutate `rec.Attempts[0]`, `rec.Pending[0]`, and `rec.Plan[0]` in caller memory without calling `Save`, and call `Load` again. (b) Concurrently run `SweepApprovalTimeouts` in one goroutine and `recordAttempt` / `Save` updates in 4 worker goroutines under `-race`.
- **Expected:** (a) Second `Load` returns the original unmutated bytes and structs. (b) Zero data races and zero clobbered `AttemptState` updates.

### TC-193-05: Automatic journal compaction bounds `journal.jsonl` size in `FileStore` and `DurableStore`

- **Requirement:** REQ-193-03
- **Level:** L2 (`internal/runstore/compact_193_test.go`, `internal/memoryguard/compact_193_test.go`)
- **Step:** Configure a low compaction threshold (e.g. 16 operations), perform 40 updates across 3 keys in `FileStore` and `DurableStore`, then reopen fresh store instances from disk.
- **Expected:** `snapshot.json` exists, `journal.jsonl` has `< 40` lines (compacted), and reopening recovers the exact latest state of all 3 keys.

### TC-193-06: Leaf fitness and regression gate

- **Requirement:** REQ-193-04
- **Level:** L3
- **Step:** Run `make fitness-memoryguard-isolation && make fitness-runstore-isolation && go test -race -count=1 ./internal/memoryguard/... ./internal/runstore/... ./internal/orchestrator/... ./internal/cli/... && make check`.
- **Expected:** Both leaf checks and `make check` pass (`All checks passed.`).

## Verification plan

- **Highest level achievable:** L5 cross-restart daemon + disk store harness under `-race`.
- **Command:** `go test -race -count=1 ./internal/memoryguard/... ./internal/runstore/... ./internal/orchestrator/... ./internal/cli/... && make check`
