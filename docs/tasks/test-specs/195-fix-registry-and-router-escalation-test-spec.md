# Test Spec 195: Fix `Registry` env loading and `Router` capability escalation and rolling quota window

**Linked task:** [`docs/tasks/completed/195-fix-registry-and-router-escalation.md`](../completed/195-fix-registry-and-router-escalation.md)
**Written:** 2026-12-30
**Status:** ready for implementation

## Context

`internal/registry`, `internal/router`, and `internal/runtime` contain five routing and configuration defects:

1. `registry.LoadFromEnv` iterates a hardcoded 12-entry Go `map[string]HarnessDriver` (producing non-deterministic entry ordering, rejecting custom entry IDs, and ignoring `AGENT_BUILDER_REGISTRY_<ID>_HARNESS`), treats `ENABLED=0`/`no`/`off` as enabled, accepts negative `CAPABILITY_TIER`/`COST_WEIGHT`/`BUDGET_LIMIT`/`BUDGET_WINDOW`, and allows `BUDGET_LIMIT > 0` with `BUDGET_WINDOW == 0` (which causes immediate auto-recovery on the next `Select`).
2. `Router` quality escalation (`OnGateFailure` + `Select`) sorts candidates solely by `CostWeight` without requiring higher `CapabilityTier`, allowing escalation to pick a same-tier or lower-tier entry; sub-limit `Usage` never resets after `Budget.Window` elapses; and stale unused `router.ResolveExecutor` omits live harnesses.
3. `runtime.ConfigFromEnv` rejects cloud non-Claude registries (such as `codex` without Anthropic credentials), ignores `DiskOAuthSecretSource` (unlike `CompleterForEntry`), and `runtime.Run` overwrites `MaxAttempts == 0` to `1` (violating B-011's immediate `needs-human` contract).

## Requirements coverage

| Req ID | Description | Test cases |
|--------|-------------|------------|
| REQ-195-01 | `registry.LoadFromEnv` discovers custom and well-known `AGENT_BUILDER_REGISTRY_<ID>_ENABLED` entries in deterministic sorted order, honors `_HARNESS` (defaulting well-known IDs when unset), parses boolean `ENABLED` strictly, rejects negative numeric/duration fields, and requires `BUDGET_WINDOW > 0` whenever `BUDGET_LIMIT > 0`. | TC-195-01, TC-195-02 |
| REQ-195-02 | `Router` quality escalation prefers strictly higher `CapabilityTier` over same-tier/lower-tier entries after `OnGateFailure`, resets sub-limit `Usage` once `Budget.Window` elapses from `WindowStart`, and removes dead `router.ResolveExecutor`. | TC-195-03, TC-195-04 |
| REQ-195-03 | `runtime.ConfigFromEnv` accepts non-Claude cloud registries and `DiskOAuthSecretSource` fallback, and `runtime.Run` preserves explicit `MaxAttempts == 0` (`needs-human` with 0 executor attempts per B-011). | TC-195-05, TC-195-06 |
| REQ-195-04 | Full `-race` suite and fitness checks pass. | TC-195-07 |

## Test cases

### TC-195-01: `registry.LoadFromEnv` deterministic custom entry discovery, `_HARNESS` parsing, and strict `ENABLED` booleans

- **Requirement:** REQ-195-01
- **Level:** L2 (`internal/registry/loader_195_test.go`)
- **Step:** Set env vars for custom entry `AGENT_BUILDER_REGISTRY_CUSTOM_LOCAL_ENABLED=true`, `_HARNESS=ollama-native`, `_ENDPOINT=http://localhost:11434`, `_MODEL=qwen3:8b`, `_CAPABILITY_TIER=1`, `_COST_WEIGHT=1`, alongside `AGENT_BUILDER_REGISTRY_CODEX_ENABLED=0` and `AGENT_BUILDER_REGISTRY_CLAUDE_HAIKU_ENABLED=no`; call `LoadFromEnv()` 20 times with two enabled entries (`ZETA` and `ALPHA`).
- **Expected:** `codex` (`0`) and `claude-haiku` (`no`) are skipped; `custom-local` loads with `HarnessOllamaNative`; and all 20 calls return `[alpha, custom-local, zeta]` in identical sorted order. Unknown `_HARNESS` values return a descriptive error.

### TC-195-02: `registry.LoadFromEnv` rejects negative tiers/costs/budgets and `BUDGET_LIMIT > 0` without positive `BUDGET_WINDOW`

- **Requirement:** REQ-195-01
- **Level:** L2 (`internal/registry/loader_195_test.go`)
- **Step:** Test `LoadFromEnv` with: (a) `CAPABILITY_TIER=-1`, (b) `COST_WEIGHT=-2`, (c) `BUDGET_LIMIT=-5`, (d) `BUDGET_WINDOW=-1m`, and (e) `BUDGET_LIMIT=10` with `BUDGET_WINDOW` unset or `0s`.
- **Expected:** Every sub-case returns a non-nil validation error naming the invalid variable.

### TC-195-03: `Router` quality escalation climbs `CapabilityTier` rather than descending to a higher-cost lower-tier entry

- **Requirement:** REQ-195-02
- **Level:** L2 (`internal/router/escalation_195_test.go`)
- **Step:** Register `entry-mid` (`CapabilityTier: 2, CostWeight: 1`), `entry-low-expensive` (`CapabilityTier: 1, CostWeight: 5`), and `entry-high` (`CapabilityTier: 3, CostWeight: 10`). Select with `MinCapability: 1` (picks `entry-mid`), call `OnGateFailure("entry-mid")`, and call `Select(RoutingSpec{MinCapability: 1})`.
- **Expected:** Second `Select` picks `entry-high` (`CapabilityTier: 3`), never descending from tier 2 to tier 1 (`entry-low-expensive`).

### TC-195-04: Sub-limit `Usage` resets after rolling `Budget.Window` elapses

- **Requirement:** REQ-195-02
- **Level:** L2 (`internal/router/window_195_test.go`)
- **Step:** Using `NewWithClock` and `FakeClock`, configure `entry-a` with `Budget: {Limit: 3, Window: time.Hour}`. Call `RecordDispatch("entry-a")` twice (`Usage == 2`, still `< Limit`), advance clock by `61 * time.Minute`, call `Select` and `RecordDispatch("entry-a")` twice more.
- **Expected:** After advancing past `1h`, `Usage` resets to `0` before counting the new window's dispatches, so `entry-a` remains `AvailStatusAvailable` with `Usage == 2` instead of exhausting at cumulative count `3`. Persist/restore `WindowStart` cleanly across `SaveState`/`LoadState`.

### TC-195-05: `ConfigFromEnv` permits non-Claude registries and disk OAuth credentials

- **Requirement:** REQ-195-03
- **Level:** L2 (`internal/runtime/config_195_test.go`)
- **Step:** (a) Enable only `codex` in registry env vars with `AGENT_BUILDER_SECRET_OPENAI_KEY=sk-test` and no `ANTHROPIC_API_KEY` or `CLAUDE_CODE_OAUTH_TOKEN`, and call `ConfigFromEnv`. (b) With empty registry env vars and no Anthropic env vars, place a temporary `${HOME}/.claude/.credentials.json` containing a valid `claudeAiOauth.accessToken`, and call `ConfigFromEnv`.
- **Expected:** Both (a) and (b) succeed without returning `"missing at least one of ANTHROPIC_API_KEY or CLAUDE_CODE_OAUTH_TOKEN"`.

### TC-195-06: `runtime.Run` honors `AGENT_BUILDER_MAX_ATTEMPTS=0` per behavior B-011

- **Requirement:** REQ-195-03
- **Level:** L5 (`internal/runtime/config_195_test.go`)
- **Step:** Parse `cfg, err := ConfigFromEnv` with `AGENT_BUILDER_MAX_ATTEMPTS=0` and invoke `runtime.Run` against a ready task fixture and spy executor.
- **Expected:** `executor.Run` is invoked `0` times, the task file status is updated to `needs-human`, and `runtime.Run` returns the escalated error per B-011.

### TC-195-07: Regression and fitness gate

- **Requirement:** REQ-195-04
- **Level:** L3
- **Step:** Run `go test -race -count=1 ./internal/registry/... ./internal/router/... ./internal/runtime/... && make check`.
- **Expected:** All tests and fitness checks pass (`All checks passed.`).

## Verification plan

- **Highest level achievable:** L5 `runtime.Run` harness and L2 deterministic `FakeClock` router tests.
- **Command:** `go test -race -count=1 ./internal/registry/... ./internal/router/... ./internal/runtime/... && make check`
