# Test Spec 185: Harden `execsandbox` and `podman` runners for quoting, timeouts, and headless teardown

**Linked task:** [`docs/tasks/completed/185-harden-sandbox-runners.md`](../completed/185-harden-sandbox-runners.md)
**Written:** 2026-12-30
**Status:** ready for implementation

## Context

Both concrete `sandbox.Runner` implementations (`internal/sandbox/execsandbox` and `internal/sandbox/podman` with `containment/execution-box/run.sh`) contain command-construction, timeout, and headless execution defects that must be closed before live executors and gate steps run inside them (Task 187).

## Requirements coverage

| Req ID | Description | Test cases |
|--------|-------------|------------|
| REQ-185-01 | `execsandbox` unconditionally single-quotes command arguments, preserves `sh -c` positional arguments, enforces context timeouts on the block subprocess, and ceiling-rounds positive sub-unit resource limits. | TC-185-01, TC-185-02, TC-185-03 |
| REQ-185-02 | `podman.Runner` resolves relative launcher paths independent of target `worktree`, eliminates the `cmd.ProcessState` data race in `cmd.Cancel`, and signals the launcher process group with `SIGTERM` before `SIGKILL` so exit traps clean up pods and sidecars. | TC-185-04, TC-185-05 |
| REQ-185-03 | `containment/execution-box/run.sh` and `egress-sidecar.sh` run cleanly without a TTY, reject comma characters in bind-mount paths, and enforce total egress deny when `EgressAllowlist` is empty without crashing `nftables` or falling back to permissive defaults. | TC-185-06, TC-185-07 |
| REQ-185-04 | Full test suite (with `-race`) and fitness checks pass. | TC-185-08 |

## Test cases

### TC-185-01: `execsandbox` quotes all shell metacharacters without whitespace

- **Requirement:** REQ-185-01
- **Level:** L2 (`internal/sandbox/execsandbox/run_185_test.go`)
- **Step:** Invoke `execsandbox.Runner.Run` (capturing the generated `/payload.sh` via a stub `exec-sandbox` binary) with whitespace-free arguments containing `;`, `|`, `&`, `>`, `<`, `(`, `)`, `*`, `?`, `[`, `]`, `#`, `~`, `\r`, and `'`, such as `[]string{"echo", "safe;touch /work/pwn", "a|b", "c>/work/x", "it's"}`.
- **Expected:** Every argument in the generated payload script is single-quoted with internal `'` escaped as `'\''`; executing the rendered payload under `/bin/sh -c` prints the literal arguments and creates zero side-effect files.

### TC-185-02: `execsandbox` preserves `sh -c` positional arguments and ceiling-rounds sub-unit limits

- **Requirement:** REQ-185-01
- **Level:** L2 (`internal/sandbox/execsandbox/run_185_test.go`)
- **Step:** (a) Call `Runner.Run` with `Command: []string{"sh", "-c", "printf '%s:%s' \"$0\" \"$1\"", "arg0", "arg1;id"}`. (b) Call `Runner.Run` with `Limits: sandbox.Limits{MemoryBytes: 512 * 1024, WallClockTimeout: 500 * time.Millisecond}` and inspect the marshaled block JSON config.
- **Expected:** (a) Positional arguments `arg0` and quoted `arg1;id` are preserved rather than dropped. (b) Marshaled memory limit is `1` MiB (not `0`/unlimited) and timeout is `1` second (not `0`/unlimited).

### TC-185-03: `execsandbox` terminates a hung block binary on `WallClockTimeout`

- **Requirement:** REQ-185-01
- **Level:** L5 (`internal/sandbox/execsandbox/run_185_test.go`)
- **Step:** Point `execsandbox.New` at a fake block script that sleeps for 30s without writing stdout, and invoke `Run` with `WallClockTimeout: 100 * time.Millisecond`.
- **Expected:** `Run` returns a non-nil timeout error within 2s and reaps the hung subprocess (no leaked process).

### TC-185-04: `podman.Runner` resolves relative launcher path from external target worktree

- **Requirement:** REQ-185-02
- **Level:** L5 (`internal/sandbox/podman/run_185_test.go`)
- **Step:** Construct `podman.NewWithLauncher` with a relative script path from the repo working directory, set `req.Worktree` to an external `t.TempDir()` outside the repo, and call `Runner.Run`.
- **Expected:** The launcher executes with `cmd.Dir == req.Worktree` without failing with `ENOENT`, and returns exit code `0`.

### TC-185-05: `podman.Runner` wall-clock timeout is `-race`-clean and runs launcher `EXIT` trap

- **Requirement:** REQ-185-02
- **Level:** L5 (`internal/sandbox/podman/run_185_test.go`)
- **Step:** Run `go test -race -count=20 ./internal/sandbox/podman/... -run 'TestPodmanRunnerWallClockTimeout|TestTC185_05'` against a fake launcher that registers `trap 'echo cleaned > "$CleanupMarker"; exit 143' TERM EXIT` and spawns a background `sleep 30` child.
- **Expected:** Zero data races across 20 iterations, `CleanupMarker` contains `"cleaned"` (proving `SIGTERM` triggered the cleanup trap before any fallback `SIGKILL`), and the background `sleep` child in the process group is terminated.

### TC-185-06: `run.sh` headless non-TTY mode and comma-path rejection

- **Requirement:** REQ-185-03
- **Level:** L5 (`internal/sandbox/podman/run_185_test.go`)
- **Step:** (a) Invoke `containment/execution-box/run.sh` with a stub `podman` binary on `PATH` and `Stdin: nil` (non-TTY), capturing the arguments passed to `podman run`. (b) Invoke `run.sh` with a worktree path containing a comma (`tmp/work,bad`).
- **Expected:** (a) `podman run` argv does not contain `-t` or `-it` when stdin is not a TTY. (b) `run.sh` fails closed with a non-zero exit naming the invalid path before invoking `podman`.

### TC-185-07: Empty `EgressAllowlist` enforces total deny without default-file fallback or `nftables` syntax error

- **Requirement:** REQ-185-03
- **Level:** L5 (`internal/sandbox/podman/run_185_test.go`)
- **Step:** (a) Call `podman.Runner.Run` with `Limits.EgressAllowlist == nil` against a fake launcher recording `--egress-allowlist`. (b) Run `containment/execution-box/egress-sidecar.sh` dry-run/ruleset emission (or `run.sh --print-egress-plan`) with an empty allowlist file.
- **Expected:** (a) `podman.Runner` explicitly passes an empty allowlist (never falling back to `containment/execution-box/egress.allowlist`). (b) The emitted `nftables` ruleset (or `--network=none` offline path) contains no invalid empty `elements = {  }` block and defaults output policy to drop.

### TC-185-08: Regression and fitness gate

- **Requirement:** REQ-185-04
- **Level:** L3
- **Step:** Run `go test -race -count=1 ./internal/sandbox/... && make check`.
- **Expected:** All tests and fitness checks pass (`All checks passed.`).

## Verification plan

- **Highest level achievable:** L5 subprocess harness driving `execsandbox.Runner`, `podman.Runner`, and `containment/execution-box/run.sh` with `-race`.
- **Command:** `go test -race -count=1 ./internal/sandbox/... && make check`
