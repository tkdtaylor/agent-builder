# agent-builder — Authoritative Spec

**Project:** agent-builder
**Last updated:** 2026-12-30 (task 197: GitHub Actions CI, widened F-002 and F-010 fitness checks, binary E2E suite, and spec reconciliation)
**Status:** Phase 1 implementation snapshot. The core Gate, loop, supervisor lifecycle, CLI, containment launcher contracts, the rootless **Podman** execution-box `sandbox.Runner` adapter, ingestion/armor harness seams, and branch/PR artifact publication are implemented as described here. The Phase 1 Podman containment swap (ADR 021) **removed** the rented `@anthropic-ai/sandbox-runtime` (`srt`) backend from the `agent-builder run` pipeline; `srt` is historical for the run path, not a pending runtime, and `AGENT_BUILDER_SANDBOX_RUNTIME` now errors loudly when set. Phase 0 and Phase 1 end-to-end acceptance are recorded at fake-provider L5 by the Task 032 and Task 037 harnesses; live Podman, the `runsc` runtime, real Claude, and real PR publication remain pending L6/operator evidence where local tooling is unavailable.

> Authoritative design source: `autonomous-builder.md`. This SPEC is the in-repo snapshot; where they disagree, reconcile in the same change.

## System summary

agent-builder is a **security-first general autonomous agent** (the Secure Agent Ecosystem's OpenClaw/Hermes equivalent): it runs a composed reasoning brain inside the security envelope (exec-sandbox, vault, policy-engine, audit-trail, armor), routes across multiple LLMs, and returns results over the channel. Its **first reference build is a secure autonomous coding agent**, run unattended against a target repository. The system also includes an always-on background scheduler (`daemon`), a durable crash-safe run journal (`internal/runstore`), a governed skill registry (`internal/skill`), and a non-coding artifact task recipe (`internal/recipe/generaltask`) running over the `CompleterExecutor` seam with `OutputArtifactGate` and `ArtifactResultSink`. The general conversational goal-intake front door (`orchestrate`) coordinates intake, planning, approval gates, policy-gated dispatch, and channel reporting.

## Project structure

```
cmd/          ← entrypoints: cmd/agent-builder (ask, run, orchestrate, daemon, verify, verify-checkpoint)
internal/     ← internal packages (not importable externally)
  runstore/       durable run journal (goal, plan, attempt states, pending approvals; F-015)
  skill/          governed skill registry and goal-to-recipe selection seam (F-016)
  recipe/         execution recipes (coding-agent, docs-fix, agentbuilderworker, generaltask)
    generaltask/  non-coding artifact recipe (CompleterExecutor, OutputArtifactGate, ArtifactResultSink)
examples/     ← reference clients consuming published contracts (Telegram operator CLI, examples/agent-cli)
artifacts/    ← non-code outputs (rendered diagrams, exports, schemas)
docs/         ← spec, planning, and task history (source-of-truth side)
  spec/           authoritative current-state snapshot
  architecture/   narrative overview, diagrams.md, ADRs, tech stack
  plans/          roadmap, sprints
  tasks/          active, backlog, and completed task files
```


## Spec index

| Doc | Covers |
|-----|--------|
| [behaviors.md](behaviors.md) | What the system does — the loop, routing, escalation |
| [architecture.md](architecture.md) | Components: supervisor, agent loop, executor seam, containment, gate |
| [data-model.md](data-model.md) | Task, executor, verdict, run-record shapes |
| [interfaces.md](interfaces.md) | CLI surface; executor `(harness, model) → branch` contract; exec-sandbox `run()` seam |
| [configuration.md](configuration.md) | Egress allowlist, executor auth/token handling, resource limits |
| [fitness-functions.md](fitness-functions.md) | Executable invariants (see below) |

## Invariants (load-bearing)

1. **Verification gate is the definition of done.** No task completes unattended without the gate (tests + build + lint + scanners) passing. The gate is the only ground truth.
2. **No unattended self-modification of the trusted core.** The agent reads its own repo but never autonomously edits its own gate, escalation path, or control plane. (Self-improvement, when built, is reviewable sandboxed skill-writing — not core edits.)
3. **the internal planning hub is read-mostly.** Roadmap is input; the agent may flip task status, never author/reprioritize.
4. **One task = one repo = one branch.** No cross-repo sprawl within a task.
5. **Containment is rootless Podman + tiered runtime + default-deny egress allowlist.** The allowlist is the load-bearing control for the accepted token-in-box risk.
6. **Executor seam is `(harness, model) → branch`.** Pluggable across the three brains — **Claude**, **Antigravity/`agy`** (multi-model; successor to the `gemini` CLI deprecated 2026-06-18), and **native Ollama** (local); mixing uneven-quality executors is made safe by the gate (fail → escalate to a stronger executor). Every executor harness is coding-shaped (edits a worktree, returns a gate-verified branch); the non-coding execution path is the single-shot `Completer` (ADR 053/059), supported for all three live brains (Ollama-native, Claude `claude -p`, agy `agy --print`) and exposed by the `ask` subcommand. Codex and the deprecated gemini stay fail-closed with `ErrSingleShotUnsupported`.
7. **Secrets:** git/GitHub publication tokens are brokered through vault in proxy mode when vault is enabled (`AGENT_BUILDER_VAULT_BIN` set) — they reach `api.github.com` only via the egress proxy as `Authorization: Bearer` and are never present in the box environment (ADR 036, task 066). The executor provider auth token (`ANTHROPIC_API_KEY` / `CLAUDE_CODE_OAUTH_TOKEN`) still lives in the box (accepted risk — flat-rate/no-overage + tight allowlist + revocability + scanners); brokering it through the proxy is deferred pending the feasibility probe (TC-066-07). When vault is disabled, all tokens follow the prior env-forwarding path. vault is the broker for publication tokens and *task* secrets, not (yet) for executor auth.

## Fitness functions

- **F-003 — supervisor has no LLM/untrusted-content dependency:** implemented by `make fitness-supervisor-isolation`; the supervisor package import graph contains no executor/LLM/web-fetch packages.
- **F-001 — no Docker dev-environment references:** implemented by `make fitness-no-docker`; working-tree files contain no `docker`/`docker-compose`/`Dockerfile` dev-environment references outside the allowed product-container path.
- **F-002 - gate is blocking:** implemented by `make fitness-gate-blocking`; production source under `cmd/agent-builder`, `internal/cli`, `internal/runtime`, `internal/gate`, and `internal/recipe` exposes no `--no-verify`/skip route around `dep-scan`/`code-scanner`.
- **F-004 — default run pipeline has no sandbox-runtime dependency:** implemented by `make fitness-no-srt`; `internal/runtime`'s transitive imports contain no `sandboxruntime` package (the ADR 021 srt-removal, enforced by absence rather than deletion).
- **F-005 — audit leaf and its supervisor wiring have no executor/LLM/web or audit-trail-module dependency:** implemented by `make fitness-audit-isolation`; neither `internal/audit` nor `internal/supervisor` acquires an executor/LLM/web-fetch path or an `audit-trail` Go-module import (ADR 026 Option A).
- **F-006 — policy is a leaf and runtime reaches policy-engine only over IPC:** implemented by `make fitness-policy-isolation`; `internal/policy` imports no other `internal/` package and `internal/runtime` carries no `github.com/tkdtaylor/policy-engine` Go-module import (ADR 038 out-of-process invariant).
- **F-007 — envelope is a pure leaf absent from the supervisor graph:** implemented by `make fitness-envelope-isolation`; `internal/envelope` imports only stdlib + `golang.org/x/crypto`, and `internal/supervisor` never imports it (ADR 045).
- **F-008 — default run pipeline wires the exec-sandbox block backend:** implemented by `make fitness-exec-sandbox-default`; `internal/runtime`'s dependency graph includes `internal/sandbox/execsandbox` (ADR 035 self-leveraging swap).
- **F-009 — Mermaid diagrams render on GitHub:** implemented by `make fitness-diagrams-render`; `README.md` and every `docs/**/*.md` Mermaid block is free of GitHub-parser render hazards.
- **F-010 - orchestrator authors no code (no direct executor import):** implemented by `make fitness-orchestrator-no-executor`; `./internal/orchestrator/...` (`internal/orchestrator` and all its sub-packages) carries no direct `internal/executor` import (the executor is reached only transitively, through `internal/runtime` or `internal/router`, ADR 042/046).
- **F-011 — worker-transport adapter is a leaf:** implemented by `make fitness-worker-transport-isolation`; `internal/channel/worker`'s own direct imports contain no `agent-builder/internal/` package other than `internal/envelope`, `internal/supervisor`, and `internal/audit` (a direct-import check, as `internal/supervisor` legitimately drags in `internal/gate`/`internal/sandbox` transitively — ADR 048 §3).
- **F-012 — memoryguard IPC adapter is a leaf:** implemented by `make fitness-memoryguard-isolation`; `internal/memoryguard`'s transitive dependency graph contains no `agent-builder/internal/` path other than itself (only stdlib — ADR 049 §1).
- **F-013 — no recipe targets the agent-builder own-repo as a result sink:** implemented by `make fitness-no-self-repo-sink`; no registered recipe source declares `github.com/tkdtaylor/agent-builder` as a result sink / publish target (the static half of the self-repo bright line — ADR 050 §2 / ADR 042; the runtime half is the orchestrator's `spawn-worker` deny).
- **F-014 — LLM planner authors no code (no direct executor import):** implemented by `make fitness-llm-planner-no-executor`; `internal/orchestrator/planner`'s own direct imports contain no `internal/executor` (the model is reached only through the router/registry path — `internal/router` imports `internal/executor` transitively — via the narrow `ExecutorResolver`/`Invoker` seams; ADR 046 §6). The same direct-import bright line as F-010, extended to the LLM-backed `Planner` concrete.
- **F-015 - runstore is a leaf:** implemented by `make fitness-runstore-isolation`; `internal/runstore` imports no other `agent-builder/internal` packages (only stdlib - ADR 065).
- **F-016 - skill system is a leaf:** implemented by `make fitness-skill-isolation`; `internal/skill` imports no other `agent-builder/internal` packages (only stdlib - ADR 066).

See [fitness-functions.md](fitness-functions.md) for executable rule definitions and commands.
