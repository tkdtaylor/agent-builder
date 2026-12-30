# Task 196: Harden `Envelope` JCS/replay bounds, `agent-cli` role checks, and `TaskSource` status parsing

**Project:** agent-builder
**Created:** 2026-12-30
**Status:** completed
**Model tier:** balanced

## Goal

Bound `envelope.ReplayCache` memory and eviction cost, fix `SignMeshCompatible` RFC3339-to-Unix timestamp conversion and non-HTML-escaped JCS canonicalization, tighten `VerifyAndOpen`/`VerifySignedOnly` timestamp and nil-cache validation, enforce `From`/`To` role checks in `examples/agent-cli reply-open`, and make `tasksource` atomic, numeric-sorted, and status-accurate.

## Context

1. `envelope.ReplayCache` (`internal/envelope/replay.go:25, 51-91`) grows without bound and iterates the entire map on every accepted message; `WithNumericTS` / `SignMeshCompatible` (`internal/envelope/envelope.go:123-135`) silently emit string `"ts"` when `env.TS` holds an RFC3339 string; `signingBytes` (`envelope.go:246-252`) escapes `<`, `>`, `&` via `json.Marshal`, breaking non-Go `agent-mesh` JCS peers; and `VerifyAndOpen` (`envelope.go:298, 306`) uses lenient `fmt.Sscanf("%d")` and panics on nil `cache` (while `VerifySignedOnly` skips timestamp staleness when `cache == nil`).
2. `examples/agent-cli reply-open` (`examples/agent-cli/main.go:329-428`) omits `From == "orchestrator" && To == "operator"` verification, performs unbounded `io.ReadAll`, and skips `len(orchEdPub) == 32` validation.
3. `tasksource.StatusWriter` (`internal/tasksource/status_writer.go:69, 148`) truncates task files in place via `os.WriteFile` and matches case-sensitive `**Status:**`; `normalizeStatus` (`internal/tasksource/source.go:195-204`) misclassifies `"not completed"` as completed, `"ready (was blocked)"` as blocked, and fails hard on `🟡`; and `sortCandidates` (`source.go:254-261`) sorts `"1000"` before `"101"`.

## Requirements

| Req ID | Description | Priority |
|--------|-------------|----------|
| REQ-196-01 | `envelope.ReplayCache` enforces a max entry cap with amortized eviction; `WithNumericTS`/`SignMeshCompatible` convert RFC3339 `TS` strings to Unix integer seconds; `signingBytes` disables HTML escaping (`<`, `>`, `&`); and `VerifyAndOpen` / `VerifySignedOnly` enforce strict integer `TS` parsing and fail-closed nil-cache checks. | must have |
| REQ-196-02 | `examples/agent-cli reply-open` verifies `From == "orchestrator" && To == "operator"`, validates 32-byte `OrchEdPub` key length up front, and caps envelope input size. | must have |
| REQ-196-03 | `tasksource.StatusWriter` writes atomically via temp-file + rename (matching case-insensitive `**Status:**`), and `tasksource.Source` normalizes status strings accurately (handling `🟡`, `✅`, parenthetical notes, and rejecting `"not completed"`), and sorts numeric task IDs numerically. | must have |
| REQ-196-04 | Leaf isolation (`F-007`) and `-race` tests pass. | must have |

## Readiness gate

- [x] Test spec `docs/tasks/test-specs/196-harden-envelope-and-tasksource-test-spec.md` exists

## Implementation outline

1. Run `scripts/start-task.sh 196 harden-envelope-and-tasksource`.
2. In `internal/envelope/replay.go` and `internal/envelope/envelope.go`:
   - Add a configurable max capacity to `ReplayCache` (default e.g. `65536`, plus `NewReplayCacheWithMax(window, maxEntries)`), evict expired entries on an amortized cadence or ring/FIFO queue, and handle capacity saturation deterministically without unbounded growth.
   - In `WithNumericTS` / `MarshalJSON`, convert RFC3339 `TS` values via `time.Parse(time.RFC3339, e.TS)` -> `Unix()` when `numericTS` is set.
   - Use `json.NewEncoder` with `SetEscapeHTML(false)` in `signingBytes` (and `MarshalJSON`) so `<`, `>`, `&` match RFC 8785 JCS across languages.
   - Use `strconv.ParseInt(env.TS, 10, 64)` in both `VerifyAndOpen` and `VerifySignedOnly`, and return a fail-closed error when `cache == nil` in both functions.
3. In `examples/agent-cli/main.go`:
   - Validate `len(orchEdPub) == ed25519.PublicKeySize` during keyfile load, cap file/stdin reads with `io.LimitReader`, and assert `env.From == "orchestrator" && env.To == "operator"` after `VerifyAndOpen` in `runReplyOpen`.
4. In `internal/tasksource/source.go` and `internal/tasksource/status_writer.go`:
   - Replace substring `strings.Contains` status checks in `normalizeStatus` with exact normalized primary-status token parsing (mapping `🟡` / `⏳` -> `StatusActive`, `✅` -> `StatusCompleted`, `"ready (was blocked)"` -> `StatusReady`, and rejecting `"not completed"`).
   - Compare numeric task ID prefixes as integers in `sortCandidates`.
   - Match `**Status:**` case-insensitively in `rewriteStatusLine` and persist updates via temp-file + `Sync()` + `os.Rename` preserving file permissions.
5. Add tests per Test Spec 196, update `docs/spec/{behaviors,data-model,interfaces}.md`, and run `make check`.

## Acceptance criteria

- [x] [REQ-196-01] TC-196-01/02/03: `ReplayCache` enforces max size, `SignMeshCompatible` converts RFC3339 to integer `"ts"` without HTML escaping, and both verifiers reject trailing-junk timestamps and nil caches.
- [x] [REQ-196-02] TC-196-04: `agent-cli reply-open` rejects swapped envelope roles and invalid `OrchEdPub` lengths.
- [x] [REQ-196-03] TC-196-05/06: `tasksource` parses `🟡`/`✅`/negated statuses accurately, sorts `101 < 1000`, and performs race-free atomic status rewrites.
- [x] [REQ-196-04] TC-196-07: `F-007`, `-race` tests, and `make check` pass.

## Verification plan

- **Highest level achievable:** L2/L5 concurrent reader-writer and CLI verification across `internal/envelope`, `examples/agent-cli`, and `internal/tasksource`.
- **Command:** `go test -race -count=1 ./internal/envelope/... ./examples/agent-cli/... ./internal/tasksource/... && make check`

## Spec/doc footprint (update in the feat commit)

- `docs/spec/interfaces.md` (`ReplayCache` capacity constructor, `agent-cli reply-open` role check)
- `docs/spec/behaviors.md` (`B-007`, `B-008`)

## Dependencies

- **Blocks on:** none
- **Blocks:** Task 197
