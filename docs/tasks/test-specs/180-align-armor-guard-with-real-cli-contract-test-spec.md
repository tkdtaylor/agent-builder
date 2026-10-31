# Test Spec 180: Align `internal/armor` guard adapter with the real `armor` CLI and daemon contract

**Linked task:** [`docs/tasks/backlog/180-align-armor-guard-with-real-cli-contract.md`](../backlog/180-align-armor-guard-with-real-cli-contract.md)
**Written:** 2026-10-31
**Status:** ready for implementation

## Requirements coverage

| Req ID | Description | Test cases |
|--------|-------------|------------|
| REQ-180-01 | `parseResponse` translates real `armor` CLI `"verdict"` responses (`pass`, `advisory`, `block`, `error`). | TC-180-01 |
| REQ-180-02 | `ProcessRunner.Run` handles exit code `100` on block without treating it as a crash. | TC-180-02 |
| REQ-180-03 | `ProcessRunner` invokes `armor check input|fetched|tool --json` when pointing at an `armor` binary. | TC-180-03 |
| REQ-180-04 | Existing `tests/armor` and `internal/cli` suites pass unchanged. | TC-180-04 |

## Test cases

### TC-180-01: Real `armor` JSON `"verdict"` translation

- **Requirement:** REQ-180-01
- **Level:** L2 (`tests/armor/guard_real_cli_180_test.go`)
- **Step:** Feed `Guard.DecideContent` responses containing:
  1. `{"verdict":"pass","signal_id":null,"exit_code":0,"message":"clean"}`
  2. `{"verdict":"advisory","signal_id":"topic.drift","exit_code":0,"message":"topic shift"}`
  3. `{"verdict":"block","signal_id":"regex.instruction_override","exit_code":100,"message":"ignore previous instructions"}`
  4. `{"verdict":"error","signal_id":null,"exit_code":2,"message":"daemon unreachable"}`
- **Expected:** (1) and (2) return `DecisionAllow` with `err == nil`; (3) returns `DecisionBlock` with `Reason` containing `"ignore previous instructions"` and `Findings[0].RuleID == "regex.instruction_override"`; (4) fails closed (`DecisionBlock`, non-nil error wrapping `ErrArmorProcessFailed`).

### TC-180-02: Subprocess exit code `100` on block verdict

- **Requirement:** REQ-180-02
- **Level:** L5 (`tests/armor/guard_real_cli_180_test.go`)
- **Step:** Create a temporary executable `armor` script that writes `{"verdict":"block","signal_id":"inj.01","exit_code":100,"message":"blocked payload"}` to stdout and exits `100`. Invoke `Guard.DecideContent` via `ProcessRunner`.
- **Expected:** `DecideContent` returns `Decision{Action: DecisionBlock, Reason: "blocked payload"}` and `err == nil` (classified as a policy block rather than a process crash).

### TC-180-03: Subcommand argv construction for `armor` binary (`input`, `fetched`, `tool`)

- **Requirement:** REQ-180-03
- **Level:** L5 (`tests/armor/guard_real_cli_180_test.go`)
- **Step:** Point `armor.NewGuard` at a temporary executable named `armor` that records `sys.argv` and `stdin`. Call:
  1. `DecideContent` with `SourceURI: ""` and `Content: "hello"`
  2. `DecideContent` with `SourceURI: "https://example.com/doc"` and `Content: "page body"`
  3. `DecideToolCall` with `ToolName: "bash"` and `Arguments: {"cmd":"ls"}`
- **Expected:**
  1. Argv is `["check", "input", "--json"]` and stdin is `"hello"`.
  2. Argv is `["check", "fetched", "--url", "https://example.com/doc", "--json"]` and stdin is `"page body"`.
  3. Argv is `["check", "tool", "--tool-name", "bash", "--json"]` and stdin is `{"cmd":"ls"}`.

### TC-180-04: Full regression

- **Requirement:** REQ-180-04
- **Level:** L3
- **Step:** Run `make check` and confirm `All checks passed.`
