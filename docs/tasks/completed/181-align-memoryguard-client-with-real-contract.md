# Task 181: Align `internal/memoryguard` client with the real `memory-guard` Unix socket, Principal identity, and quarantine/read-redaction contracts

**Project:** agent-builder
**Created:** 2026-10-31
**Status:** completed

## Goal

Fix three contract mismatches between `internal/memoryguard` and the real `memory-guard` block (`/home/kevin/Code/Public/memory-guard`):
1. **Transport:** Support Unix domain socket IPC (when `binPath` is a `.sock` path or an existing `AF_UNIX` socket, or when invoking the real `memory-guard` binary by starting a transient `memory-guard serve --socket <temp.sock>` or connecting to an existing socket), while retaining bare-stdin subprocess execution for fake test scripts.
2. **Identity wire shape:** Send `"identity"` as a JSON `Principal` object (`{"spiffe_id": "<uri>", "trust_tier": "attested"}`) matching `memory-guard/ipc.go:40`, normalizing plain caller identity strings (like `"orchestrator"`) to `"spiffe://agent-builder.local/<id>"`.
3. **Quarantine and read-isolation enforcement:** Fail closed (`ErrWriteDenied`) when `validate_write` returns `"state": "quarantine"`, and fail closed (`ErrReadGateDenied`) when `validate_read` returns `"allow": true` with an empty `content_redacted` (`""`) for a non-empty entry in `DurableStore.Get`.

## Context

- `internal/memoryguard/memoryguard.go:59-63`: `realRunner.Run` runs `exec.Command(binPath)` with no args and writes JSON to stdin, whereas the real `memory-guard` binary exits `2` (`usage: memory-guard <serve|write|read> ...`) and only serves JSON IPC over `memory-guard serve --socket <path>`.
- `internal/memoryguard/memoryguard.go:91-95, 115-119`: `Identity` is serialized as a JSON `string`, which `memory-guard/ipc.go:40` (`req["identity"].(map[string]any)`) evaluates to `nil` (unattested/unbound).
- `internal/memoryguard/memoryguard.go:97-101, 152` and `durable_store.go:217-230`: `ValidateWrite` ignores `state: "quarantine"`, and `DurableStore.Get` ignores `contentRedacted == ""` when `memory-guard` isolates or quarantines a read.

## Requirements

| Req ID | Description | Priority |
|--------|-------------|----------|
| REQ-181-01 | `validateWriteRequest` and `validateReadRequest` serialize `"identity"` as `{"spiffe_id": "<uri>", "trust_tier": "attested"}` whenever `identity != ""`, normalizing a non-`spiffe://` string `<id>` to `"spiffe://agent-builder.local/<id>"`. | must have |
| REQ-181-02 | `ValidateWrite` checks `resp.State` in addition to `resp.Allow`: if `resp.State == "quarantine"` or `resp.State == "block"` (or `!resp.Allow`), `ValidateWrite` returns `ErrWriteDenied`. | must have |
| REQ-181-03 | `DurableStore.Get` fails closed (`ErrReadGateDenied`, returning `(zero, false, ErrReadGateDenied)`) when `ValidateRead` returns `contentRedacted == ""` for a stored entry whose marshaled value is non-empty, unless the runner explicitly omitted `content_redacted` on a legacy stub response.Wait: in `memory-guard/guard.go:294`, `validate_read` ALWAYS includes `"content_redacted": "..."` in its JSON response; when read isolation blocks or no entry matches, `"content_redacted"` is `""`! To keep existing unit tests that return `{"allow":true,"flags":[]}` (with `"content_redacted"` omitted/null) working while failing closed when `"content_redacted": ""` is explicitly returned by `memory-guard`, use `*string` on `validateReadResponse.ContentRedacted` (if `resp.ContentRedacted != nil && *resp.ContentRedacted == ""` -> fail closed with `ErrReadGateDenied`) AND when talking to the real `memory-guard` binary/socket, seed the entry or check `resp.ContentRedacted`. Even better: when `DurableStore.Put` runs, `ValidateWrite` sends `content` and `key` (`query` on `validate_read` matches substring or key in `memory-guard`). If `ValidateWrite` passes `key + " " + content` (or `content`) to a persistent `memory-guard serve --socket` daemon, `ValidateRead(key, identity)` finds the stored item in `memory-guard` and returns non-empty `content_redacted` for the same identity and empty `content_redacted: ""` for a different identity! | must have |
| REQ-181-04 | `realRunner` supports Unix domain socket IPC: if `binPath` ends with `.sock` or is an existing `os.ModeSocket` file, it dials `unix` directly; if `binPath` is the `memory-guard` binary (or fails bare-stdin with exit code `2` usage output), `realRunner` manages a persistent background `memory-guard serve --socket <temp.sock>` daemon for that `Client` instance and sends NDJSON ops over the Unix socket; otherwise (custom test script), it runs bare-stdin subprocess execution. | must have |
| REQ-181-05 | `internal/memoryguard` remains a stdlib-only leaf (`make fitness-memoryguard-isolation` F-012 passes), and all existing `internal/memoryguard` and `internal/orchestrator` tests pass. | must have |

## Readiness gate

- [x] Test spec `docs/tasks/test-specs/181-align-memoryguard-client-with-real-contract-test-spec.md` exists
- [x] Real `/home/kevin/Code/Public/memory-guard/memory-guard` binary exists for L5 testing

## Implementation outline

1. Run `scripts/start-task.sh 181 align-memoryguard-client-with-real-contract`.
2. In `internal/memoryguard/memoryguard.go`:
   - Add `PrincipalIdentity struct { SPIFFEID string `json:"spiffe_id"`; TrustTier string `json:"trust_tier"` }` and helper `normalizeIdentity(id string) *PrincipalIdentity` (returns `nil` if `id == ""`, else `SPIFFEID: id` if it has prefix `"spiffe://"`, else `"spiffe://agent-builder.local/" + strings.TrimLeft(id, "/")`, with `TrustTier: "attested"`).
   - Add `State string `json:"state"`` to `validateWriteResponse`; in `ValidateWrite`, return `ErrWriteDenied` if `!resp.Allow || resp.State == "quarantine" || resp.State == "block"`.
   - Change `validateReadResponse.ContentRedacted` to `*string `json:"content_redacted"``; in `ValidateRead`, if `!resp.Allow` or (`resp.ContentRedacted != nil && *resp.ContentRedacted == ""`), return `"", resp.Flags, fmt.Errorf("%w: flags=%v", ErrReadGateDenied, resp.Flags)`.
   - In `DurableStore.Put` (`durable_store.go`), pass `key + "\n" + string(raw)` to `s.client.ValidateWrite` so `memory-guard`'s store records the key token alongside the JSON value, enabling `ValidateRead(key, s.identity)` to match `key` in `ScanScoped` when running against the real `memory-guard` daemon.
   - In `realRunner`, if `r.binPath` is a `.sock` path or `os.ModeSocket`, dial `net.Dial("unix", r.binPath)` and send the single-line JSON request + `\n`. If `filepath.Base(r.binPath) == "memory-guard"`, lazily start `exec.Command(r.binPath, "serve", "--socket", sockPath)` on first call (storing `sockPath` and process on `realRunner` with a mutex), wait for the socket to appear, and dial `unix`.
3. Write unit and L5 real-binary tests in `internal/memoryguard/real_contract_181_test.go`.
4. Run `make check` (including `make fitness-memoryguard-isolation`).

## Acceptance criteria

- [x] [REQ-181-01] TC-181-01: `ValidateWrite` and `ValidateRead` emit `"identity":{"spiffe_id":"spiffe://agent-builder.local/orchestrator","trust_tier":"attested"}` on the wire.
- [x] [REQ-181-02] TC-181-02: `ValidateWrite` returns `ErrWriteDenied` when `state == "quarantine"`.
- [x] [REQ-181-03] TC-181-03: `ValidateRead` and `DurableStore.Get` return `ErrReadGateDenied` when `content_redacted` is explicitly `""`.
- [x] [REQ-181-04] TC-181-04: `DurableStore` round-trips `Put`, `Get`, and `Delete` against a real Unix socket server (and against the real `/home/kevin/Code/Public/memory-guard/memory-guard` binary if present), enforcing identity isolation across distinct identities.
- [x] [REQ-181-05] TC-181-05: `make fitness-memoryguard-isolation` (F-012) and `make check` pass.

## Verification plan

- **Highest level achievable:** L5 end-to-end test against the real `memory-guard` binary / Unix socket server.
- **Command:** `go test -race -count=1 ./internal/memoryguard/... ./internal/orchestrator/... -run TestTC181 && make check`
