# Task 195: Fix `Registry` env loading and `Router` capability escalation and rolling quota window

**Project:** agent-builder
**Created:** 2026-12-30
**Status:** completed
**Model tier:** balanced

## Goal

Support deterministic custom registry entries and `_HARNESS` configuration in `registry.LoadFromEnv`, make `Router` quality escalation climb `CapabilityTier` and reset sub-limit `Usage` over rolling `Budget.Window` intervals, remove dead `router.ResolveExecutor`, and fix `runtime.ConfigFromEnv` / `runtime.Run` handling of non-Claude registries, disk OAuth credentials, and `MaxAttempts == 0`.

## Context

1. `registry.LoadFromEnv` (`internal/registry/loader.go:50-165`) iterates a hardcoded 12-entry `map[string]HarnessDriver` (producing non-deterministic entry ordering, rejecting custom entry IDs, and ignoring `AGENT_BUILDER_REGISTRY_<ID>_HARNESS` documented in `README.md:194`), treats `ENABLED=0`/`no`/`off` as enabled, accepts negative integers/durations, and allows `BUDGET_LIMIT > 0` with `BUDGET_WINDOW == 0`.
2. `Router` (`internal/router/router.go:174-265`) sorts escalation candidates solely by `CostWeight` without requiring higher `CapabilityTier` (allowing escalation to pick a lower-tier entry), never resets sub-limit `Usage` after `Budget.Window` elapses, and retains dead `router.ResolveExecutor` (`internal/router/resolve.go`).
3. `runtime.ConfigFromEnv` (`internal/runtime/run.go:286-304`) demands Anthropic env vars when only a cloud `codex` entry is enabled, ignores `DiskOAuthSecretSource` (`~/.claude/.credentials.json`), and `runtime.Run` (`run.go:776-778`) overwrites `MaxAttempts == 0` to `1` (breaking B-011).

## Requirements

| Req ID | Description | Priority |
|--------|-------------|----------|
| REQ-195-01 | `registry.LoadFromEnv` discovers custom and well-known `AGENT_BUILDER_REGISTRY_<ID>_ENABLED` entries in deterministic sorted order, honors `_HARNESS` (falling back to well-known defaults when omitted), parses boolean `ENABLED` strictly (`"0"`, `"false"`, `"no"`, `"off"` disabled), rejects negative numeric/duration values, and requires `BUDGET_WINDOW > 0` when `BUDGET_LIMIT > 0`. | must have |
| REQ-195-02 | `Router` quality escalation prefers higher `CapabilityTier` entries over same-tier/lower-tier entries after `OnGateFailure`, tracks `WindowStart` so sub-limit `Usage` resets once `Budget.Window` elapses, and deletes dead `router.ResolveExecutor`. | must have |
| REQ-195-03 | `runtime.ConfigFromEnv` accepts non-Claude cloud registries and `DiskOAuthSecretSource` fallback (using the injected `getenv`), and `runtime.Run` preserves explicit `MaxAttempts == 0` immediate `needs-human` escalation per B-011. | must have |
| REQ-195-04 | All `-race` tests and `make check` pass. | must have |

## Readiness gate

- [x] Test spec `docs/tasks/test-specs/195-fix-registry-and-router-escalation-test-spec.md` exists
- [x] Task 188 merged

## Implementation outline

1. Run `scripts/start-task.sh 195 fix-registry-and-router-escalation`.
2. In `internal/registry/loader.go`:
   - Scan environment (or injected `environ` helper) for `AGENT_BUILDER_REGISTRY_<ID>_ENABLED` keys, normalize `<ID>` (`_` -> `-` lowercase), sort IDs lexicographically, parse strict truthy/falsy `ENABLED` values, resolve `_HARNESS` (validating against known `HarnessDriver` constants, defaulting well-known IDs when `_HARNESS` is omitted), reject negative `CAPABILITY_TIER`/`COST_WEIGHT`/`BUDGET_LIMIT`/`BUDGET_WINDOW`, and reject `BUDGET_LIMIT > 0` when `BUDGET_WINDOW <= 0`.
3. In `internal/router/router.go` and `internal/router/resolve.go`:
   - Track the highest `CapabilityTier` marked via `OnGateFailure` in the active escalation set so subsequent `Select` calls prefer entries with `CapabilityTier > maxFailedTier` (falling back to same-tier `CapabilityTier == maxFailedTier` only if no higher tier is available, and never descending below `maxFailedTier` when `MinCapability` was lower).
   - Record `WindowStart time.Time` per entry (persisted in `SaveState`/`LoadState`) and reset sub-limit `Usage = 0` in `tryAutoRecover` once `now.Sub(WindowStart) >= Budget.Window`.
   - Remove unused `internal/router/resolve.go` (`ResolveExecutor`) and update its unit tests / `interfaces.md`.
4. In `internal/runtime/run.go`:
   - Chain `DiskOAuthSecretSource` in `ConfigFromEnv` when env tokens are unset, and skip the Anthropic-token requirement whenever at least one enabled registry entry is non-Claude (or local) and its required secret resolves.
   - Distinguish an explicit `MaxAttempts == 0` (from `ConfigFromEnv` / caller) from an uninitialized negative value so `MaxAttempts == 0` reaches `RetryingLoop` and marks `needs-human` without running `Executor`.
5. Add tests per Test Spec 195, update `docs/spec/{behaviors,configuration,data-model,interfaces}.md`, and run `make check`.

## Acceptance criteria

- [x] [REQ-195-01] TC-195-01/02: `LoadFromEnv` discovers custom entries deterministically, honors `_HARNESS`, treats `0`/`no`/`off` as disabled, and rejects negative fields and zero-window budgets.
- [x] [REQ-195-02] TC-195-03/04: Quality escalation climbs `CapabilityTier` without descending, sub-limit `Usage` resets after `Budget.Window`, and dead `ResolveExecutor` is removed.
- [x] [REQ-195-03] TC-195-05/06: `ConfigFromEnv` accepts `codex`-only registries and disk OAuth tokens, and `AGENT_BUILDER_MAX_ATTEMPTS=0` escalates immediately with 0 executor attempts.
- [x] [REQ-195-04] TC-195-07: `-race` suite and `make check` pass.

## Verification plan

- **Highest level achievable:** L5 `runtime.Run` harness and L2 deterministic `FakeClock` router tests.
- **Command:** `go test -race -count=1 ./internal/registry/... ./internal/router/... ./internal/runtime/... && make check`

## Spec/doc footprint (update in the feat commit)

- `docs/spec/configuration.md` (`AGENT_BUILDER_REGISTRY_<ID>_HARNESS` and custom `<ID>` discovery)
- `docs/spec/interfaces.md` (`RegistryEntry.WindowStart`, removal of unused `Router.ResolveExecutor`)
- `docs/spec/behaviors.md` (`B-011` and router escalation tier-climbing rule)

## Dependencies

- **Blocks on:** Task 188
- **Blocks:** Task 197
