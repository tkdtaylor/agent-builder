# agent-builder

[![License: Apache 2.0](https://img.shields.io/badge/license-Apache%202.0-blue.svg)](LICENSE)
[![Go version](https://img.shields.io/github/go-mod/go-version/tkdtaylor/agent-builder)](go.mod)
[![Last commit](https://img.shields.io/github/last-commit/tkdtaylor/agent-builder)](https://github.com/tkdtaylor/agent-builder/commits)

**A security-first, general autonomous agent.** You hand it a goal; it works toward
it and returns the result — running a capable existing agent (Claude Code, a
local model, or Antigravity) as its reasoning brain *inside* a security envelope:
sandboxed execution, a policy gate on every action, brokered credentials the agent
never sees, and a tamper-evident audit trail. It **composes** that brain and the
security seams; it does not reimplement reasoning.

It's built for **operators who want an agent they can actually let run** — one whose
autonomy is bounded by machine-checkable verification and two human gates (approve the
plan, review the result) rather than by trust. Part of the
[Secure Agent Ecosystem](#the-building-blocks), Apache-2.0 licensed.

> **Status.** Autonomous coding is the reference build, joined by the `general-task` non-coding artifact recipe, durable cross-session memory (`RunStore` and `memory-guard`-backed `PlanStore`), and the `daemon` background scheduler. The general front door (`orchestrate`, `ask`, `daemon`) runs locally; an end-to-end Telegram integration and dynamic external skill loading remain on the roadmap.

## Contents

- [Quick start](#quick-start)
- [How it works](#how-it-works)
- [The building blocks](#the-building-blocks)
- [Running it](#running-it)
- [Running it offline](#running-it-offline)
- [Develop locally](#develop-locally)
- [Tech stack](#tech-stack)
- [Sponsorship](#sponsorship)
- [Enterprise support](#enterprise-support)
- [License](#license)

## Quick start

The fastest way to see it work needs only a Claude credential — no containers, no repo,
no gate. `ask` hands your prompt to a brain and prints the answer:

```bash
git clone https://github.com/tkdtaylor/agent-builder && cd agent-builder
export CLAUDE_CODE_OAUTH_TOKEN=...        # from `claude setup-token` (or ANTHROPIC_API_KEY)

go run ./cmd/agent-builder ask "summarize what this repo's verification gate checks"
```

No connection? [Running it offline](#running-it-offline) swaps the credential for a local
Ollama model. To hand it a *goal* it plans and executes, or run it unattended against a
repo, see [Running it](#running-it).

## How it works

You give the agent a goal. It plans, gets each step past a policy gate, dispatches the
work to a composed brain running inside a sandbox, verifies or observes the outcome, and
reports back over the channel the request came in on. Humans sit at two gates — plan
approval and result review — plus an escalation path when the agent gets stuck.

```mermaid
flowchart LR
  G[Goal<br/>CLI · channel] --> P[Plan<br/>decompose]
  P --> A{Policy gate<br/>approve?}
  A -->|approved| D[Dispatch to executor<br/>brain inside sandbox]
  A -->|deny / escalate| H[Human]
  D --> V[Verify · observe]
  V --> R[Result over channel]
  R --> H2[Human review]
```

The pieces that make this safe to leave running:

- **Composed brain, pluggable executor.** The executor seam is `(harness, model) → result`.
  Claude Code and Antigravity bundle harness + model; a local Ollama model supplies
  the harness. The agent routes across them by quota, sensitivity, and cost.
- **Verification is the definition of done.** Unattended, the agent's only ground truth is
  a machine-checkable gate. For the coding reference build that gate is tests + build +
  lint + supply-chain scans; nothing is "done" until it's green.
- **Containment.** Rootless Podman with a tiered runtime (`runc` → gVisor → Kata/Firecracker)
  and a default-deny egress allowlist. [`armor`](https://github.com/tkdtaylor/armor) guards
  the web-ingestion and tool-call path.
- **No unattended self-modification.** The agent reads its own repo but never autonomously
  edits its own gate, escalation path, or control plane. Self-improvement happens through
  reviewable, sandboxed skills — not core edits.

Deeper detail: [architecture overview](docs/architecture/overview.md),
[diagrams](docs/architecture/diagrams.md), and the [spec](docs/spec/SPEC.md).

## The building blocks

The Secure Agent Ecosystem ships its security as small, standalone blocks rather than one
framework. agent-builder composes these over their published contracts — each block's own
`## Scope` section is the authoritative statement of what it owns.

| Block | What it does | In agent-builder |
|---|---|---|
| [exec-sandbox](https://github.com/tkdtaylor/exec-sandbox) | OS execution isolation — tiered runtime, resource limits, default-deny egress proxy | ✅ default run backend |
| [vault](https://github.com/tkdtaylor/vault) | JIT zero-knowledge secret store; secrets resolve to single-use handles the agent never sees | ✅ git/GitHub token brokering |
| [policy-engine](https://github.com/tkdtaylor/policy-engine) | Out-of-process authorization (OPA/Rego + Cedar); risk→tier scoring, `require_approval` gate | ✅ opt-in gate before dispatch |
| [audit-trail](https://github.com/tkdtaylor/audit-trail) | Tamper-evident, hash-chained log; signed checkpoints, Rekor anchoring | ✅ emit + verify |
| [armor](https://github.com/tkdtaylor/armor) | LLM-guard on the web-ingestion + tool-call path — injection / jailbreak / exfil detection | ✅ fail-closed ingestion guard |
| [dep-scan](https://github.com/tkdtaylor/dep-scan) | Supply-chain CVE scan of dependencies | ✅ blocking step in the gate |
| [code-scanner](https://github.com/tkdtaylor/code-scanner) | Malware scan of code and skills before they run | ✅ blocking step in the gate |
| [memory-guard](https://github.com/tkdtaylor/memory-guard) | Memory-I/O gate against poisoning | ✅ durable PlanStore (read/write/delete gate) |
| [agent-mesh](https://github.com/tkdtaylor/agent-mesh) | Signed inter-agent envelopes with replay prevention | ✅ wire-compatible envelope signing/verification |

The [roadmap](docs/plans/roadmap.md) is the source of truth for exactly what is wired and
at what verification level.

## Running it

Four entry points, from simplest to most capable:

**`ask`: single-shot answer.** No worktree, no gate, no branch. This is the [quick start](#quick-start) above.

**`orchestrate`: general goal-intake front door.** Reads goals from a channel, decomposes each into a plan, gates the plan and every worker on a policy decision, and dispatches one worker per approved sub-goal, reporting back over the same channel. Supported channels include local stdin and Telegram. One message per line:

```
build a CLI that prints the current git branch
status                     # fleet-wide status
confirm goal-1             # confirm intake clarification when ready
approve goal-1             # approve a plan awaiting operator approval
approve goal-1 goal-1-0    # approve a sub-goal awaiting policy approval
cancel goal-1              # cancel a goal
```

**`daemon`: long-lived background scheduler and control plane.** Runs `orchestrate` continuously in the background, acquiring a single-instance lock file (`AGENT_BUILDER_DAEMON_LOCK`). It rehydrates in-flight runs at startup via `AGENT_BUILDER_RUN_STORE_DIR`, backs durable plans via `AGENT_BUILDER_PLAN_STORE_DIR`, and executes scheduled goals declared in `AGENT_BUILDER_SCHEDULE_PATH` (interval or daily schedules) through the unified intake channel without parallel dispatch drift.

**`run`: one unattended coding task.** Picks one ready task from a target repo, sandboxes it, runs a composed executor (Claude, Antigravity, or Ollama), passes it through the verification gate, and opens a PR on success (escalates on fail). You review and merge, then run again for the next task.

Both `orchestrate` and `run` need the operator prerequisites: rootless Podman plus a runtime, the gate toolchain, `git`/`gh` authenticated, and a brain credential (none needed for a local-only registry, see [Running it offline](#running-it-offline)) plus environment configuration. The **[operator guide](docs/operating.md)** walks through setup end to end; [configuration.md](docs/spec/configuration.md) is the exhaustive environment reference.

Other subcommands: `agent-builder version`, `agent-builder verify <repo>` (run just the gate against a checkout), and `agent-builder verify-checkpoint` (verify a signed audit checkpoint).

### Built-in recipes and skills

Governed skills in `internal/skill` select execution recipes in `internal/recipe` per sub-goal:

- `coding-agent`: autonomous repository implementation verified by the full machine-checkable gate and published via branch/PR.
- `docs-fix`: focused documentation updates and drift corrections verified with documentation validation.
- `agent-builder-worker`: internal worker tasks running across subsystem boundaries.
- `general-task`: non-coding artifact tasks powered by `CompleterExecutor`, verified by `OutputArtifactGate` (requiring non-empty output artifacts at `0600`), and published through `ArtifactResultSink` without git or GitHub dependencies.

### General-purpose agent capabilities

Tasks 164 through 184 completed foundational general-purpose capabilities:

- Durable run journal (`RunStore`, `internal/runstore`) persisting goal, plan, attempt states, and pending approvals across restarts.
- Sustained autonomy retry loop (`RunToCompletion`) with bounded retry budgets folding terminal sub-goal failure feedback into subsequent attempts.
- Durable cross-session memory (`internal/memoryguard` `DurableStore` and `PlanStore`) backed by read, write, and delete gates.
- Always-on background daemon (`agent-builder daemon`) and interval/daily job scheduling (`AGENT_BUILDER_SCHEDULE_PATH`).
- Governed skill registry (`internal/skill`) selecting recipes by capability.
- Non-coding task execution via the `general-task` recipe and `CompleterExecutor`.

Future extensions remaining on the forward roadmap:

- Dynamic external skill file loading from disk or repository packages.
- Multi-turn non-coding tool loops and autonomous skill authoring.
- Multi-channel notification routing and broader live Telegram verification.


## Running it offline

agent-builder runs with no network at all, using a local Ollama model as the brain. This
is the `local-ollama` registry entry on the `ollama-native` harness: direct HTTP to
Ollama's `/api/chat`, no translation proxy, no cloud credential.

### Prepare while you still have a connection

```bash
ollama pull qwen3:8b          # the model proven to emit parseable tool_calls
go mod download               # warm the module cache
go install github.com/golangci/golangci-lint/v2/cmd/golangci-lint@latest
go install github.com/google/osv-scanner/v2/cmd/osv-scanner@latest
osv-scanner scan source --download-offline-databases --offline-vulnerabilities ./go.mod

scripts/offline-prep.sh       # sets up and then verifies everything below
```

`scripts/offline-prep.sh` is the one command that matters. It starts a local GOPROXY served
out of your Go module cache, writes a gitignored `.dep-scan.toml` pointing at it, and then
checks every gate tool, model, and cache. It exits non-zero and names what to fix while you
still have a connection. Re-run it after a reboot to restart the proxy, `--check` to verify
without changing anything, `--stop` to shut the proxy down.

Two scanners must also be on `PATH`, since a missing gate tool is a **failure**, not a skip:
`code-scanner` (a stdlib-only Python script; install it as a wrapper that execs the real
file, because it resolves its bundled offline semgrep rules relative to `__file__` and a
symlink makes it fall back to the networked `--config auto`) and `semgrep` (install in its
own venv rather than a shared conda base, which it will happily downgrade).

Podman plus a runtime (`runc` or `runsc`) is needed only if you want containment; the local
dev loop below does not use it.

### Configure a local-only registry

```bash
export AGENT_BUILDER_REGISTRY_LOCAL_OLLAMA_ENABLED=true
export AGENT_BUILDER_REGISTRY_LOCAL_OLLAMA_HARNESS=ollama-native
export AGENT_BUILDER_REGISTRY_LOCAL_OLLAMA_ENDPOINT=http://localhost:11434
export AGENT_BUILDER_REGISTRY_LOCAL_OLLAMA_MODEL=qwen3:8b
export AGENT_BUILDER_REGISTRY_LOCAL_OLLAMA_CAPABILITY_TIER=1
export AGENT_BUILDER_REGISTRY_LOCAL_OLLAMA_COST_WEIGHT=1
```

When every enabled entry is local, no `ANTHROPIC_API_KEY` or `CLAUDE_CODE_OAUTH_TOKEN` is
required and the CLI starts without cloud credentials. Start the model server with `ollama
serve`, then:

```bash
go run ./cmd/agent-builder ask --entry local-ollama "what does the verification gate check?"
```

`orchestrate` also works offline with `AGENT_BUILDER_PLANNER=llm` using an Ollama-native entry. Online, both `claude-cli` (`claude -p`) and `antigravity-cli` (`agy --print`) support single-shot `Completer` planning and answers alongside `ollama-native`; unsupported or deprecated harnesses (`codex-cli`, `gemini-cli`) fail closed with `ErrSingleShotUnsupported`.

### The offline dev loop

Both the fitness suite and the full seven-step verification gate run with no network:

```bash
GOFLAGS=-mod=mod GOPROXY=off make check                        # lint + test + 16 fitness checks
GOFLAGS=-mod=mod GOPROXY=off go run ./cmd/agent-builder verify .   # the gate itself
```

### How the scanners reach green offline

Two gate steps look like they need the internet. Neither does, once prepared.

**`dep-scan`** resolves package metadata against `proxy.golang.org`. The trick is that Go's
module cache download directory already uses the exact layout the GOPROXY protocol serves,
so a static file server over it is a valid proxy. `offline-prep.sh` starts one on
`127.0.0.1:18080` and points `.dep-scan.toml` at it. The checks that genuinely need a live
registry (vulnerability lookup, sumdb, maintainer changes, provenance) are turned off there.

**`code-scanner`** runs whichever of `osv-scanner`, `semgrep`, and `dep-scan` it finds on
`PATH`, and fails closed only if none are available. Vulnerability coverage moves to
osv-scanner's cached offline database, so disabling dep-scan's networked lookup does not
leave you unscanned. Semgrep uses its pinned bundled ruleset, which never touches the
registry.

### What still does not work offline

| Blocked | Why |
|---|---|
| `claude-oauth`, `antigravity` entries | Cloud brains; both need the network. |
| `gh pr create`, `git push` to a remote | An unattended `run` still produces a branch and commit, then stops at publication. |
| A dependency not already in your module cache | The local proxy can only serve what you fetched before you left. Run `go mod download` in any target repo first. |
| The containerized `run` path | `containment/execution-box/egress.allowlist` is a default-deny list of external hostnames (`proxy.golang.org:443` and friends) with no loopback entry, so in-box `dep-scan` has no route to a proxy on the host. The host-side gate is verified offline; the in-box gate is not. |

### Using the Claude CLI with a local model

There is a path for this, and it is worth knowing why it is not the recommended one. The
`local-qwen` entry points the Claude Code CLI at a LiteLLM translation proxy in front of
Ollama, via `ANTHROPIC_BASE_URL` plus a placeholder `ANTHROPIC_AUTH_TOKEN` (the CLI
validates `ANTHROPIC_API_KEY` as a real credential and rejects a placeholder; the auth-token
variable is passed through to the endpoint). The plumbing is proven live: the CLI
authenticates through the proxy and returns clean completions.

As a coding executor it never reached branch-plus-gate. Routed through LiteLLM's
`ollama_chat/` prefix, `qwen3:8b` does round-trip structured `tool_use`, but its agentic
completion at 8B is marginal. `qwen2.5-coder:7b` emits bare JSON with no `<tool_call>`
wrapper, so Ollama never parses tool calls at all, despite producing correct code.

The native `ollama-native` harness (ADR 051) supersedes that path and did reach the goal:
`qwen3:8b` produced a branch with all seven gate steps green, no Claude CLI and no LiteLLM
in the loop. Prefer `local-ollama`. Setup detail for both is in
[operating.md](docs/operating.md#driving-local-models-through-the-translation-proxy) and
[configuration.md](docs/spec/configuration.md).

## Develop locally

```bash
go test ./...                 # tests
go build ./...                # compile
make check                    # the verification gate: lint + test + fitness
go run ./cmd/agent-builder version
```

Contributing runs through a test-spec-first, one-task-one-branch workflow. Read
[AGENTS.md](AGENTS.md) (the canonical, harness-neutral briefing) and
[CONTRIBUTING.md](CONTRIBUTING.md) before starting; tasks and their specs live under
[docs/tasks/](docs/tasks/).

## Tech stack

Go 1.26 — CLI and container orchestration over provider CLIs and rootless Podman. See
[tech-stack.md](docs/architecture/tech-stack.md).

## Sponsorship

agent-builder is independent, open-source security tooling. If it saves you time or risk, [sponsoring its development](https://github.com/sponsors/tkdtaylor) is the most direct way to keep it maintained.

## Enterprise support

Commercial support, integration help, and SLAs are available. Apache-2.0 means you can build on agent-builder freely; paid support is a partner if you want one, never a requirement. Contact [tools@taylorguard.me](mailto:tools@taylorguard.me).

## License

[Apache License 2.0](LICENSE) — consistent with the other blocks in the Secure Agent
Ecosystem. See [NOTICE](NOTICE) for attribution and disclaimers, and
[CONTRIBUTING.md](CONTRIBUTING.md) for the inbound=outbound / DCO contribution terms.
