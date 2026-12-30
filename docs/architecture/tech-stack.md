# Tech Stack

**Project:** agent-builder
**Last updated:** 2026-12-30

## Core stack

| Layer | Technology | Rationale |
|-------|-----------|-----------|
| Language | Go 1.26.3 | Single static binary, strong stdlib, fast compile-test loop, and an import graph that fitness checks can assert on to enforce package-isolation invariants. |
| Framework | None (standard library + `golang.org/x/crypto`) | Unix-philosophy composition over a framework. The orchestrator is small, typed seams wired by hand. The project started pure-stdlib; `golang.org/x/crypto` was approved as a new dependency in ADR 045 for the cryptographic primitives in `internal/envelope` (Ed25519 signing, X25519+AEAD confidentiality). The supply-chain surface of third-party Go code is minimal (one dependency, maintained by the Go team, widely vetted). |
| Database | None (file-backed `0600` JSONL/JSON journals) | No external database server to operate. State lives in the target repo (git branches/PRs), plain-text task files, append-only `0600` NDJSON/JSONL journals (`RunRecord`, `audit-trail` hash chain, `internal/runstore` `journal.jsonl` + `snapshot.json`, memory-guard-gated `DurableStore[Plan]`), and atomic `0600` JSON state files (`router` quota state, Telegram `authz.Store`). |
| Containment | `exec-sandbox` block + Rootless Podman + tiered OCI runtime (`runc` -> gVisor `runsc` -> Kata/Firecracker) | `internal/sandbox/execsandbox` drives the shipped `exec-sandbox` block when `AGENT_BUILDER_EXEC_SANDBOX_BIN` is set, with the repo-owned rootless Podman execution-box profile (`containment/execution-box`) as fallback: read-only rootfs, scratch tmpfs, non-root, dropped caps, resource quotas, default-deny egress. Workload tier picks the runtime (`agent` -> `runsc`, `dev` -> `runc`); rootless networked paths fall back to `runc` (ADR 030). |

## Development tooling

| Tool | Purpose |
|------|---------|
| Git | Version control; one task = one branch, merged to `main` after the verify gate. |
| `go build` / `go run` | Compile and run the orchestrator (`./cmd/agent-builder`). |
| golangci-lint (`.golangci.yml`) | Lint gate; part of `make check`. |
| gofmt | Formatting (`make format`). |
| make | Verification gate driver: `make check` = `lint test fitness` (`go test -race ./...`). |
| GitHub Actions (`.github/workflows/ci.yml`) | Automated CI running `gofmt`, `golangci-lint`, `go test -race -count=1 ./...`, `make fitness`, and `scripts/check-task-state.sh`. |
| `scripts/check-mermaid.py` | Zero-dependency Mermaid validator for `docs/architecture/diagrams.md`; exits non-zero so it can gate an audit. |

## Testing

| Tool | Scope |
|------|-------|
| Go `testing` (`-race`) | Unit, integration, and compiled-binary E2E tests (`tests/e2e/`); deterministic fakes (`FakeSink`, `FakeRunner`, `httptest` stubs) exercise live seams without external cloud credentials. |
| Fitness functions (`make fitness`) | Executable architecture guards F-001..F-016: container-tooling check, gate-blocking across `cmd/agent-builder` and `internal/{cli,runtime,gate,recipe}`, no-srt, exec-sandbox-default, diagrams-render, leaf isolation invariants (`supervisor`, `audit`, `policy`, `envelope`, `worker-transport`, `memoryguard`, `runstore`, `skill`), and the no-code-authoring / no-self-repo-sink bright lines (`./internal/orchestrator/...`, LLM planner, recipe sink). Block-severity; see `docs/spec/fitness-functions.md`. |
| L5/L6 validation harness | End-to-end acceptance against live containment (`make l6-preflight` / `l6-probe`); the verification ladder's L5/L6 evidence is what promotes a task to ✅. |

## External tools & blocks

agent-builder runs a **composed brain inside the security envelope** and composes ecosystem blocks over their published CLI contracts rather than vendoring them. Each is opt-in via an env-var-supplied binary path.

### Reasoning brains (executor harnesses, routed by `internal/router`, ADR 043)

| Brain | Role | Auth / opt-in |
|-------|------|---------------|
| Claude Code CLI | Cloud brain; default executor | `CLAUDE_CODE_OAUTH_TOKEN` (subscription) or `ANTHROPIC_API_KEY` |
| Antigravity (`agy`) | Cloud brain; multi-model (Gemini/Claude/GPT-OSS). **Successor to the `gemini` CLI, deprecated 2026-06-18** (ADR 057) | self-managed OAuth (`~/.antigravity`); registry entry with empty `SecretRef` |
| Ollama (native) | Local brain; quota-free backstop (e.g. `qwen3:8b`, ADR 051) | `AGENT_BUILDER_REGISTRY_*` ollama-native entry -> `localhost:11434` |

### Ecosystem blocks & gate tools

| Tool / block | Role | Opt-in via |
|--------------|------|-----------|
| exec-sandbox | Default contained-command run backend (north-star) | `AGENT_BUILDER_EXEC_SANDBOX_BIN` |
| audit-trail | Hash-chained audit log + signed checkpoints | `AGENT_BUILDER_AUDIT_RECORD` / `AGENT_BUILDER_AUDIT_BIN` |
| vault | Token brokering over a Unix socket (opaque handles) | `AGENT_BUILDER_VAULT_BIN` |
| policy-engine | Fail-closed AuthZEN authorization gate | `AGENT_BUILDER_POLICY_BIN` |
| memory-guard | Fail-closed read/write/delete gate backing durable `PlanStore` | `AGENT_BUILDER_MEMORY_GUARD_BIN` |
| armor | LLM guard on the web-ingestion, tool-call, and Telegram plaintext paths | wired in `internal/executorharness` and `AGENT_BUILDER_TELEGRAM_ARMOR_BIN` |
| code-scanner | Malware/backdoor scan in the verification gate | gate toolchain |
| dep-scan | Supply-chain CVE scan of Go module lockfiles | gate toolchain |
| gh / git | Clone target repos, push branches, open PRs (the coding recipe) | host PATH |

## Notes

- **Third-party Go dependencies are rare by design.** Adding one is an "ask first" decision (see `AGENTS.md`) — it widens the trusted-code supply-chain surface. `golang.org/x/crypto` is the single exception (approved 2026-06-27 in ADR 045) for the cryptographic primitives in `internal/envelope`. Future dependencies require the same owner approval.
- Minimum Go: **1.26** (`go.mod`). gVisor `runsc` Go-toolchain compatibility is recorded through the containment probe (ADR 016).
- The blocks above are consumed over CLI/socket contracts, not imported — `internal/audit`, `internal/vault`, `internal/secrets`, and `internal/policy` are stdlib-only leaves, enforced by the isolation fitness checks.
