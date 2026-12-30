# Test Spec 181: Align `internal/memoryguard` client with the real `memory-guard` Unix socket, Principal identity, and quarantine/read-redaction contracts

**Linked task:** [`docs/tasks/completed/181-align-memoryguard-client-with-real-contract.md`](../completed/181-align-memoryguard-client-with-real-contract.md)
**Written:** 2026-10-31
**Status:** ready for implementation

## Requirements coverage

| Req ID | Description | Test cases |
|--------|-------------|------------|
| REQ-181-01 | `"identity"` marshals as `{"spiffe_id":"spiffe://...","trust_tier":"attested"}`. | TC-181-01 |
| REQ-181-02 | `ValidateWrite` denies `"state": "quarantine"` with `ErrWriteDenied`. | TC-181-02 |
| REQ-181-03 | `ValidateRead` and `DurableStore.Get` deny explicit `"content_redacted": ""` with `ErrReadGateDenied`. | TC-181-03 |
| REQ-181-04 | `realRunner` communicates over `AF_UNIX` socket and auto-starts `memory-guard serve --socket`. | TC-181-04 |
| REQ-181-05 | F-012 stdlib-leaf fitness and full regression suite pass. | TC-181-05 |

## Test cases

### TC-181-01: Principal identity object serialization

- **Requirement:** REQ-181-01
- **Level:** L2 (`internal/memoryguard/real_contract_181_test.go`)
- **Step:** Capture the JSON sent by `ValidateWrite("hello", "orchestrator")` and `ValidateRead("q", "spiffe://custom.domain/worker-1")`.
- **Expected:** The first request contains `"identity":{"spiffe_id":"spiffe://agent-builder.local/orchestrator","trust_tier":"attested"}`; the second preserves `"spiffe_id":"spiffe://custom.domain/worker-1"`.

### TC-181-02: Quarantine state on `ValidateWrite` fails closed

- **Requirement:** REQ-181-02
- **Level:** L2 (`internal/memoryguard/real_contract_181_test.go`)
- **Step:** Stub runner returns `{"allow":true,"state":"quarantine","stored_id":"m1","flags":["borderline_injection"]}`. Call `ValidateWrite` and `DurableStore.Put`.
- **Expected:** Both return an error matching `errors.Is(err, ErrWriteDenied)`, and `DurableStore` does not persist the quarantined entry.

### TC-181-03: Empty `content_redacted` on `ValidateRead` fails closed

- **Requirement:** REQ-181-03
- **Level:** L2 (`internal/memoryguard/real_contract_181_test.go`)
- **Step:** Store an entry in `DurableStore`, then configure the runner to return `{"allow":true,"content_redacted":"","flags":[]}` on `validate_read`. Call `DurableStore.Get`.
- **Expected:** `DurableStore.Get` returns `ok == false` and an error matching `errors.Is(err, ErrReadGateDenied)`.

### TC-181-04: Unix socket transport and cross-identity read isolation

- **Requirement:** REQ-181-04
- **Level:** L5 (`internal/memoryguard/real_contract_181_test.go`)
- **Step:** Start a Unix domain socket server implementing the `memory-guard` `validate_write`/`validate_read`/`verify_delete` contract (and also test against `/home/kevin/Code/Public/memory-guard/memory-guard` when present on disk). Perform `Put`, `Get` with matching identity, `Get` with a different identity, and `Delete` through `NewClient(sockPath)` and `DurableStore`.
- **Expected:** Matching identity `Get` succeeds; mismatched identity `Get` fails closed with `ErrReadGateDenied`; `Delete` verifies cleanly.

### TC-181-05: F-012 leaf isolation and full regression

- **Requirement:** REQ-181-05
- **Level:** L3
- **Step:** Run `make fitness-memoryguard-isolation` and `make check`.
- **Expected:** Both pass.
