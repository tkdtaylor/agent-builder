# Task 185: Harden `execsandbox` and `podman` runners for quoting, timeouts, and headless teardown

**Project:** agent-builder
**Created:** 2026-12-30
**Status:** completed
**Model tier:** balanced

## Goal

Fix command-injection, timeout-hang, data-race, relative-launcher, headless-TTY, and egress-allowlist defects across `internal/sandbox/execsandbox`, `internal/sandbox/podman`, and `containment/execution-box/` so both `sandbox.Runner` backends safely execute real executor and gate commands (Task 187).

## Context

Auditing the containment backends uncovered six concrete defects:

1. `execsandbox.shellQuote` (`internal/sandbox/execsandbox/run.go:436-446`) leaves `;`, `|`, `&`, `>`, `<`, `(`, `)`, `*`, `?`, `[`, `]`, `#`, `~`, and `\r` unquoted whenever an argument has no whitespace, injecting into `/payload.sh`.
2. `execsandbox.renderCommand` (`run.go:424-426`) drops `rest[2:]` positional parameters after `-c <script>`, `defaultInvoker` (`run.go:99`) uses `exec.Command` with no context deadline, and `buildBlockConfig` (`run.go:289-295`) truncates sub-1MiB memory limits and sub-1s timeouts to `0` (unlimited).
3. `podman.Runner` (`internal/sandbox/podman/run.go:22, 110-111`) resolves relative `"containment/execution-box/run.sh"` against `cmd.Dir = worktree` (`ENOENT` on external target repos).
4. `podman.Runner` (`podman/run.go:121-130`) reads `cmd.ProcessState` inside `cmd.Cancel` (racing `cmd.Wait()` under `-race`) and sends `SIGKILL` to `run.sh`, preventing `trap cleanup_egress EXIT` (`run.sh:612`) from removing detached Podman pods and `sleep 3600` sidecars.
5. `containment/execution-box/run.sh:739` passes `-it` unconditionally (failing headless non-TTY runs) and interpolates `,`-bearing mount paths unsafely.
6. Empty `Limits.EgressAllowlist` omits `--egress-allowlist` in `podman/run.go:64` (falling back to `run.sh`'s permissive default allowlist), whereas an explicit empty file causes `egress-sidecar.sh` to emit invalid `nftables` `elements = {  }`.

## Requirements

| Req ID | Description | Priority |
|--------|-------------|----------|
| REQ-185-01 | `execsandbox` unconditionally single-quotes command arguments (`'` -> `'\''`), preserves `sh -c` positional arguments, enforces a context timeout on `exec-sandbox run`, and ceiling-rounds positive sub-1MiB memory and sub-1s timeout values to `1`. | must have |
| REQ-185-02 | `podman.Runner` resolves relative launcher paths independent of target `worktree`, removes the `cmd.ProcessState` race in `cmd.Cancel`, and signals the launcher process group with `SIGTERM` + grace window before `SIGKILL` so exit traps tear down pods and sidecars. | must have |
| REQ-185-03 | `containment/execution-box/run.sh` and `egress-sidecar.sh` omit `-t` when stdin is not a TTY, reject `,` in mount paths and `\n`/`\r` in allowlist entries, and enforce total egress deny when `EgressAllowlist` is empty without falling back to the repo default allowlist or crashing `nftables`. | must have |
| REQ-185-04 | All sandbox tests (`-race`) and `make check` pass. | must have |

## Readiness gate

- [x] Test spec `docs/tasks/test-specs/185-harden-sandbox-runners-test-spec.md` exists

## Implementation outline

1. Run `scripts/start-task.sh 185 harden-sandbox-runners`.
2. In `internal/sandbox/execsandbox/run.go`:
   - Rewrite `shellQuote` to wrap every non-empty string in single quotes (`'` -> `'\''`).
   - In `renderCommand`, preserve `rest[2:]` positional arguments when rendering `-c <script>`.
   - Bound `defaultInvoker` with `exec.CommandContext` derived from `req.Limits.WallClockTimeout` (plus small teardown slack) with process-group termination, and ceiling-round positive sub-1MiB `MemoryBytes` and sub-1s `WallClockTimeout` to `1`; ignore `#` comments and multi-port hosts cleanly in `parseEgressAllowlist` and `os.Stat` fallback `gate-tools` paths.
3. In `internal/sandbox/podman/run.go`:
   - Resolve relative `launcherPath` to an absolute path at construction (or relative to process working directory before setting `cmd.Dir = req.Worktree`).
   - Configure `SysProcAttr{Setpgid: true}`, send `SIGTERM` to `-cmd.Process.Pid` in `cmd.Cancel` without reading `cmd.ProcessState`, and set `cmd.WaitDelay` so Go escalates to `SIGKILL` only if the trap hangs.
   - Always write an explicit allowlist temp file (empty when `len(req.Limits.EgressAllowlist) == 0`, rejecting `\n`/`\r` in entries).
4. In `containment/execution-box/run.sh` and `egress-sidecar.sh`:
   - Pass `-t` to `podman run` only when `[ -t 0 ]`; reject `,` in `$worktree` and `$gate_tools` paths; handle empty allowlists without emitting `elements = {  }` in `nftables`.
5. Add tests in `internal/sandbox/execsandbox/run_185_test.go` and `internal/sandbox/podman/run_185_test.go`.
6. Update `docs/spec/behaviors.md` (`B-010`) and `docs/spec/interfaces.md` if flag/quoting contracts changed, then run `make check`.

## Acceptance criteria

- [x] [REQ-185-01] TC-185-01/02/03: `execsandbox` quotes all metacharacters, preserves `sh -c` positional args, ceiling-rounds positive sub-unit limits, and kills hung block subprocesses on timeout.
- [x] [REQ-185-02] TC-185-04/05: `podman.Runner` runs from external target worktrees and passes 20 `-race` timeout iterations while executing the launcher `EXIT` trap.
- [x] [REQ-185-03] TC-185-06/07: `run.sh` works headlessly without `-t`, rejects comma mount paths, and enforces total deny on empty `EgressAllowlist`.
- [x] [REQ-185-04] TC-185-08: `go test -race -count=1 ./internal/sandbox/... && make check` passes.

## Verification plan

- **Highest level achievable:** L5 subprocess harness against `execsandbox.Runner`, `podman.Runner`, and `containment/execution-box/run.sh` under `-race`.
- **Command:** `go test -race -count=1 ./internal/sandbox/... && make check`

## Spec/doc footprint (update in the feat commit)

- `docs/spec/behaviors.md` (`B-010` headless TTY and empty-allowlist behavior)

## Dependencies

- **Blocks on:** none
- **Blocks:** Task 187, Task 197
