# Task 190: Fix Telegram `ReplyAdapter` wiring, plaintext replies, token redaction, and `pair approve` namespace

**Project:** agent-builder
**Created:** 2026-12-30
**Status:** completed
**Model tier:** deep

## Goal

Wire Telegram outbound reporting ahead of `Orchestrator` construction, support keyless UTF-8-chunked plaintext replies in `allowlist`/`pairing`/`open` modes, cache outbound bot `message_id -> goalID` mappings per `(chatID, msgID)`, namespace sender pairing as `pair approve <userID>` / `pair deny <userID>`, redact `botToken` from all HTTP errors, make `getUpdates` context-cancellable, and route user text through `armor check input`.

## Context

1. `assembleOrchestrate` (`internal/cli/orchestrate.go:517-722`) passes `newLogReporter(config.Stdout)` into `newTransportDispatch`, `reporterStatusWriter`, and `orchestrator.New` before calling `inboundFromEnv`, so Telegram users never receive answers, clarifications, approval prompts, escalations, or plan results.
2. Plaintext modes (`allowlist`, `pairing`, `open`) still require all five Ed25519/X25519 hex key env vars and emit sealed JSON envelopes to one static `CHAT_ID`, and `ReplyAdapter` discards Telegram's `result.message_id`, causing replies (`"confirm"`, `"approve"`) to bot prompts to miss `goalIDCache` and spawn new goals.
3. In `ModePairing`, `authz.DecidePairing` (`internal/channel/telegram/authz/pairing.go:74-140`) intercepts every owner `approve`/`deny` message before `deriveMessage`, blocking task approvals and adding numeric task IDs (`approve 183`) to `approved_store.json`.
4. `*url.Error` leaks `https://api.telegram.org/bot<TOKEN>/...` to logs/stderr (every 30s on idle channels because `httpClient.Timeout == 30s == pollTimeout`), `getUpdates` ignores `a.ctx`, and `adapter.go:471` triggers `armor check fetched` instead of `armor check input`.

## Requirements

| Req ID | Description | Priority |
|--------|-------------|----------|
| REQ-190-01 | `assembleOrchestrate` initializes `inboundFromEnv` and its outbound `Reporter` before constructing `newTransportDispatch`, `reporterStatusWriter`, and `Orchestrator` so all outbound reports flow over Telegram. | must have |
| REQ-190-02 | Plaintext modes (`allowlist`, `pairing`, `open`) assemble without the five Ed25519/X25519 key env vars, reply in plaintext (chunked at 4096 runes) to the originating chat, and both plaintext and `envelope` reporters record outbound `result.message_id -> goalID` in a bounded `(chatID, msgID)` cache so replies to bot prompts derive the right `GoalID` (supporting bare `approve`/`deny` for plans and `approve <taskID>`/`deny <taskID>` for sub-goals). | must have |
| REQ-190-03 | `authz.DecidePairing` uses `pair approve <userID>` and `pair deny <userID>` (with `fsync` in `Store.Persist`), leaving `approve`/`deny` free for plan and sub-goal approvals in `deriveMessage`. | must have |
| REQ-190-04 | `botToken` is scrubbed from all logged and returned HTTP errors (including `examples/agent-cli`), `getUpdates` uses `http.NewRequestWithContext(a.ctx, ...)` with `httpClient.Timeout >= pollTimeout + 10s`, and direct user messages invoke `armor check input`. | must have |
| REQ-190-05 | All `-race` tests and fitness checks pass. | must have |

## Readiness gate

- [x] Test spec `docs/tasks/test-specs/190-telegram-replies-plaintext-and-pairing-test-spec.md` exists
- [x] Task 189 merged

## Implementation outline

1. Run `scripts/start-task.sh 190 telegram-replies-plaintext-and-pairing`.
2. In `internal/cli/orchestrate.go`:
   - Move `inboundFromEnv` ahead of step 8 (`reporter`, `newTransportDispatch`, `reporterStatusWriter`, `orchestrator.New`, `statusHandler`) so `inboundReporter` is the single shared `Reporter` when `AGENT_BUILDER_INBOUND=telegram` and `ov.reporter == nil`.
   - Require the five hex crypto keys only when `authMode == authz.ModeEnvelope`; in `allowlist`/`pairing`/`open`, construct a plaintext `Reporter` that posts UTF-8 `<= 4096`-rune chunks to the goal's originating `chat_id` (falling back to `AGENT_BUILDER_TELEGRAM_CHAT_ID` for fleet broadcasts).
3. In `internal/channel/telegram/`:
   - Key `goalIDCache` by `(chatID, msgID)` with bounded FIFO/LRU eviction, parse `result.message_id` from `/sendMessage` responses (extracting or threading active `goalID`), and insert outbound bot prompt message IDs into `goalIDCache`.
   - Update `deriveMessage` so a reply-to `"approve"` / `"deny"` emits `MsgApprove`/`MsgDeny` with `TaskID: ""` (plan-level) and `"approve <taskID>"` / `"deny <taskID>"` populates `TaskID`.
   - Update `authz/pairing.go` (`DecidePairing`, `parsePairingCommand`) and owner pairing notifications to `pair approve <numeric-id>` / `pair deny <numeric-id>`, and call `tmp.Sync()` before `os.Rename` in `authz.Store.Persist`.
   - Add a `sanitizeBotToken(err, token)` helper used across `adapter.go`, `reply.go`, `notifier.go`, and `examples/agent-cli/main.go` (plus an explicit `http.Client{Timeout: 15 * time.Second}` in `agent-cli`); switch `getUpdates` to `http.NewRequestWithContext(a.ctx, ...)` and set `httpClient.Timeout` to `45 * time.Second` (`30s` poll + `15s` headroom).
   - Allow `ingestion.ContentCandidate` / `armor.ProcessRunner` to distinguish direct user input (empty `SourceURI` or input source scheme) so Telegram text runs `armor check input --json`.
4. Add tests per Test Spec 190, update `docs/spec/{behaviors,configuration,interfaces}.md`, and run `make check`.

## Acceptance criteria

- [x] [REQ-190-01] TC-190-01: Live `assembleOrchestrate` sends clarifications, approval prompts, answers, and `PlanResult` summaries to Telegram `/sendMessage`.
- [x] [REQ-190-02] TC-190-02/03: Plaintext modes start without crypto keys, chunk >4096-char replies to the sender's `chat_id`, and cache outbound bot `message_id`s per `(chatID, msgID)`.
- [x] [REQ-190-03] TC-190-04: `ModePairing` uses `pair approve <userID>` and never adds numeric task approvals (`approve 183`) to `approved_store.json`.
- [x] [REQ-190-04] TC-190-05/06: `botToken` never leaks in logs/errors/stderr, `getUpdates` aborts promptly on `ctx` cancel, and user messages invoke `armor check input`.
- [x] [REQ-190-05] TC-190-07: `-race` suite and `make check` pass.

## Verification plan

- **Highest level achievable:** L5 end-to-end `assembleOrchestrate` + `runControlLoop` tests over `httptest` Telegram servers and fake `armor` shims.
- **Command:** `go test -race -count=1 ./internal/channel/telegram/... ./internal/armor/... ./internal/ingestion/... ./internal/cli/... ./examples/agent-cli/... && make check`

## Spec/doc footprint (update in the feat commit)

- `docs/spec/configuration.md` (`AGENT_BUILDER_TELEGRAM_*` key requirements scoped to `envelope` mode; `pair approve`/`pair deny` grammar)
- `docs/spec/behaviors.md` (Telegram authz, pairing, and outbound reply behaviors)
- `docs/spec/interfaces.md` (`telegram.Adapter`, `ReplyAdapter`, `PlaintextReporter`, `ingestion.ContentCandidate`)

## Dependencies

- **Blocks on:** Task 189
- **Blocks:** Task 197
