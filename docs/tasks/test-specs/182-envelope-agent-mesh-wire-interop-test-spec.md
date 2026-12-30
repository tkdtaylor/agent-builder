# Test Spec 182: Wire-compatible `internal/envelope` timestamp and signing interoperability with `agent-mesh`

**Linked task:** [`docs/tasks/completed/182-envelope-agent-mesh-wire-interop.md`](../completed/182-envelope-agent-mesh-wire-interop.md)
**Written:** 2026-10-31
**Status:** ready for implementation

## Requirements coverage

| Req ID | Description | Test cases |
|--------|-------------|------------|
| REQ-182-01 | `Envelope.UnmarshalJSON` accepts both string and integer `"ts"`. | TC-182-01 |
| REQ-182-02 | Bidirectional canonical signing and verification with `agent-mesh`'s integer-`ts` wire format. | TC-182-02 |
| REQ-182-03 | String-`TS` marshaling and signing remain byte-for-byte unchanged. | TC-182-03 |
| REQ-182-04 | `VerifySignedOnly` enforces signature + timestamp + replay checks on `agent-mesh` envelopes. | TC-182-04 |
| REQ-182-05 | F-007 isolation fitness and full regression pass. | TC-182-05 |

## Test cases

### TC-182-01: Unmarshal `agent-mesh` JSON envelope with integer `ts`

- **Requirement:** REQ-182-01
- **Level:** L2 (`internal/envelope/mesh_interop_182_test.go`)
- **Step:** Unmarshal `{"from":"spiffe://t/agent/a","to":"spiffe://t/agent/b","nonce":"00112233445566778899aabbccddeeff","ts":1752000000,"payload":"hello","sig":"deadbeef"}` into `envelope.Envelope`.
- **Expected:** Succeeds with `env.TS == "1752000000"`, and re-marshaling `env` emits `"ts":1752000000` (unquoted number).

### TC-182-02: Bidirectional signature verification with `agent-mesh` canonical bytes

- **Requirement:** REQ-182-02
- **Level:** L2 (`internal/envelope/mesh_interop_182_test.go`)
- **Step:**
  1. Construct `agent-mesh` canonical bytes `{"from":"a","to":"b","nonce":"00112233445566778899aabbccddeeff","ts":1752000000,"payload":"hi","sig":""}`, sign with `ed25519.Sign`, unmarshal the signed JSON into `envelope.Envelope`, and call `envelope.Verify(env, pub)`.
  2. Construct `env := envelope.NewNumericTSEnvelope("a", "b", "00112233445566778899aabbccddeeff", 1752000000, "hi")`, sign with `envelope.Sign(env, priv)`, and verify `ed25519.Verify(pub, meshCanonicalBytes, sigBytes)`.
- **Expected:** Both (1) and (2) verify cleanly (`err == nil` and `true`).

### TC-182-03: String-`TS` backward compatibility

- **Requirement:** REQ-182-03
- **Level:** L2 (`internal/envelope/mesh_interop_182_test.go`)
- **Step:** Construct `Envelope{From: "a", To: "b", Nonce: "...", TS: "2026-07-12T00:00:00Z", Payload: "p"}` and marshal to JSON.
- **Expected:** Emits `"ts":"2026-07-12T00:00:00Z"` as a quoted JSON string.

### TC-182-04: `VerifySignedOnly` enforces signature, freshness, and replay cache on 16-byte `agent-mesh` nonces

- **Requirement:** REQ-182-04
- **Level:** L2 (`internal/envelope/mesh_interop_182_test.go`)
- **Step:** Sign a `NewNumericTSEnvelope` with a 16-byte hex nonce (`32` hex chars) and current Unix timestamp. Call `VerifySignedOnly(env, pub, cache)` twice, and call it on a payload-tampered copy.
- **Expected:** First call returns `nil`; second call returns `ErrReplay`; tampered copy returns `ErrBadSignature`.

### TC-182-05: F-007 isolation fitness and full regression

- **Requirement:** REQ-182-05
- **Level:** L3
- **Step:** Run `make fitness-envelope-isolation` and `make check`.
- **Expected:** Both pass.
