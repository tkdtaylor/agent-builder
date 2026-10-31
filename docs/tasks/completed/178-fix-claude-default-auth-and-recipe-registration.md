# Task 178: Fix synthesized `claude-default` completer auth and register all built-in recipes and skills

**Project:** agent-builder
**Created:** 2026-10-31
**Status:** completed

## Goal

Fix two wiring defects that block out-of-the-box single-shot/planning calls and non-default built-in recipes:
1. Make `newClaudeCompleter` resolve cloud/disk credentials via `src.ProviderToken()` when `entry.SecretRef == ""` and `entry.Endpoint == ""` (the synthesized `claude-default` entry created by `ask` and `orchestrate` when no `AGENT_BUILDER_REGISTRY_*` variables are set), reserving the credential-less local translation-proxy branch for entries where `entry.SecretRef == ""` and `entry.Endpoint != ""`.
2. Force-import `internal/recipe/agentbuilderworker` in `internal/cli/cli.go` (matching `docsfix`) so `AGENT_BUILDER_RECIPE=agent-builder-worker` works in the compiled binary, and register `"docs-fix"` and `"agent-builder-worker"` as governed `skill.Manifest` entries in `internal/orchestrator/skills.go`.

## Context

- In `internal/cli/ask.go:68-74` and `internal/cli/orchestrate.go:993-999`, when no `AGENT_BUILDER_REGISTRY_*` variables are set, a synthetic `claude-default` entry is created with `Harness: HarnessClaudeCLI`, `SecretRef: ""`, and `Endpoint: ""`.
- In `internal/executor/claude_completer.go:40-44`, `if entry.SecretRef == ""` unconditionally selects the local translation-proxy branch (`baseURL = entry.Endpoint`), skipping `src.NamedProviderToken` and `src.ProviderToken()` and spawning `claude -p` in an empty temporary `HOME` without `ANTHROPIC_API_KEY`, `CLAUDE_CODE_OAUTH_TOKEN`, or `~/.claude/.credentials.json`.
- In `internal/cli/cli.go:17,22`, `internal/recipe/docsfix` is force-imported so its `init()` registers `"docs-fix"`, but `internal/recipe/agentbuilderworker` is never imported outside tests, causing `recipe.SelectRecipe("agent-builder-worker")` to fail at runtime.
- In `internal/orchestrator/skills.go:20-33`, only `"coding-agent"` is registered in `defaultSkillRegistry`.

## Requirements

| Req ID | Description | Priority |
|--------|-------------|----------|
| REQ-178-01 | When `entry.SecretRef == ""` and `entry.Endpoint == ""` on `HarnessClaudeCLI`, `newClaudeCompleter` resolves credentials via `src.ProviderToken()` (the env-then-disk `ChainedSecretSource`), returning `ErrClaudeSecretNotFound` only if both env and disk credentials are absent. | must have |
| REQ-178-02 | When `entry.SecretRef == ""` and `entry.Endpoint != ""` on `HarnessClaudeCLI`, `newClaudeCompleter` preserves the local translation-proxy behavior (`ANTHROPIC_BASE_URL=<endpoint>`, placeholder `ANTHROPIC_AUTH_TOKEN`, no cloud/disk token lookup). | must have |
| REQ-178-03 | `internal/cli/cli.go` imports `internal/recipe/agentbuilderworker` so `recipe.SelectRecipe("agent-builder-worker")` succeeds in the CLI binary. | must have |
| REQ-178-04 | `internal/orchestrator/skills.go` registers `"docs-fix"` and `"agent-builder-worker"` alongside `"coding-agent"`, while preserving `"coding-agent"` as `DefaultRecipeName` fallback when a goal does not match a specialized skill. | must have |
| REQ-178-05 | All existing unit and fitness checks (`make check`) pass. | must have |

## Readiness gate

- [x] Test spec `docs/tasks/test-specs/178-fix-claude-default-auth-and-recipe-registration-test-spec.md` exists
- [x] Tasks 143 and 177 are merged

## Implementation outline

1. Run `scripts/start-task.sh 178 fix-claude-default-auth-and-recipe-registration`.
2. In `internal/executor/claude_completer.go`, change `if entry.SecretRef == ""` to `if entry.SecretRef == "" && entry.Endpoint != ""` for the local translation-proxy branch; when `entry.SecretRef == "" && entry.Endpoint == ""`, call `src.ProviderToken()` and validate/inject the resolved token identically to the `entry.SecretRef != ""` cloud branch.
3. In `internal/cli/cli.go`, import `github.com/tkdtaylor/agent-builder/internal/recipe/agentbuilderworker` and add `var _ = agentbuilderworker.RecipeName` (or equivalent blank reference) beside `var _ = docsfix.DocsFixGate{}`.
4. In `internal/orchestrator/skills.go`, register `"docs-fix"` (description keywords targeting markdown documentation lint fixes) and `"agent-builder-worker"` (description keywords targeting generated recipe validation) alongside `"coding-agent"`, and update `skills_177_test.go` if it asserts the exact count or single-entry list.
5. Run `go test -race ./...` and `make check`.

## Acceptance criteria

- [x] [REQ-178-01] TC-178-01: `CompleterForEntry` on a synthetic `claude-default` entry (`SecretRef: ""`, `Endpoint: ""`) resolves `ProviderToken()` from env or disk and passes it to `claude -p`.
- [x] [REQ-178-02] TC-178-02: `CompleterForEntry` on a local proxy entry (`SecretRef: ""`, `Endpoint: "http://127.0.0.1:4000"`) sets `ANTHROPIC_BASE_URL` and never calls `ProviderToken()`.
- [x] [REQ-178-03] TC-178-03: `recipe.SelectRecipe("agent-builder-worker")` succeeds when `internal/cli` is imported.
- [x] [REQ-178-04] TC-178-04: `skill.List()` includes `"agent-builder-worker"`, `"coding-agent"`, and `"docs-fix"`, and generic coding goals still resolve to `"coding-agent"`.
- [x] [REQ-178-05] TC-178-05: `make check` passes.

## Verification plan

- **Highest level achievable:** L2/L3 unit + fitness suite.
- **Command:** `go test -race -count=1 ./internal/executor/... ./internal/orchestrator/... ./internal/cli/... -run TestTC178 && make check`
