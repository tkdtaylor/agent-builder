# Test Spec 196: Harden `Envelope` JCS/replay bounds, `agent-cli` role checks, and `TaskSource` status parsing

**Linked task:** [`docs/tasks/completed/196-harden-envelope-and-tasksource.md`](../completed/196-harden-envelope-and-tasksource.md)
**Written:** 2026-12-30
**Status:** ready for implementation

## Context

`internal/envelope`, `examples/agent-cli`, and `internal/tasksource` have concrete correctness and interop bugs:

1. `envelope.ReplayCache` has no size cap and scans the entire map on every `Check` (`O(N^2)` under burst load); `WithNumericTS` / `SignMeshCompatible` silently fall back to quoted string `"ts"` if `env.TS` was created via `NowRFC3339()`; `signingBytes` uses default `json.Marshal` HTML escaping (`<`, `>`, `&` -> `\u003c`), breaking non-Go RFC 8785 JCS `agent-mesh` verifiers; and `VerifyAndOpen` uses `fmt.Sscanf("%d")` (accepting trailing junk) and panics on nil `ReplayCache` (while `VerifySignedOnly` skips timestamp staleness when cache is nil).
2. `examples/agent-cli reply-open` skips `From == "orchestrator" && To == "operator"` verification, uses unbounded `io.ReadAll`, and skips `len(orchEdPub) == 32` keyfile validation.
3. `tasksource.StatusWriter` truncates task files non-atomically in place; `normalizeStatus` misclassifies `"not completed"` as completed, `"ready (was blocked)"` as blocked, and errors on `🟡`; `sortCandidates` sorts `"1000"` before `"101"`; and `validateCandidates` does not report dependency cycles cleanly.

## Requirements coverage

| Req ID | Description | Test cases |
|--------|-------------|------------|
| REQ-196-01 | `envelope.ReplayCache` enforces a bounded capacity with amortized eviction; `WithNumericTS`/`SignMeshCompatible` convert RFC3339 timestamps to Unix integer seconds; `signingBytes` disables HTML escaping (`<`, `>`, `&`); and `VerifyAndOpen`/`VerifySignedOnly` enforce strict integer `TS` parsing and fail-closed nil-cache handling. | TC-196-01, TC-196-02, TC-196-03 |
| REQ-196-02 | `examples/agent-cli reply-open` enforces `From == "orchestrator" && To == "operator"`, validates 32-byte `OrchEdPub` keyfile length up front, and caps envelope input size. | TC-196-04 |
| REQ-196-03 | `tasksource.StatusWriter` writes atomically via temp-file + rename, and `tasksource.Source` normalizes status tokens accurately (including `🟡` and negated phrases), sorts numeric IDs numerically, and handles case-insensitive `**Status:**` rewrites consistently. | TC-196-05, TC-196-06 |
| REQ-196-04 | Leaf isolation (`F-007`) and `-race` tests pass. | TC-196-07 |

## Test cases

### TC-196-01: `ReplayCache` bounds memory under burst traffic while rejecting replays

- **Requirement:** REQ-196-01
- **Level:** L2 (`internal/envelope/replay_196_test.go`)
- **Step:** Construct a `ReplayCache` with a max capacity (e.g. `NewReplayCacheWithMax(time.Minute, 1024)` and a safe default cap on `NewReplayCache`), insert 5,000 unique fresh nonces within the window, verify recent nonces reject replay, and verify map length never exceeds the cap.
- **Expected:** Cache entry count `<= 1024`, replay of a cached nonce returns `ErrReplayedNonce`, and overflow behavior fails closed or evicts oldest expired/FIFO entries deterministically without unbounded growth.

### TC-196-02: `SignMeshCompatible` converts RFC3339 `TS` to integer JSON `"ts"` and disables HTML escaping in canonical signing bytes

- **Requirement:** REQ-196-01
- **Level:** L2 (`internal/envelope/mesh_196_test.go`)
- **Step:** (a) Build an `Envelope{TS: NowRFC3339(), From: "agent<a>", To: "mesh&peer", Nonce: nonceHex, Payload: "x<y>z"}`, sign with `SignMeshCompatible`, and marshal to JSON. (b) Construct a raw JCS byte payload from a simulated non-Go `agent-mesh` peer containing literal `<`, `>`, `&` and integer `"ts": 1752000000` signed with Ed25519, and call `VerifySignedOnly`.
- **Expected:** (a) Marshaled JSON contains unquoted integer `"ts":<unix>` (not an RFC3339 string). (b) `VerifySignedOnly` succeeds on raw `<`, `>`, `&` JCS canonical bytes.

### TC-196-03: Strict timestamp parsing and fail-closed nil `ReplayCache` in `VerifyAndOpen` and `VerifySignedOnly`

- **Requirement:** REQ-196-01
- **Level:** L2 (`internal/envelope/verify_196_test.go`)
- **Step:** (a) Pass `TS: "1752000000junk"` to `VerifyAndOpen` and `VerifySignedOnly`. (b) Pass `cache = nil` to `VerifyAndOpen` and `VerifySignedOnly` (including with a 10-year-old stale timestamp).
- **Expected:** (a) Both reject `"1752000000junk"` with a timestamp parse error. (b) Neither panics on `cache == nil`; both fail closed (returning an explicit nil-cache error or still enforcing timestamp freshness and rejecting nil replay cache).

### TC-196-04: `examples/agent-cli reply-open` rejects role-swapped envelopes and malformed `OrchEdPub` keys

- **Requirement:** REQ-196-02
- **Level:** L2 (`examples/agent-cli/reply_open_196_test.go`)
- **Step:** (a) Sign and seal an envelope using the orchestrator keys with `From: "operator", To: "orchestrator"` (swapped roles) and run `reply-open`. (b) Run `reply-open` with a keyfile whose `OrchEdPub` decodes to 16 bytes instead of 32.
- **Expected:** (a) Exits non-zero (`ExitGeneric`) naming role mismatch with empty `Stdout`. (b) Exits non-zero before verification naming invalid `OrchEdPub` key length.

### TC-196-05: `tasksource` status normalization, numeric ID ordering, and case-consistent `StatusWriter`

- **Requirement:** REQ-196-03
- **Level:** L2 (`internal/tasksource/source_196_test.go`)
- **Step:** (a) Parse task files carrying `**Status:** 🟡`, `**Status:** ✅`, `**Status:** ready (was blocked)`, and `**Status:** not completed`. (b) Parse ready tasks numbered `099`, `101`, and `1000` and call `Next()` / `Candidates()`. (c) Rewrite `**status:** ready` via `StatusWriter.WriteStatus`.
- **Expected:** (a) `🟡` maps to active/in-progress (not a hard parse failure blocking all tasks in the repo), `✅` maps to completed, `"ready (was blocked)"` maps to `StatusReady`, and `"not completed"` is rejected (never `StatusCompleted`). (b) `Candidates()` sorts `099`, `101`, `1000` in numeric order (`101` before `1000`). (c) `StatusWriter` updates `**status:**` cleanly via atomic temp-file + rename (`0600`/preserved file mode).

### TC-196-06: Concurrent `StatusWriter.WriteStatus` and `Source.Candidates` reads never observe truncated files

- **Requirement:** REQ-196-03
- **Level:** L2 (`internal/tasksource/atomic_196_test.go`)
- **Step:** Run a writer goroutine toggling `WriteStatus("001", ...)` 200 times while 4 reader goroutines call `Source.Candidates()` continuously under `-race`.
- **Expected:** Zero `"missing task heading"` or `"missing status"` errors from torn reads, and zero data races.

### TC-196-07: Leaf fitness and regression gate

- **Requirement:** REQ-196-04
- **Level:** L3
- **Step:** Run `make fitness-envelope-isolation && go test -race -count=1 ./internal/envelope/... ./examples/agent-cli/... ./internal/tasksource/... && make check`.
- **Expected:** `F-007` and `make check` pass (`All checks passed.`).

## Verification plan

- **Highest level achievable:** L2/L5 concurrent file and CLI tests across `internal/envelope`, `examples/agent-cli`, and `internal/tasksource`.
- **Command:** `go test -race -count=1 ./internal/envelope/... ./examples/agent-cli/... ./internal/tasksource/... && make check`
