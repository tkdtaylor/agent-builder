# Test Spec 178: Fix synthesized `claude-default` completer auth and register all built-in recipes and skills

**Linked task:** [`docs/tasks/completed/178-fix-claude-default-auth-and-recipe-registration.md`](../completed/178-fix-claude-default-auth-and-recipe-registration.md)
**Written:** 2026-10-31
**Status:** ready for implementation

## Requirements coverage

| Req ID | Description | Test cases |
|--------|-------------|------------|
| REQ-178-01 | `newClaudeCompleter` resolves `src.ProviderToken()` when both `SecretRef` and `Endpoint` are empty. | TC-178-01 |
| REQ-178-02 | `newClaudeCompleter` uses local proxy env when `SecretRef == ""` and `Endpoint != ""`. | TC-178-02 |
| REQ-178-03 | `internal/cli` force-imports `internal/recipe/agentbuilderworker`. | TC-178-03 |
| REQ-178-04 | `internal/orchestrator` registers `"coding-agent"`, `"docs-fix"`, and `"agent-builder-worker"` skills. | TC-178-04 |
| REQ-178-05 | Full test and fitness suite passes. | TC-178-05 |

## Test cases

### TC-178-01: Synthetic `claude-default` entry (`SecretRef: ""`, `Endpoint: ""`) resolves `ProviderToken()`

- **Requirement:** REQ-178-01
- **Level:** L2 (`internal/executor/claude_completer_178_test.go`)
- **Step:** Construct a `RegistryEntry{ID: "claude-default", Harness: HarnessClaudeCLI, SecretRef: "", Endpoint: ""}` with a `SecretSource` whose `ProviderToken()` returns `(SecretToken{EnvVar: "CLAUDE_CODE_OAUTH_TOKEN", Value: "oauth-tok-178"}, nil)`. Call `CompleterForEntry` and run `Complete`.
- **Expected:** `CompleterForEntry` succeeds and the child process environment contains `CLAUDE_CODE_OAUTH_TOKEN=oauth-tok-178` and no `ANTHROPIC_BASE_URL`. When `ProviderToken()` returns an empty token, `CompleterForEntry` returns an error wrapping `ErrClaudeSecretNotFound`.

### TC-178-02: Local proxy entry (`SecretRef: ""`, `Endpoint: "http://localhost:4000"`) preserves proxy path

- **Requirement:** REQ-178-02
- **Level:** L2 (`internal/executor/claude_completer_178_test.go`)
- **Step:** Construct a `RegistryEntry{ID: "local-qwen", Harness: HarnessClaudeCLI, SecretRef: "", Endpoint: "http://localhost:4000"}` with an empty `SecretSource`. Call `CompleterForEntry` and run `Complete`.
- **Expected:** Succeeds without calling `ProviderToken()`, and child env contains `ANTHROPIC_BASE_URL=http://localhost:4000` and `ANTHROPIC_AUTH_TOKEN=local-placeholder`.

### TC-178-03: `agent-builder-worker` recipe is registered when `internal/cli` is loaded

- **Requirement:** REQ-178-03
- **Level:** L2 (`internal/cli/recipe_registration_178_test.go`)
- **Step:** In package `cli_test` (importing `internal/cli` and `internal/recipe`), call `recipe.SelectRecipe("agent-builder-worker")` and `recipe.SelectRecipe("docs-fix")` and `recipe.SelectRecipe("coding-agent")`.
- **Expected:** All three return non-nil `Recipe` structs with `err == nil`.

### TC-178-04: Built-in skills registered and routed

- **Requirement:** REQ-178-04
- **Level:** L2 (`internal/orchestrator/skills_178_test.go`)
- **Step:** Assert `skill.List()` contains `"agent-builder-worker"`, `"coding-agent"`, and `"docs-fix"`. Verify a markdown documentation lint goal resolves to `"docs-fix"`, a recipe gate validation goal resolves to `"agent-builder-worker"`, and a general Go feature goal resolves to `"coding-agent"`.

### TC-178-05: Full regression

- **Requirement:** REQ-178-05
- **Level:** L3
- **Step:** Run `make check` and confirm `All checks passed.`
