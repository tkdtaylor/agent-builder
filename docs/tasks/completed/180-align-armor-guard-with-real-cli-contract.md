# Task 180: Align `internal/armor` guard adapter with the real `armor` CLI and daemon contract

**Project:** agent-builder
**Created:** 2026-10-31
**Status:** completed

## Goal

Update `internal/armor/guard.go` so `Guard` and `ProcessRunner` work against the real `armor` CLI (`armor check input|fetched|tool --json`, which outputs `{"verdict": "pass"|"advisory"|"block"|"error", "signal_id": ..., "message": ...}` and exits `100` on `block`), while maintaining full backward compatibility with legacy bare-stdin `{"decision": "allow"|"block"|"quarantine"}` test runners.

## Context

In `internal/armor/guard.go:63-95`:
- `ProcessRunner.Run` executes `r.Command` directly with no subcommand arguments, pipes `armor.Request` JSON (`{"candidate_id","kind","content",...}`) to stdin, and treats any non-zero exit code as an execution error before unmarshaling stdout.
- `parseResponse` (`guard.go:258-315`) only checks `resp.Decision` (`"allow"`, `"block"`, `"quarantine"`).
- In the real `armor` block (`/home/kevin/Code/Public/armor/src/armor/cli.py:131-280`), running `armor` with no subcommand exits `2`. The real CLI subcommands are:
  - `armor check input --json` (reads raw text from stdin)
  - `armor check fetched --url <source_uri> --json` (reads raw content from stdin)
  - `armor check tool --tool-name <tool_name> --json` (reads tool arguments JSON from stdin)
  And the real CLI JSON response has shape `{"verdict": "pass"|"advisory"|"block"|"error", "signal_id": "...", "exit_code": 0|100|2, "message": "..."}` where `"block"` exits with code `100`.

## Requirements

| Req ID | Description | Priority |
|--------|-------------|----------|
| REQ-180-01 | `parseResponse` in `internal/armor/guard.go` accepts both the legacy `{"decision": "allow"|"block"|"quarantine", "reason": ..., "findings": ...}` JSON shape and the real `armor` CLI `{"verdict": "pass"|"advisory"|"block"|"error", "signal_id": ..., "message": ...}` JSON shape (`"pass"` and `"advisory"` map to `DecisionAllow`, `"block"` maps to `DecisionBlock` with `signal_id`/`message` preserved in `Reason`/`Findings`, and `"error"` or unknown verdicts fail closed). | must have |
| REQ-180-02 | `ProcessRunner.Run` treats exit code `100` (the real `armor` CLI block exit code) as a valid completed check when stdout contains parseable JSON, rather than aborting with a subprocess error before `parseResponse`. | must have |
| REQ-180-03 | When `ProcessRunner.Command` has length 1 and its basename is `armor` (or `ProcessRunner.SubcommandMode` is enabled), `ProcessRunner` automatically builds the real `armor` subcommand argv and stdin payload (`check input --json` for inbound prompt/message content, `check fetched --json` for web content, `check tool --tool-name <name> --json` for tool calls), while keeping bare-stdin `armor.Request` JSON when `Command` is a custom wrapper/test script. | must have |
| REQ-180-04 | All existing `tests/armor/...` and `internal/cli/orchestrate_158_test.go` tests pass without regression, and `make check` passes. | must have |

## Readiness gate

- [x] Test spec `docs/tasks/test-specs/180-align-armor-guard-with-real-cli-contract-test-spec.md` exists
- [x] `armor` v0.12.0 CLI contract inspected in `/home/kevin/Code/Public/armor/src/armor/cli.py`

## Implementation outline

1. Run `scripts/start-task.sh 180 align-armor-guard-with-real-cli-contract`.
2. In `internal/armor/guard.go`:
   - Extend `Response` with `Verdict string`, `SignalID string`, `Message string`, and `ExitCode *int` fields.
   - In `parseResponse`, if `resp.Decision == ""` and `resp.Verdict != ""`, translate `"pass"` / `"advisory"` to `DecisionAllow`, `"block"` to `DecisionBlock` (using `resp.Message` or `resp.SignalID` as `Reason`, and synthesizing a `Finding` from `SignalID` + `Message` when `Findings` is empty), and `"error"` or any unrecognized value to a fail-closed error (`ErrArmorProcessFailed`).
   - In `ProcessRunner.Run`, if `cmd.Run()` returns an `*exec.ExitError` with `ExitCode() == 100` and `len(bytes.TrimSpace(stdout.Bytes())) > 0`, return `stdout.Bytes(), nil` so `parseResponse` processes the block verdict cleanly.
   - Add real-CLI subcommand dispatch in `ProcessRunner`: when `filepath.Base(r.Command[0]) == "armor"` and `len(r.Command) == 1` (or `r.UseRealCLISubcommands` is true), parse the outgoing `armor.Request` and invoke `armor check input --json` (or `check fetched --url <uri> --json` when `SourceURI != ""`, or `check tool --tool-name <tool_name> --json` when `Kind == CandidateToolCall`) with the raw content / arguments on stdin.
3. Add comprehensive unit and subprocess tests in `tests/armor/guard_real_cli_180_test.go`.
4. Update `docs/spec/interfaces.md` to document dual support for the real `armor` CLI contract and the JSON adapter shape.
5. Run `make check`.

## Acceptance criteria

- [x] [REQ-180-01] TC-180-01: `parseResponse` maps `verdict: "pass"` and `"advisory"` to `DecisionAllow`, `"block"` to `DecisionBlock` with `signal_id`/`message` attribution, and `"error"` or unknown verdicts to fail-closed error.
- [x] [REQ-180-02] TC-180-02: `ProcessRunner.Run` accepts exit code `100` with JSON stdout and returns `DecisionBlock` through `Guard.DecideContent`.
- [x] [REQ-180-03] TC-180-03: An executable named `armor` receives `check input --json`, `check fetched --url <uri> --json`, or `check tool --tool-name <name> --json` and raw content/arguments on stdin.
- [x] [REQ-180-04] TC-180-04: All existing armor and Telegram tests pass; `make check` is green.

## Verification plan

- **Highest level achievable:** L5 subprocess harness driving a real-contract `armor` executable through `Guard.DecideContent` and `Guard.DecideToolCall`.
- **Command:** `go test -race -count=1 ./internal/armor/... ./tests/armor/... ./internal/cli/... && make check`
