# Task 182: Wire-compatible `internal/envelope` timestamp and signing interoperability with `agent-mesh`

**Project:** agent-builder
**Created:** 2026-10-31
**Status:** completed

## Goal

Make `internal/envelope.Envelope` wire-compatible with `agent-mesh` (`github.com/tkdtaylor/agent-mesh`) so envelopes signed by `agent-mesh` (which serialize `"ts"` as a JSON integer Unix timestamp, e.g. `"ts":1752000000`) unmarshal and verify in `internal/envelope`, and `internal/envelope` can produce `agent-mesh`-verifiable integer-`ts` envelopes without breaking any existing `TS string` callers or F-007 leaf isolation.

## Context

`internal/envelope/envelope.go:112-118` states:
`The struct field order (From, To, Nonce, TS, Payload, Sig) ensures the marshalled bytes are deterministic and byte-identical to agent-mesh for the same field values, restoring wire interoperability.`

However, `agent-mesh/mesh.go:65` declares `TS int64`, which marshals as `"ts":1752000000` (unquoted JSON number), whereas `internal/envelope/envelope.go:59` declares `TS string`, which marshals as `"ts":"1752000000"` or `"ts":"2026-..."` (quoted JSON string) and fails `json.Unmarshal` when given an unquoted JSON number `"ts":1752000000`.

## Requirements

| Req ID | Description | Priority |
|--------|-------------|----------|
| REQ-182-01 | `json.Unmarshal` into `envelope.Envelope` accepts both a JSON string `"ts":"..."` and a JSON integer `"ts":1752000000` (populating `env.TS = "1752000000"` and recording that the wire representation of `ts` was a JSON number). | must have |
| REQ-182-02 | When an `Envelope` was unmarshaled from a JSON integer `"ts"` (or constructed via `WithNumericTS(env)` / `SignMeshCompatible(env, priv)`), `signingBytes(env)` and `json.Marshal(env)` serialize `"ts"` as an unquoted JSON integer so `Verify(env, pub)` succeeds on envelopes signed by `agent-mesh`, and `agent-mesh` `Deliver` / `ed25519.Verify` over `mesh.Envelope.SigningBytes()` succeeds on envelopes signed by `internal/envelope`. | must have |
| REQ-182-03 | Default `Envelope{..., TS: "2026-..."}` marshaling and `signingBytes` remain byte-for-byte unchanged (`"ts":"..."` string), so all existing `internal/envelope`, `internal/channel/worker`, `internal/channel/telegram`, and `examples/agent-cli` tests pass unmodified. | must have |
| REQ-182-04 | `VerifyMeshEnvelope(env Envelope, signPub ed25519.PublicKey, cache *ReplayCache)` verifies signature and replay-cache freshness (`16-byte` or `24-byte` hex nonces, Unix integer or RFC3339 `TS`) for sign-only `agent-mesh` envelopes. | must have |
| REQ-182-05 | `internal/envelope` remains a pure leaf importing only stdlib + `golang.org/x/crypto` (`make fitness-envelope-isolation` F-007 passes). | must have |

## Readiness gate

- [x] Test spec `docs/tasks/test-specs/182-envelope-agent-mesh-wire-interop-test-spec.md` exists
- [x] `agent-mesh/mesh.go` canonical signing format inspected

## Implementation outline

1. Run `scripts/start-task.sh 182 envelope-agent-mesh-wire-interop`.
2. In `internal/envelope/envelope.go`:
   - Add an unexported field `numericTS bool` on `Envelope` and implement custom `MarshalJSON` / `UnmarshalJSON` on `Envelope` (or handle `ts` in `signingBytes` and `MarshalJSON` / `UnmarshalJSON`):
     - On `UnmarshalJSON`, accept `"ts"` as either a JSON string or a JSON integer (`int64`). If it is a JSON integer, set `e.TS = strconv.FormatInt(n, 10)` and `e.numericTS = true`.
     - On `MarshalJSON`, if `e.numericTS` is true (and `e.TS` parses as `int64`), emit `"ts":<int64>` in the exact field order `{"from":...,"to":...,"nonce":...,"ts":123,"payload":...,"sig":...}`; otherwise emit `"ts":"..."`.
     - Provide `NewNumericTSEnvelope(from, to, nonce string, tsUnix int64, payload string) Envelope` (setting `TS: strconv.FormatInt(tsUnix, 10), numericTS: true`) so callers can construct `agent-mesh`-identical envelopes.
     - Add `VerifySignedOnly(env Envelope, signPub ed25519.PublicKey, cache *ReplayCache) error` that runs Step 1 (`Verify(env, signPub)`) and Step 2 (`cache.Check(env.Nonce, ts)`) for sign-only `agent-mesh` envelopes (accepting both 16-byte `agent-mesh` and 24-byte `internal/envelope` hex nonces).
3. Add tests in `internal/envelope/mesh_interop_182_test.go`.
4. Update `docs/spec/data-model.md` and `docs/spec/interfaces.md`.
5. Run `make check` (including `make fitness-envelope-isolation`).

## Acceptance criteria

- [x] [REQ-182-01] TC-182-01: `json.Unmarshal` of an `agent-mesh` JSON envelope (`"ts": 1752000000`) succeeds and sets `env.TS == "1752000000"`.
- [x] [REQ-182-02] TC-182-02: Bidirectional signature verification between `agent-mesh`'s exact canonical JSON (`{"from":...,"to":...,"nonce":...,"ts":<int64>,"payload":...,"sig":""}`) and `internal/envelope.Sign` / `Verify` succeeds.
- [x] [REQ-182-03] TC-182-03: Existing string-`TS` envelopes marshal and sign identically to pre-task behavior.
- [x] [REQ-182-04] TC-182-04: `VerifySignedOnly` verifies signature, timestamp window, and replay protection on a 16-byte-nonce `agent-mesh` envelope, rejecting tampered or replayed messages with `ErrBadSignature` / `ErrReplay`.
- [x] [REQ-182-05] TC-182-05: `make fitness-envelope-isolation` (F-007) and `make check` pass.

## Verification plan

- **Highest level achievable:** L2/L3 bidirectional wire-vector and replay verification + F-007 fitness check.
- **Command:** `go test -race -count=1 ./internal/envelope/... ./internal/channel/... ./examples/agent-cli/... && make check`
