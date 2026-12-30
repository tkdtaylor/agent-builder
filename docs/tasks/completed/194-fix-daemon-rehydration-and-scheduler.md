# Task 194: Fix `daemon` rehydration, `Scheduler` timing and deadlocks, and CLI usage polish

**Project:** agent-builder
**Created:** 2026-12-30
**Status:** completed
**Model tier:** balanced

## Goal

Eliminate `runDaemonWith` and `mergedMessageSource` shutdown deadlocks, support headless `/dev/null` stdin with `Scheduler` and `SIGTERM` shutdown on blocking stdin, fix `Scheduler` startup `at` misfires, ticker jitter, DST offsets, and task-ID collisions, make startup `RunStore` rehydration non-blocking and status-aware, and fix CLI `--help` / `ask -h` gaps.

## Context

1. `runDaemonWith` (`internal/cli/daemon.go:142-166`) blocks on `defer func() { <-scheduler.Done() }()` whenever `daemonRunLoop` exits on source EOF or error without `ctx` being cancelled.
2. Under default `AGENT_BUILDER_INBOUND=env`, `/dev/null` stdin immediately terminates `mergedMessageSource` before scheduled jobs can fire, while an open idle stdin blocks `scanner.Scan()` past `SIGTERM`.
3. `Scheduler` (`internal/cli/schedule.go:128-187`) fires past-time `at: "HH:MM"` jobs 1 minute after every startup/restart (`lastAtDay` starts empty), skips ~50% of `"every": "1m"` ticks due to `time.NewTicker` wakeup jitter, shifts `at` by 1 hour on DST transition days (`midnight.Add`), and formats 1-second `RFC3339` task IDs without a sequence counter.
4. `runDaemonWith` (`daemon.go:154-164`) ignores `RehydrateInFlight` and `ResumeFromRecord` errors, runs `ResumeFromRecord` synchronously before `daemonRunLoop` (blocking `status`/`cancel`), re-executes `StatusNeedsHuman` records without human intervention, and creates no mailboxes or actors for `StatusAwaitingApproval` records.
5. `printUsage` (`internal/cli/cli.go:245-267`) omits `daemon`, `runAsk` (`internal/cli/ask.go:22-27`) returns `ExitUsage` (`2`) on `-h`/`--help`, and `orchestrateUsage` (`internal/cli/orchestrate.go:1665`) still claims `AGENT_BUILDER_PLANNER=llm` is `ollama-native` only.

## Requirements

| Req ID | Description | Priority |
|--------|-------------|----------|
| REQ-194-01 | `runDaemonWith` derives a cancellable `loopCtx` cancelled before `<-scheduler.Done()`, `mergedMessageSource` remains open for `Scheduler` when stdin hits EOF, and `envMessageSource` unblocks promptly on `ctx.Done()` (`SIGTERM`). | must have |
| REQ-194-02 | `Scheduler` seeds `lastAtDay` for already-passed daily `at` targets at startup, uses DST-safe wall-clock `time.Date` construction, eliminates ticker-jitter missed `every` firings, and includes a monotonic counter in scheduled task IDs. | must have |
| REQ-194-03 | `daemon` startup rehydration fails fast on corrupted `RunStore`, resumes `StatusRunning` records asynchronously inside the control plane without blocking `status`/`cancel`, registers mailboxes and actors for `StatusAwaitingApproval` records (and `PlanStore` pending plans) without auto-dispatching them, and leaves `StatusNeedsHuman` records parked with an operator report. | must have |
| REQ-194-04 | `agent-builder --help` lists `daemon`, `ask -h`/`--help` writes usage to `Stdout` and exits `0`, and `orchestrate --help` accurately documents live `LLMPlanner` harnesses. | must have |
| REQ-194-05 | All `-race` tests and `make check` pass. | must have |

## Readiness gate

- [x] Test spec `docs/tasks/test-specs/194-fix-daemon-rehydration-and-scheduler-test-spec.md` exists
- [x] Task 188 merged
- [x] Task 189 merged
- [x] Task 193 merged

## Implementation outline

1. Run `scripts/start-task.sh 194 fix-daemon-rehydration-and-scheduler`.
2. In `internal/cli/daemon.go`, `internal/cli/schedule.go`, and `internal/cli/router.go`:
   - Derive `loopCtx, cancelLoop := context.WithCancel(ctx)` inside `runDaemonWith`, ensuring `cancelLoop()` runs before waiting on `<-scheduler.Done()`.
   - Make `envMessageSource` context-aware (reading stdin lines on a background reader channel selected against `<-ctx.Done()`).
   - In `mergedMessageSource.Next()`, when `primary` returns `ok == false, err == nil` (EOF) and `sched` is active, set `primCh = nil` and continue selecting on `<-m.ctx.Done()` and `<-m.sched` so scheduled daemons run headlessly under `/dev/null` stdin.
3. In `internal/cli/schedule.go`:
   - Seed `lastAtDay[i] = now.Format("2006-01-02")` in `NewScheduler` whenever `e.IsAt` and `!now.Before(targetForDay(now, e.At))`.
   - Compute `targetForDay` via `time.Date(now.Year(), now.Month(), now.Day(), hour, min, 0, 0, now.Location())` (DST-safe).
   - Advance `every` deadlines relative to the scheduled phase (`nextEvery[i]`) and drive `Run` via a timer sleeping until the earliest upcoming entry deadline (or reject sub-minute `every` if fixed-tick, without jitter skip), and include an atomic sequence number in `sched-<i >-<seq>-<ts>`.
4. In `internal/cli/daemon.go` and `internal/cli/orchestrate.go`:
   - Surface `RehydrateInFlight` errors as `ExitGeneric` before entering the loop.
   - Pass rehydrated records into `runControlLoop` startup so each `StatusRunning` record gets a `commandMailboxes` entry, `StatusRegistry` projection, cancel handle, and asynchronous actor calling `ResumeFromRecord`; each `StatusAwaitingApproval` record (and durable `PlanStore` plan) gets a mailbox and lingering approval actor without auto-dispatch; and each `StatusNeedsHuman` record projects `StateFailed`/needs-human and emits one operator report without re-executing.
5. In `internal/cli/cli.go`, `internal/cli/ask.go`, and `internal/cli/orchestrate.go`:
   - Add `agent-builder daemon` to `printUsage`; handle `errors.Is(err, flag.ErrHelp)` in `runAsk` (`ExitOK` to `config.Stdout`); update `orchestrateUsage` `AGENT_BUILDER_PLANNER` help text.
6. Add tests per Test Spec 194, update `docs/spec/{behaviors,configuration,interfaces}.md`, and run `make check`.

## Acceptance criteria

- [x] [REQ-194-01] TC-194-01/02: Scheduled `daemon` survives `/dev/null` stdin EOF, never deadlocks `<-scheduler.Done()` on source error, and shuts down promptly on `SIGTERM` with an idle open stdin pipe.
- [x] [REQ-194-02] TC-194-03/04: `Scheduler` skips past-time `at` jobs on startup, honors DST wall-clock hours, fires `every: 1m` 5 times over 5 minutes without jitter skips, and generates unique task IDs.
- [x] [REQ-194-03] TC-194-05: Rehydration fails on corrupt journal, runs `StatusRunning` asynchronously, awaits inbound `approve` on `StatusAwaitingApproval`, and leaves `StatusNeedsHuman` parked.
- [x] [REQ-194-04] TC-194-06: `--help`, `ask -h`, and `orchestrate -h` match actual subcommands and live brains.
- [x] [REQ-194-05] TC-194-07: `-race` suite and `make check` pass.

## Verification plan

- **Highest level achievable:** L5 `runDaemonWith` lifecycle, scheduler, and rehydration harnesses under `-race`.
- **Command:** `go test -race -count=1 ./internal/cli/... ./internal/orchestrator/... && make check`

## Spec/doc footprint (update in the feat commit)

- `docs/spec/interfaces.md` (`daemon` and `ask` CLI synopsis and `-h` exit code)
- `docs/spec/configuration.md` (`AGENT_BUILDER_SCHEDULE_PATH` startup `at` behavior)
- `docs/spec/behaviors.md` (`daemon` rehydration behavior by `RunStore` status)

## Dependencies

- **Blocks on:** Task 188, Task 189, Task 193
- **Blocks:** Task 197
