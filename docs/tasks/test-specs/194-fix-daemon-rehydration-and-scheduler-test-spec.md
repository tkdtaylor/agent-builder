# Test Spec 194: Fix `daemon` rehydration, `Scheduler` timing and deadlocks, and CLI usage polish

**Linked task:** [`docs/tasks/completed/194-fix-daemon-rehydration-and-scheduler.md`](../completed/194-fix-daemon-rehydration-and-scheduler.md)
**Written:** 2026-12-30
**Status:** ready for implementation

## Context

`agent-builder daemon` (`internal/cli/daemon.go`), `Scheduler` (`internal/cli/schedule.go`), and the CLI help surface (`internal/cli/cli.go`, `ask.go`) have five operational bugs:

1. When `AGENT_BUILDER_SCHEDULE_PATH` is set and `daemonRunLoop` exits on primary source EOF/error (such as `/dev/null` stdin under default `AGENT_BUILDER_INBOUND=env`), `ctx` is never cancelled, so `defer func() { <-scheduler.Done() }()` deadlocks forever while holding the daemon lock.
2. Under default `env` inbound with `/dev/null` stdin, `mergedMessageSource` terminates `daemon` immediately before scheduled jobs can run; conversely, an open idle stdin pipe blocks `scanner.Scan()` on `SIGTERM` because `envMessageSource` ignores `ctx.Done()`.
3. `Scheduler` leaves `lastAtDay` empty at startup (immediately firing any daily `at: "HH:MM"` job whose target time already passed earlier today), skips ~50% of `"every": "1m"` ticks due to `time.NewTicker` wakeup jitter (`now.Sub(lastEvery) >= e.Every`), shifts `at` by 1 hour on DST days (`midnight.Add`), and generates 1-second `RFC3339` task IDs that collide on sub-second ticks.
4. `runDaemonWith` swallows `RehydrateInFlight` and `ResumeFromRecord` errors, blocks the control loop synchronously during rehydration, re-executes `StatusNeedsHuman` records without human intervention, and registers no `commandMailboxes` / `goalActor` for `StatusAwaitingApproval` records.
5. `agent-builder --help` omits `daemon`, `ask -h` exits `2` on stderr instead of `0` on stdout, and `orchestrate --help` still claims `AGENT_BUILDER_PLANNER=llm` is `ollama-native` only.

## Requirements coverage

| Req ID | Description | Test cases |
|--------|-------------|------------|
| REQ-194-01 | `runDaemonWith` cancels a derived loop context before `<-scheduler.Done()`, `mergedMessageSource` stays alive for `Scheduler` when `/dev/null` stdin hits EOF, and `envMessageSource` unblocks cleanly on `ctx.Done()` (`SIGTERM`). | TC-194-01, TC-194-02 |
| REQ-194-02 | `Scheduler` seeds `lastAtDay` for already-passed daily `at` targets on startup, uses DST-safe wall-clock `time.Date` construction, eliminates ticker-jitter missed firings on `every`, and includes a monotonic counter in scheduled task IDs. | TC-194-03, TC-194-04 |
| REQ-194-03 | `daemon` startup rehydration fails loud on corrupted `RunStore`, dispatches `StatusRunning` records asynchronously without blocking `status`/`cancel`, registers mailboxes/actors for `StatusAwaitingApproval` records without auto-dispatching them, and leaves `StatusNeedsHuman` records parked with an operator report. | TC-194-05 |
| REQ-194-04 | Top-level `agent-builder --help` lists `daemon`, `ask -h`/`--help` writes usage to `Stdout` and exits `0`, and `orchestrate --help` accurately lists live `LLMPlanner` brains. | TC-194-06 |
| REQ-194-05 | Full `-race` suite and `make check` pass. | TC-194-07 |

## Test cases

### TC-194-01: `runDaemonWith` with `/dev/null` stdin and `AGENT_BUILDER_SCHEDULE_PATH` stays alive for scheduled ticks and shuts down without deadlock

- **Requirement:** REQ-194-01
- **Level:** L5 (`internal/cli/daemon_schedule_194_test.go`)
- **Step:** (a) Run `runDaemonWith` with `Stdin: strings.NewReader("")` (`/dev/null` equivalent), `AGENT_BUILDER_INBOUND=env`, and `AGENT_BUILDER_SCHEDULE_PATH` set; fire a scheduled entry, then cancel `ctx`. (b) Force `primary.Next()` to return a hard I/O error while `Scheduler` is running.
- **Expected:** (a) EOF on `Stdin` does NOT terminate `daemon` while `Scheduler` is active; the scheduled goal executes, and cancelling `ctx` exits `0` within 2s and removes the lock file. (b) On hard source error, `runDaemonWith` cancels `loopCtx`, `<-scheduler.Done()` unblocks within 2s (no deadlock), and `runDaemonWith` returns `ExitGeneric`.

### TC-194-02: `daemon` with blocking open stdin pipe shuts down promptly on `ctx` cancel / `SIGTERM`

- **Requirement:** REQ-194-01
- **Level:** L5 (`internal/cli/daemon_schedule_194_test.go`)
- **Step:** Pass an open `io.Pipe()` reader (no writes, no EOF) as `config.Stdin` to `runDaemonWith` with no scheduler configured, wait `50ms`, and cancel `ctx`.
- **Expected:** `runDaemonWith` returns `ExitOK` within 1s without hanging on stdin `Scan()`.

### TC-194-03: `Scheduler` does not retroactively fire past-time `at` entries on startup and computes DST-safe wall-clock times

- **Requirement:** REQ-194-02
- **Level:** L2 (`internal/cli/schedule_194_test.go`)
- **Step:** (a) Construct `NewScheduler` at `16:00` with `at: "03:00"` and `at: "17:00"`; advance fake clock to `16:01` (`checkEntries`), `17:00` (`checkEntries`), and next day `03:00` (`checkEntries`). (b) Construct `NewScheduler` in `America/New_York` on a spring-forward DST transition date before `00:00` with `at: "09:00"` and advance to `08:30` and `09:00` local wall time.
- **Expected:** (a) At `16:01`, `03:00` does NOT fire (`0` dispatches); `17:00` fires at `17:00` (`1`), and `03:00` fires the next morning at `03:00` (`2`). (b) `at: "09:00"` fires at `09:00` local wall time (not `08:00` or `10:00`).

### TC-194-04: `Scheduler` handles microsecond ticker jitter and emits unique task IDs

- **Requirement:** REQ-194-02
- **Level:** L2 (`internal/cli/schedule_194_test.go`)
- **Step:** (a) Construct `NewScheduler` at `t0` with `every: 1m`; advance clock to `t0 + 1m`, then `t0 + 1m59s999ms` (or phase-anchored schedule ticks across 5 minutes) and verify no interval boundary is permanently skipped onto a 2-minute cadence; verify `ParseScheduleFile` rejects `every` below the minimum supported resolution (or drives dynamic timer deadlines accurately). (b) Fire the same entry twice within the same wall-clock second.
- **Expected:** (a) Exactly 5 firings occur over a 5-minute span for `every: 1m`. (b) The two task IDs are distinct (monotonic sequence included).

### TC-194-05: `daemon` rehydration distinguishes `StatusRunning`, `StatusAwaitingApproval`, and `StatusNeedsHuman` without blocking intake

- **Requirement:** REQ-194-03
- **Level:** L5 (`internal/cli/daemon_rehydrate_194_test.go`)
- **Step:** Pre-seed `runstore.FileStore` with three records: `goal-run` (`StatusRunning`, worker blocks on a channel), `goal-wait` (`StatusAwaitingApproval`, pending sub-goal `goal-wait-0`), and `goal-human` (`StatusNeedsHuman`). Start `runDaemonWith`, immediately send `"status"` and `"approve goal-wait goal-wait-0"` while `goal-run` is still blocked in its worker, then unblock `goal-run`. Also test a corrupted `journal.jsonl`.
- **Expected:** `"status"` answers immediately while `goal-run` is in flight; `goal-wait` does NOT auto-dispatch until `"approve goal-wait goal-wait-0"` arrives (which finds `goal-wait`'s mailbox and completes it); `goal-human` is NOT re-dispatched (0 worker calls) and is reported as needing human attention; corrupted `journal.jsonl` fails startup non-zero.

### TC-194-06: CLI `--help` lists `daemon`, `ask -h` exits `0` on `Stdout`, and `orchestrate -h` matches live brains

- **Requirement:** REQ-194-04
- **Level:** L2 (`internal/cli/cli_help_194_test.go`)
- **Step:** Call `cli.Main` with `["--help"]`, `["ask", "-h"]`, `["ask", "--help"]`, and `["orchestrate", "-h"]`.
- **Expected:** `--help` includes `agent-builder daemon` in synopsis and subcommands; `ask -h` and `ask --help` return `ExitOK` (`0`) writing usage to `Stdout` (empty `Stderr`); `orchestrate -h` names `ollama-native`, `claude-cli`, and `antigravity-cli` (no stale `"cloud harnesses fail closed"` claim).

### TC-194-07: Regression and fitness gate

- **Requirement:** REQ-194-05
- **Level:** L3
- **Step:** Run `go test -race -count=1 ./internal/cli/... ./internal/orchestrator/... && make check`.
- **Expected:** All tests and fitness checks pass (`All checks passed.`).

## Verification plan

- **Highest level achievable:** L5 `runDaemonWith` lifecycle, scheduler, and rehydration harnesses under `-race`.
- **Command:** `go test -race -count=1 ./internal/cli/... ./internal/orchestrator/... && make check`
