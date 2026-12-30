# Test Spec 190: Fix Telegram `ReplyAdapter` wiring, plaintext replies, token redaction, and `pair approve` namespace

**Linked task:** [`docs/tasks/completed/190-telegram-replies-plaintext-and-pairing.md`](../completed/190-telegram-replies-plaintext-and-pairing.md)
**Written:** 2026-12-30
**Status:** ready for implementation

## Context

Under `AGENT_BUILDER_INBOUND=telegram`, `assembleOrchestrate` constructs `Orchestrator`, `reporterStatusWriter`, and `newTransportDispatch` with local `Stdout` before calling `inboundFromEnv`, so answers, clarifications, approval prompts, and plan results never reach Telegram. In addition:

- Plaintext auth modes (`allowlist`, `pairing`, `open`) still require all five Ed25519/X25519 hex key env vars and emit sealed JSON ciphertext to one static `CHAT_ID`, while `ReplyAdapter` discards outbound `result.message_id`s so replying `"confirm"` or `"approve"` to a bot prompt creates a spurious `MsgNewGoal`.
- In `ModePairing`, `authz.DecidePairing` intercepts every owner message starting with `approve` or `deny`, blocking task approvals and adding numeric task IDs (`approve 183`) to `approved_store.json`.
- HTTP errors wrap `*url.Error` containing `https://api.telegram.org/bot<TOKEN>/...` (triggered every 30s because `httpClient.Timeout == pollTimeout == 30s`), `getUpdates` ignores `a.ctx`, and `adapter.go` triggers `armor check fetched` instead of `armor check input`.

## Requirements coverage

| Req ID | Description | Test cases |
|--------|-------------|------------|
| REQ-190-01 | `assembleOrchestrate` constructs the inbound channel and outbound `Reporter` before `Orchestrator`, `reporterStatusWriter`, and `newTransportDispatch`, delivering all outbound messages over Telegram. | TC-190-01 |
| REQ-190-02 | Plaintext modes (`allowlist`, `pairing`, `open`) require no Ed25519/X25519 key env vars, reply in plaintext (chunked at 4096 UTF-8 chars) to the originating chat, and both plaintext and `envelope` outbound reporters record bot `result.message_id -> goalID` in a bounded `(chatID, msgID)` cache so replies to bot prompts resolve the goal ID. | TC-190-02, TC-190-03 |
| REQ-190-03 | Pairing onboarding uses `pair approve <userID>` / `pair deny <userID>` in `authz.DecidePairing`, allowing owner `approve` / `deny` (plan-level) and `approve <taskID>` / `deny <taskID>` (sub-goal-level) replies to route through `deriveMessage` without mutating `approved_store.json`. | TC-190-04 |
| REQ-190-04 | `botToken` is redacted from all logged/returned HTTP errors (including `examples/agent-cli`), `getUpdates` uses `http.NewRequestWithContext(a.ctx, ...)` with `httpClient.Timeout >= pollTimeout + 10s`, and inbound Telegram text runs `armor check input`. | TC-190-05, TC-190-06 |
| REQ-190-05 | Full `-race` suite and fitness checks pass. | TC-190-07 |

## Test cases

### TC-190-01: Live `assembleOrchestrate` sends clarifications, answers, approval prompts, and plan summaries over Telegram

- **Requirement:** REQ-190-01
- **Level:** L5 (`internal/cli/telegram_wiring_190_test.go`)
- **Step:** Start a local `httptest.Server` stubbing Telegram `getUpdates` and `sendMessage`, configure `AGENT_BUILDER_INBOUND=telegram` (sub-case A: `envelope` mode; sub-case B: `allowlist` mode), and run `assembleOrchestrate` + `runControlLoop` through a goal intake -> clarification -> confirm -> plan approval -> completion cycle while capturing `config.Stdout`.
- **Expected:** Every orchestrator output (clarifying prompt, plan approval solicitation, and final `PlanResult` report) arrives at the stub Telegram server's `/sendMessage` endpoint, and zero plan/clarification lines leak solely to `config.Stdout`. Mutation check: moving `inboundFromEnv` back after `orchestrator.New` leaves `/sendMessage` with 0 orchestrator reports and fails the test.

### TC-190-02: Plaintext auth modes assemble without crypto keys, reply to sender `chat_id`, and chunk messages >4096 chars

- **Requirement:** REQ-190-02
- **Level:** L5 (`internal/cli/telegram_wiring_190_test.go`, `internal/channel/telegram/plaintext_reply_190_test.go`)
- **Step:** Assemble `orchestrate` with `AGENT_BUILDER_INBOUND=telegram`, `AGENT_BUILDER_TELEGRAM_AUTH_MODE=allowlist`, `AGENT_BUILDER_TELEGRAM_ARMOR_BIN` pointing to a passing armor shim, and ALL FIVE `AGENT_BUILDER_TELEGRAM_{SIGNING_KEY,X25519_PUB,ORCH_PRIV,ORCH_ED_PRIV,OP_X25519_PUB}` env vars unset; send a plaintext goal from `chat_id: 998877` whose answer is 6000 characters long.
- **Expected:** Assembly succeeds (`err == nil`), `/sendMessage` receives 2 plaintext chunks (`<= 4096` runes each, valid UTF-8 boundaries, no sealed JSON envelope) addressed to `chat_id: "998877"`. Under `envelope` mode, omitting any of the 5 crypto keys still fails fast at assembly.

### TC-190-03: Replying `"confirm"`, `"approve"`, or `"approve <taskID>"` to the bot's own prompt resolves `goalID`

- **Requirement:** REQ-190-02
- **Level:** L5 (`internal/channel/telegram/reply_cache_190_test.go`)
- **Step:** Have the stub `/sendMessage` return `{"ok":true,"result":{"message_id":501}}` when reporting a clarification prompt for `goal-1` in `chat_id: 42`, then deliver an inbound `getUpdates` message in `chat_id: 42` with `reply_to_message.message_id = 501` and text `"confirm"` (then message `502` -> `"approve"`, then message `503` -> `"approve goal-1-0"`). Also deliver a colliding `reply_to_message.message_id = 501` from a different `chat_id: 99`.
- **Expected:** In `chat_id: 42`, `"confirm"` derives `MsgConfirm{GoalID: "goal-1"}`, `"approve"` derives `MsgApprove{GoalID: "goal-1", TaskID: ""}`, and `"approve goal-1-0"` derives `MsgApprove{GoalID: "goal-1", TaskID: "goal-1-0"}` (never `MsgNewGoal`). In `chat_id: 99`, `message_id: 501` does not match `chat_id: 42`'s entry. Cache size stays bounded by its configured max capacity.

### TC-190-04: `ModePairing` uses `pair approve <userID>` and never adds numeric task approvals to `approved_store.json`

- **Requirement:** REQ-190-03
- **Level:** L5 (`internal/channel/telegram/pairing_190_test.go`)
- **Step:** Configure `Adapter` in `ModePairing` with `OwnerID: 1000` and an empty `authz.Store` (plus owner `1000` seeded): (a) stranger `2222` sends `"hello"` (verify owner notification instructs `"pair approve 2222"` / `"pair deny 2222"`); (b) owner `1000` replies `"approve 183"` to a cached goal prompt; (c) owner `1000` sends `"pair approve 2222"`.
- **Expected:** (b) `"approve 183"` routes through `deriveMessage` as `MsgApprove{TaskID: "183"}` and `store.Contains("183")` is `false`! (c) `"pair approve 2222"` adds `2222` to `approved_store.json` and persists it (`0600` with `fsync`).

### TC-190-05: Secret `botToken` is never exposed in logs, returned errors, or `agent-cli` stderr, and `getUpdates` honors `ctx`

- **Requirement:** REQ-190-04
- **Level:** L2 (`internal/channel/telegram/redact_190_test.go`, `examples/agent-cli/main_190_test.go`)
- **Step:** (a) Configure `Adapter`, `ReplyAdapter`, `PlaintextNotifier`, and `agent-cli send` with `botToken = "999999:SUPER_SECRET_BOT_TOKEN"` and an unreachable `BaseURL` (`http://127.0.0.1:1`), trigger poll and send failures, and capture all log buffers, returned errors, and stderr. (b) Block `/getUpdates` on an open `httptest.Server` handler, cancel `ctx` after `50ms`, and measure `Adapter.Next()` return latency; also check `httpClient.Timeout` vs long-poll `timeout`.
- **Expected:** (a) `"SUPER_SECRET_BOT_TOKEN"` appears 0 times across all logs, errors, and stderr (replaced by `[REDACTED]`). (b) `Adapter.Next()` returns `(Message{}, false, nil)` within `500ms` of `ctx` cancellation, and `httpClient.Timeout >= 40s` for a `30s` long-poll.

### TC-190-06: Inbound Telegram user text invokes `armor check input`

- **Requirement:** REQ-190-04
- **Level:** L5 (`internal/channel/telegram/armor_190_test.go`)
- **Step:** Wire `armor.NewGuard(armor.Config{Command: []string{fakeArmorPath}})` into `telegram.Adapter` where `fakeArmorPath` records `os.Args[1:]` and stdin, then deliver an inbound message.
- **Expected:** `fakeArmorPath` is invoked with `["check", "input", "--json"]` (not `"check", "fetched"`), with the message text on stdin.

### TC-190-07: Regression and fitness gate

- **Requirement:** REQ-190-05
- **Level:** L3
- **Step:** Run `go test -race -count=1 ./internal/channel/telegram/... ./internal/armor/... ./internal/ingestion/... ./internal/cli/... ./examples/agent-cli/... && make check`.
- **Expected:** All tests and fitness checks pass (`All checks passed.`).

## Verification plan

- **Highest level achievable:** L5 end-to-end `assembleOrchestrate` + `runControlLoop` over stubbed Telegram HTTP servers and fake `armor` binaries.
- **Command:** `go test -race -count=1 ./internal/channel/telegram/... ./internal/armor/... ./internal/ingestion/... ./internal/cli/... ./examples/agent-cli/... && make check`
