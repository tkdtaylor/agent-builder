# Architecture Diagrams

**Project:** agent-builder
**Last updated:** 2026-10-31 (task 184)

C4-structured Mermaid diagrams covering the system at three progressively detailed levels (Context → Container → Component), plus the runtime sequence flows that show how those pieces collaborate. See [overview.md](overview.md) for prose context, [decisions/](decisions/) for the ADRs referenced here, and [`../spec/architecture.md`](../spec/architecture.md) for the structured element catalog these diagrams render.

These diagrams are part of the **authoritative spec** for this project. They are not just documentation about the code — they are a source-of-truth statement of how components are arranged and how data flows. Code changes that contradict a diagram either invalidate the change or invalidate the diagram; one must be updated to match the other in the same commit.

GitHub and most IDE markdown previewers render Mermaid natively — no build step required. Mermaid's `C4Context`, `C4Container`, `C4Component`, `C4Deployment`, and `C4Dynamic` blocks render as proper C4 diagrams.

> **Scaling rule.** Trivial systems (single container, no integrations) can collapse Container and Component into one section, or skip Container entirely. Large systems may split Component into one diagram per container (3a, 3b, …). The C4 levels are the *grammar* — use as many as the system actually needs. Per-flow runtime sequences (Section 4+) always belong here regardless of size.

---

## 1. System Context — who uses it and what it touches

```mermaid
C4Context
    title System Context for agent-builder

    Person(user, "User", "Hands the agent a goal and reviews its results over the channel")
    System(system, "agent-builder", "Security-first general autonomous agent: runs a composed brain inside the secure-agent envelope, routed across multiple LLMs. The first reference build is an autonomous coding agent behind a verification gate")
    System_Ext(channel, "Channel / gateway", "Inbound goals + outbound results/escalations: env/stdin (default) or Telegram (opt-in)")
    System_Ext(claudeCLI, "Claude Code CLI", "Cloud brain — executor harness/model subprocess")
    System_Ext(agyCLI, "Antigravity (agy) CLI", "Cloud brain — multi-model harness (Gemini/Claude/GPT-OSS); successor to the deprecated gemini CLI")
    System_Ext(ollamaLocal, "local Ollama", "Local brain — native ollama-native harness (e.g. qwen3:8b), quota-free backstop")
    System_Ext(podman, "rootless Podman", "Execution-box containment substrate, driven by containment/execution-box/run.sh")
    System_Ext(execSandbox, "exec-sandbox block", "Tiered-isolation contained-command runner block (github.com/tkdtaylor/exec-sandbox); default run backend when AGENT_BUILDER_EXEC_SANDBOX_BIN is set")
    System_Ext(codeScanner, "code-scanner", "Malware/backdoor scanner used as a blocking gate step")
    System_Ext(armorTool, "armor", "External LLM guard for the web-ingestion + tool-call path")
    System_Ext(vaultBlock, "vault block", "Opt-in token-brokering daemon (github.com/tkdtaylor/vault); holds publication tokens, returns opaque handles")
    System_Ext(policyBlock, "policy-engine block", "Opt-in AuthZEN authorization daemon (github.com/tkdtaylor/policy-engine); decides run-task before the box starts")
    System_Ext(auditTrail, "audit-trail block", "Hash-chained append-only forensic log block (github.com/tkdtaylor/audit-trail); invoked over CLI by audit.BlockSink")
    System_Ext(memoryGuard, "memory-guard block", "Opt-in memory protection daemon (github.com/tkdtaylor/memory-guard); validates write/read and verifies delete over Unix socket")
    System_Ext(agentMesh, "agent-mesh", "Opt-in cross-agent secure message fabric (github.com/tkdtaylor/agent-mesh); interop via secure channel envelope")
    System_Ext(gitCLI, "git", "Version-control CLI used to push verified branches")
    System_Ext(ghCLI, "GitHub CLI", "CLI used to look up or create PR artifacts")

    Rel(user, channel, "Sends goals / reads results")
    Rel(channel, system, "Delivers goals, returns results + escalations")
    Rel(system, claudeCLI, "Routes to (brain)", "process PATH")
    Rel(system, agyCLI, "Routes to (brain)", "process PATH")
    Rel(system, ollamaLocal, "Routes to (brain)", "HTTP localhost:11434")
    Rel(system, podman, "Runs", "execution-box/run.sh")
    Rel(system, execSandbox, "Runs (default backend)", "process PATH")
    Rel(system, codeScanner, "Runs", "process PATH")
    Rel(system, armorTool, "Guards ingestion", "JSON over process")
    Rel(system, vaultBlock, "Brokers tokens (opt-in)", "Unix socket")
    Rel(system, policyBlock, "Decides run-task (opt-in)", "Unix socket")
    Rel(system, auditTrail, "Emits + verifies chain", "process PATH")
    Rel(system, memoryGuard, "Gates memory reads/writes (opt-in)", "Unix socket")
    Rel(system, agentMesh, "Exchanges messages (opt-in)", "envelope")
    Rel(system, gitCLI, "Runs", "git push")
    Rel(system, ghCLI, "Runs", "gh pr")
```

---

## 2. Containers — deployable units inside the system

```mermaid
C4Container
    title Container view of agent-builder

    Person(operator, "Operator", "Starts and observes autonomous builder runs")

    System_Boundary(boundary, "agent-builder") {
        Container(cli, "agent-builder CLI", "Go", "Entrypoint process; run (coding) + orchestrate (general goal intake) + daemon subcommands")
        Container(channelAdapter, "channel adapter", "Go", "MessageSource (inbound goals) + Reporter (outbound results/escalations); env/stdin default, Telegram opt-in")
        Container(router, "multi-LLM router + registry", "Go", "Selects a brain entry by capability/cost/quota; constructs the harness executor (Claude · agy · ollama-native)")
        Container(execBox, "execution-box profile", "Rootless Podman / OCI image + selectable OCI runtime", "Product containment artifact for one target repo worktree plus mounted Gate tools")
        Container(egressSidecar, "execution-box egress sidecar", "Rootless Podman / nftables", "Trusted default-deny egress filter for the execution-box pod namespace")
    }

    System_Ext(claudeCLI, "Claude Code CLI", "Cloud brain harness")
    System_Ext(agyCLI, "Antigravity (agy) CLI", "Cloud brain harness (multi-model; successor to deprecated gemini)")
    System_Ext(ollamaLocal, "local Ollama", "Local brain harness")
    System_Ext(execSandbox, "exec-sandbox block", "Default contained-command run backend binary (opt-in via AGENT_BUILDER_EXEC_SANDBOX_BIN)")
    System_Ext(vaultBlock, "vault block", "Opt-in token-brokering daemon")
    System_Ext(policyBlock, "policy-engine block", "Opt-in AuthZEN authorization daemon")
    System_Ext(auditTrail, "audit-trail block", "Hash-chained forensic log block")
    System_Ext(memoryGuard, "memory-guard block", "Opt-in memory protection daemon")
    System_Ext(agentMesh, "agent-mesh", "Opt-in cross-agent secure message fabric")

    Rel(operator, cli, "Runs")
    Rel(cli, channelAdapter, "Receives goals / returns results")
    Rel(cli, router, "Selects + builds brain executor")
    Rel(router, claudeCLI, "Routes to", "process")
    Rel(router, agyCLI, "Routes to", "process")
    Rel(router, ollamaLocal, "Routes to", "HTTP")
    Rel(operator, execBox, "Runs probe")
    Rel(execBox, egressSidecar, "Starts before workload")
    Rel(cli, execSandbox, "Runs (default backend)", "process")
    Rel(cli, vaultBlock, "Brokers tokens (opt-in)", "Unix socket")
    Rel(cli, policyBlock, "Decides run-task (opt-in)", "Unix socket")
    Rel(cli, auditTrail, "Emits + verifies chain", "process")
    Rel(cli, memoryGuard, "Gates memory reads/writes (opt-in)", "Unix socket")
    Rel(cli, agentMesh, "Exchanges messages (opt-in)", "envelope")
```

> The exec-sandbox, vault, policy-engine, and audit-trail blocks are external Systems (Section 2 of the catalog), not containers inside the agent-builder boundary. They are drawn here because they are deployable units the CLI starts/invokes at runtime, but they are owned and versioned independently — agent-builder holds only the typed client/adapter for each.

---

## 3. Components — modules inside the main container

```mermaid
C4Component
    title Component view of agent-builder CLI

    System_Ext(codeScanner, "code-scanner", "Malware/backdoor scanner CLI")
    System_Ext(claudeCLI, "Claude Code CLI", "Cloud executor harness/model subprocess")
    System_Ext(execBoxLauncher, "execution-box launcher", "containment/execution-box/run.sh — rootless Podman + selectable OCI runtime")
    System_Ext(execSandboxBlock, "exec-sandbox block", "Tiered-isolation contained-command runner block binary")
    System_Ext(armorTool, "armor", "External LLM guard process/service")
    System_Ext(vaultBlock, "vault block", "Token-brokering daemon (Unix socket)")
    System_Ext(policyBlock, "policy-engine block", "AuthZEN authorization daemon (Unix socket)")
    System_Ext(memoryGuardBlock, "memory-guard block", "Memory protection daemon (Unix socket)")
    System_Ext(gitCLI, "git", "Version-control CLI")
    System_Ext(ghCLI, "GitHub CLI", "PR artifact CLI")

    Container_Boundary(boundary, "agent-builder CLI") {
        Component(main, "Main", "cmd/agent-builder", "Entrypoint and process exit handling")
        Component(cli, "Command Surface", "internal/cli", "Flag parsing and run/orchestrate/ask/daemon/version/verify/verify-checkpoint dispatch with exit codes")
        Component(orchestrator, "Tier-1 Orchestrator", "internal/orchestrator", "Goal → Planner plan → policy spawn-plan gate (pause/resume approval) → per-sub-goal spawn-worker gate + self-repo deny → CONCURRENT dispatch via runtime.Run (one goroutine per sub-goal, all start before any completes, best-effort partial failure, race-safe shared audit chain + PlanStore — task 086) → typed PlanResult over Reporter. Itself contained (exec-sandbox, default-deny egress) and emits a fleet-audit chain across both tiers (task 085). Authors no code; no direct executor import (ADR 042/046/050)")
        Component(runtime, "Default Run Wiring", "internal/runtime", "CLI bootstrap that composes configured Phase 0 adapters")
        Component(supervisor, "Supervisor", "internal/supervisor", "Trusted outside-the-box dispatcher, lifecycle logger, run-record writer, and stable seams")
        Component(agentloop, "Agent Loop", "internal/loop", "Inside-the-box pick-attempt-verify cycle plus bounded retry policy")
        Component(ingestion, "Ingestion Boundary", "internal/ingestion", "Typed content/tool-call candidates plus guard/broker release seam")
        Component(armorAdapter, "Armor Guard Adapter", "internal/armor", "External armor invocation adapter for ingestion decisions")
        Component(executorHarness, "Executor Ingestion Harness", "internal/executorharness", "Executor-facing event wrapper that emits broker-reviewed release values")
        Component(executor, "Brain Executors", "internal/executor", "Concrete supervisor.Executor harness adapters — Claude CLI, Antigravity (agy), and native Ollama (plus the deprecated gemini CLI) — each with explicit web/tool policy; built by runtime.buildExecutorForEntry")
        Component(modelRouter, "Model Router", "internal/router", "Capability/cost-first router (ADR 043); Select() picks the cheapest eligible registry entry per dispatch and resolves it to a supervisor.Executor")
        Component(executorRegistry, "Executor Registry", "internal/registry", "In-process catalog of executor entries + env-var loader (LoadFromEnv); holds SecretRef, never a secret")
        Component(sandbox, "exec-sandbox Run Adapter", "internal/sandbox", "Typed contained-command seam and test fake")
        Component(podmanAdapter, "Podman Adapter", "internal/sandbox/podman", "Concrete Podman-backed sandbox.Runner via the execution-box launcher")
        Component(execsandboxAdapter, "exec-sandbox Backend Adapter", "internal/sandbox/execsandbox", "Block-backed sandbox.Runner; default backend when AGENT_BUILDER_EXEC_SANDBOX_BIN is set (ADR 035)")
        Component(secrets, "Secret Source", "internal/secrets", "SecretSource seam for token retrieval plus VaultSecretSource broker (vault_source.go)")
        Component(vaultClient, "Vault Client", "internal/vault", "Stdlib-only vault block socket client + daemon lifecycle (opt-in token brokering)")
        Component(policyGate, "Policy Gate", "internal/policy", "Fail-closed AuthZEN decide client + policy-engine daemon lifecycle (opt-in authorization gate)")
        Component(tasksource, "Task Source", "internal/tasksource", "Read-only roadmap/task parser and next-task selector")
        Component(statuswriter, "Task Status Writer", "internal/tasksource", "Constrained task status mutation")
        Component(gate, "Verification Gate", "internal/gate", "Ordered blocking checks with structured Verdicts")
        Component(publisher, "Branch Publisher", "internal/publisher", "Pushes verified branches and records PR artifacts")
        Component(runstore, "Durable Run Journal", "internal/runstore", "Append-only crash-safe run journal with atomic compaction (F-015)")
        Component(skillSystem, "Skill Registry", "internal/skill", "Governed capability manifests and keyword selection layer above recipes (F-016)")
        Component(memoryGuardAdapter, "Memory-Guard Adapter", "internal/memoryguard", "Binary IPC adapter leaf for memory-guard with crash-safe DurableStore (F-012)")
        Component(recipeGeneralTask, "General-Task Recipe", "internal/recipe/generaltask", "Non-coding artifact recipe wiring completer executor, output artifact gate, and artifact result sink")
    }

    Rel(main, cli, "Delegates to cli.Main")
    Rel(cli, runtime, "Dispatches run to the default pipeline")
    Rel(cli, runstore, "Rehydrates in-flight runs in daemon mode")
    Rel(orchestrator, runstore, "Records run attempts and rehydrates in-flight goals")
    Rel(orchestrator, skillSystem, "Selects skill via SelectForGoal before recipe selection")
    Rel(orchestrator, memoryGuardAdapter, "Backs PlanStore with DurableStore[Plan] when configured")
    Rel(memoryGuardAdapter, memoryGuardBlock, "validate_write / validate_read / verify_delete over Unix socket")
    Rel(orchestrator, recipeGeneralTask, "Dispatches non-coding goals via general-task recipe")
    Rel(orchestrator, runtime, "Dispatches one worker per sub-goal via runtime.Run, CONCURRENTLY — one goroutine per sub-goal (task 086); reuse, not reimplement")
    Rel(orchestrator, gate, "Selects recipe per sub-goal (recipe.SelectRecipe)")
    Rel(orchestrator, policyGate, "Decides spawn-plan (plan-level) + per-sub-goal spawn-worker (task 085); self-repo deny is fail-closed before the policy call")
    Rel(runtime, tasksource, "Selects one ready task")
    Rel(runtime, modelRouter, "Resolves RoutingSpec → entry via Select (ADR 043)")
    Rel(modelRouter, executorRegistry, "Selects cheapest eligible entry from catalog")
    Rel(runtime, executorRegistry, "Builds catalog via LoadFromEnv (default Claude entry when empty)")
    Rel(runtime, executor, "Constructs from the selected entry's harness driver")
    Rel(runtime, gate, "Constructs production Gate")
    Rel(runtime, podmanAdapter, "Constructs (fallback backend)")
    Rel(runtime, execsandboxAdapter, "Constructs (default backend when bin set)")
    Rel(runtime, secrets, "Reads tokens through SecretSource seam")
    Rel(runtime, vaultClient, "Starts daemon + resolves token handles (opt-in)")
    Rel(runtime, policyGate, "Calls Decide after vault resolution, before box Create (opt-in)")
    Rel(runtime, agentloop, "Constructs retrying in-box loop")
    Rel(runtime, statuswriter, "Constructs for escalation")
    Rel(runtime, publisher, "Constructs for post-Gate publication")
    Rel(runtime, supervisor, "Starts configured Run")
    Rel(supervisor, sandbox, "Stores Runner / box seam")
    Rel(podmanAdapter, sandbox, "Implements Runner seam")
    Rel(podmanAdapter, execBoxLauncher, "Invokes with worktree + typed limits")
    Rel(execsandboxAdapter, sandbox, "Implements Runner seam")
    Rel(execsandboxAdapter, execSandboxBlock, "Invokes with typed Request → argv")
    Rel(secrets, vaultClient, "VaultSecretSource brokers tokens")
    Rel(vaultClient, vaultBlock, "put / resolve over Unix socket")
    Rel(policyGate, policyBlock, "decide over Unix socket (fail-closed)")
    Rel(supervisor, gate, "Consumes Verdict model / Gate seam")
    Rel(agentloop, supervisor, "Consumes Task / Executor / Gate seams")
    Rel(executor, supervisor, "Implements Executor seam")
    Rel(executor, claudeCLI, "Invokes with task prompt")
    Rel(executor, executorHarness, "Routes Claude-facing web/tool events by policy")
    Rel(agentloop, tasksource, "Picks next task")
    Rel(agentloop, statuswriter, "Marks needs-human after exhausted retries")
    Rel(agentloop, executorHarness, "Uses when executor web/tool events are exposed")
    Rel(executorHarness, ingestion, "Builds candidates and reviews through Broker")
    Rel(executorHarness, armorAdapter, "Constructs armor-backed Guard wiring")
    Rel(ingestion, armorAdapter, "Calls Guard implementation")
    Rel(armorAdapter, armorTool, "Invokes over JSON")
    Rel(agentloop, gate, "Verifies target worktree")
    Rel(tasksource, supervisor, "Uses Task model")
    Rel(gate, codeScanner, "Runs in target worktree")
    Rel(publisher, gitCLI, "Pushes branch")
    Rel(publisher, ghCLI, "Finds or creates PR")
```

**Legend — load-bearing edges and boundaries** (the things you can't read off the boxes). The full contract catalog with ADR citations is the spec's job: see [docs/spec/architecture.md](../spec/architecture.md) §5 *Cross-cutting decisions*.

- **The orchestrator is Tier-1 above the worker stack** — it decomposes a goal, gates the plan on `policy.Decide` (`spawn-plan`, pause-and-resume on `require_approval`), gates each dispatch on a per-sub-goal `spawn-worker` decision with a fail-closed self-repo deny (task 085 / ADR 050; static half is fitness F-013), and dispatches one worker per sub-goal by **reusing** `runtime.Run`. It is itself **contained** (exec-sandbox profile, default-deny egress — L2 run-record posture; L6 live enforcement operator-deferred) and emits a **fleet-audit chain** spanning both tiers. It authors no code and has **no direct import of `internal/executor`** (the executor is reached only transitively through `runtime`, for the dispatched worker — `make fitness-orchestrator-no-executor`).
- **Supervisor is trusted and dumb** — it creates one box, runs one in-box loop, and tears down exactly once; no executor/LLM/web logic enters its graph.
- **Two run backends behind one `sandbox.Runner` seam** — `execsandbox.Runner` (default when `AGENT_BUILDER_EXEC_SANDBOX_BIN` is set) else `podman.Runner`; the retired `srt` backend is out-of-graph, not in the pipeline.
- **Policy decides before the box exists** — `decide` runs **after** vault resolution and **before** `sandboxBox.Create`; `deny`/`require_approval` means the box never starts.
- **Vault, policy, and audit are stdlib-only leaves** — one-way dependencies (`runtime`/`secrets` → `vault`, `runtime` → `policy`, supervisor → `audit.Sink` interface only); raw tokens never enter the RunRequest.
- **Ingestion is fail-closed** — attacker-reachable web/tool candidates pass an allow/block/quarantine guard; only broker-reviewed releases reach the executor.
- **Only Gate-verified non-empty branches publish** — the gate is the publication precondition; PR artifacts are recorded with token redaction.

---

## 4. Primary runtime flow

> This is the **coding reference build** recipe (`run`): one task → brain → worktree edit → verify gate → branch + PR. The general goal-intake path (`orchestrate`: goal → clarify → plan → approval → policy-gated dispatch → result over the channel) is Section 5.

```mermaid
sequenceDiagram
    autonumber
    participant Runtime as Default Run Wiring
    participant Vault as vault daemon (opt-in)
    participant Policy as policy-engine daemon (opt-in)
    participant Supervisor
    participant ContainmentBox as Containment Box
    participant AgentLoop as Agent Loop
    participant TaskSource as Task Source
    participant Executor
    participant EscalationHook as Escalation Hook
    participant Gate as Verification Gate
    participant Publisher as Branch Publisher
    participant RunRecord as RunRecord NDJSON
    participant AuditChain as audit.BlockSink → audit-trail block
    participant StatusWriter as Task Status Writer
    participant Roadmap as docs/plans/roadmap.md
    participant Tasks as docs/tasks/*.md

    Runtime->>TaskSource: Next()
    TaskSource->>Roadmap: read
    TaskSource->>Tasks: read task files
    TaskSource-->>Runtime: first ready Task or empty result
    alt no ready task
        Runtime-->>Runtime: print idle and return
    else ready task
        opt AGENT_BUILDER_VAULT_BIN set
            Runtime->>Vault: start daemon + resolve token handles (InjectionMode=proxy)
        end
        opt AGENT_BUILDER_AUDIT_RECORD set
            Runtime-->>Runtime: resolve audit-trail bin + check path writable (fail-fast before dispatch) and construct audit.BlockSink
        end
        opt AGENT_BUILDER_POLICY_BIN set
            Runtime->>Policy: start daemon (serve --socket --allow), decide(agent-builder, run-task, task+egress, risk)
            Note over Runtime,Policy: AFTER vault handle resolution, BEFORE box.Create, fail-closed (any error → deny)
            Policy-->>Runtime: decision + obligations
            opt audit_emit obligation present AND audit sink configured
                Runtime->>AuditChain: emit policy-decision event (decision, reason) — side-effect, does not change routing
            end
            alt deny
                Runtime->>StatusWriter: WriteStatus(Task.ID, needs-human)
                StatusWriter->>Tasks: rewrite status line
                Runtime-->>Runtime: print halted — "policy: decision denied" — and return (box never starts)
            else require_approval
                Runtime->>StatusWriter: WriteStatus(Task.ID, needs-human)
                StatusWriter->>Tasks: rewrite status line
                Runtime-->>Runtime: print halted — "policy: requires human approval" — and return (box never starts, reason distinct from deny)
            else allow
                Runtime-->>Runtime: apply tier_select → Request.Tier and vault_injection_floor → raise InjectionMode (raise-only)
            end
        end
        Runtime->>Supervisor: Run(Task, Box, InBoxLoop, timeout, RunRecord)
    end
    Supervisor->>ContainmentBox: Create(Task)
    ContainmentBox-->>Supervisor: BoxHandle
    Supervisor-->>Supervisor: log box.created
    Supervisor->>RunRecord: open + write run_started
    Supervisor-->>Supervisor: log loop.started
    Supervisor->>RunRecord: write command
    Supervisor->>AgentLoop: RunInside(BoxHandle, Task, RunStreams{+Audit})
    AgentLoop-->>RunRecord: stream stdout/stderr/commands (raw)
    AgentLoop-->>AuditChain: emit typed action events (containment, pick, attempt, verify, publish, finish) — alongside the raw stream, never raw bytes
    AgentLoop-->>AgentLoop: pick configured Task
    loop up to MaxAttempts
        AgentLoop->>Executor: Run(Task)
        Executor-->>AgentLoop: Result{Branch, OK}
        opt Executor OK
            AgentLoop->>Gate: Verify(worktreePath)
            Gate-->>AgentLoop: Verdict
        end
        alt attempt failed and retries remain
            AgentLoop->>EscalationHook: select next Executor
            EscalationHook-->>AgentLoop: Executor
        else Gate passed
            AgentLoop->>Publisher: Publish(Task, branch, remote)
            Publisher-->>AgentLoop: PR URL or ID
            AgentLoop-->>Supervisor: completed with branch + PR evidence
        end
    end
    alt failures exhausted
        AgentLoop->>StatusWriter: WriteStatus(Task.ID, needs-human)
        StatusWriter->>Tasks: rewrite status line
        AgentLoop-->>Supervisor: RetryOutcome{escalated}
    else no ready task
        AgentLoop-->>Supervisor: RetryOutcome{idle}
    end
    Supervisor->>RunRecord: write run_finished + close
    opt audit sink configured
        Supervisor->>AuditChain: Seal() — before teardown, on success and failure (same sink constructed before policy gate)
    end
    Supervisor->>ContainmentBox: Teardown(BoxHandle)
    Supervisor-->>Supervisor: log box.torn_down
```

---

## 5. Orchestrator runtime flow — goal → plan → approval → dispatch

> **Answer route (ADR 060, opt-in via `AGENT_BUILDER_GOAL_ANALYSIS`).** Before this flow, `BeginGoal` runs the `GoalAnalyzer`. A `KindAnswer` goal short-circuits here: it is answered by the single-shot `Answerer` (Completer, brain chosen at the analyzer's emitted `CapabilityTier` → `RoutingSpec.MinCapability`; tier 0 falls back to floor 1 — ADR 061 §4, task 146) and the answer is returned via the `Reporter` — no clarifier, planner, policy gate, approval, or dispatch (read-only inference). It is **multi-turn**: the goal lingers in `StateConversing` and each follow-up `info` is answered with the conversation transcript as context (via `ContinueAnswer`) until `cancel`/EOF. Only `KindCoding` goals proceed through the sequence below.

Tier-1 (`internal/orchestrator`, ADR 042/046). The orchestrator sits **above** the
Section-4 worker flow: each sub-goal it approves is dispatched by invoking
`runtime.Run` (the entire Section-4 sequence) once. The orchestrator authors no code
and reaches the executor only transitively through that dispatch.

**Live binary entry point (task 099).** The orchestrator is reachable from the CLI
via `agent-builder orchestrate`. The subcommand's assembler (`internal/cli`) is the
live wiring that brings this flow onto the binary path:

```mermaid
sequenceDiagram
    autonumber
    participant Main as cmd/agent-builder
    participant CLI as cli orchestrate (assembleOrchestrate)
    participant Worker as worker.LoadSigningKey
    participant Ctrl as runControlLoop (non-blocking, sole MessageSource reader)
    participant Mbox as commandMailboxes (per-goal, keyed by goalID)
    participant Reg as StatusRegistry (mutex-guarded projection)
    participant Goal as goal-actor goroutine (one per goal)
    participant Orch as Orchestrator.Handle / Resume

    Main->>CLI: Main(Args{"orchestrate"})
    CLI->>Worker: LoadSigningKey() — 083 SEC-003 fail-closed
    Note over CLI,Worker: BEFORE any message read — missing AGENT_BUILDER_WORKER_SIGNING_KEY exits non-zero (ErrMissingSigningKey)
    Worker-->>CLI: Ed25519 signing key (or fatal startup error)
    CLI->>CLI: NewPlanStoreFromEnv, ONE ReplayCache per direction (083 SEC-001), StructuredPlanner, ONE shared audit.Sink, PolicyClient, StatusRegistry, worker Semaphore(MAX_WORKERS)
    CLI->>Ctrl: runControlLoop(oc) — admission cap = MAX_GOALS, reads typed MessageSource (ADR 054 §2)
    loop until MessageSource exhausted (ok=false)
        Ctrl->>Ctrl: msg, ok, err := source.Next() — route by Kind
        alt MsgNewGoal
            Ctrl->>Mbox: Create(goalID) — mailbox BEFORE register/start (register-then-start)
            Ctrl->>Reg: Register(goalID, Queued)
            Ctrl->>Reg: SetCancelFunc(goalID, cancel) — per-goal context.WithCancel (ADR 054 §5, task 116)
            Ctrl->>Goal: go actor(goalCtx, goal) — intake decoupled, actor runs under the per-goal cancel ctx
            Goal->>Goal: acquire admission slot (park Queued while fleet at MAX_GOALS)
            Goal->>Orch: Handle(goalCtx, goal) — owns this goalID's lifecycle
            Note over Goal,Orch: Handle transitions Reg Planning→(AwaitingApproval or Dispatching)→Done/Failed, worker semaphore acquired INSIDE per-sub-goal dispatch (fleet-wide cap)
        else MsgStatus
            Ctrl->>Reg: status handler reads registry (handler body = task 114, empty GoalID = fleet)
        else MsgInfo / MsgCancel
            Ctrl->>Mbox: deliver(msg) to addressed goal's mailbox (unknown goalID → graceful "no such goal", no mailbox created)
            Note over Mbox,Goal: actor consumes MsgInfo→apply-info-at-checkpoint (task 115) and MsgCancel→Reg.Cancel(goalID) fires the goal's ctx → workers tear down via run-loop ctx.Done() arm, state→Cancelled, plan consumed (task 116)
        else malformed line
            Ctrl->>Ctrl: ErrMalformedInput → report + continue (never a new-goal, never a panic)
        end
    end
    Ctrl->>Ctrl: WaitGroup.Wait — join all actors, then return
```

Each goal-actor's `Handle`/`Resume` then drives the Tier-1 flow below (M actors run it concurrently, sharing the one audit chain, PlanStore, registry, and worker semaphore):

```mermaid
sequenceDiagram
    autonumber
    participant Channel as Inbound Channel (MessageSource → new-goal)
    participant Orch as Tier-1 Orchestrator (contained: exec-sandbox, default-deny egress)
    participant Planner as StructuredPlanner
    participant Policy as policy-engine (spawn-plan / spawn-worker)
    participant Store as DurableStore[Plan] (memory-guard)
    participant Audit as audit.Sink (fleet chain)
    participant Reporter as Reporter (outbound channel)
    participant Skill as skill.SelectForGoal
    participant Recipe as recipe.SelectRecipe
    participant Runtime as runtime.Run (per sub-goal worker)

    Channel-->>Orch: goal (supervisor.Task, envelope-verified + armor-guarded)
    Orch->>Audit: goal-intake
    alt AGENT_BUILDER_INTAKE=auto
        Orch->>Orch: ConfirmAndPlan(goal)
    else Interactive
        Orch->>Orch: StateClarifying pause
        Orch->>Orch: Clarifier.Clarify(goal)
        Orch->>Reporter: Report(Questions or Ready Prompt)
        Note over Orch: Wait for MsgConfirm (via Mbox → Actor)
        Orch->>Orch: ConfirmAndPlan(goal)
    end
    Orch->>Planner: Plan(goal)
    Planner-->>Orch: Plan{ ordered SubGoals } (>=1)
    Orch->>Policy: Decide(spawn-plan, plan)
    Policy-->>Orch: decision
    Orch->>Audit: plan-decided
    alt allow
        loop each sub-goal: CONCURRENT: one goroutine per sub-goal, joined by WaitGroup (task 086)
            Orch->>Skill: SelectForGoal(spec, registry, fallback)
            Skill-->>Orch: Manifest (RecipeName)
            Orch->>Recipe: SelectRecipe(RecipeName)
            alt recipe found
                Orch->>Orch: self-repo guard (deny if target_repo/sink == own-repo)
                Orch->>Policy: Decide(spawn-worker, recipe + target_repo/sink)
                Policy-->>Orch: decision
                Orch->>Audit: spawn-decided
                alt allow (and not own-repo)
                    Orch->>Runtime: Run(goalCtx, base cfg with RecipeName) — dispatch worker (ctx forwarded, task 116)
                    Note over Orch,Runtime: a cancel of goalCtx fires Supervisor.Run's case <-ctx.Done(): arm → SAME box.Kill/Teardown path as the wall-clock timeout, and the deferred Semaphore.Release frees the permit
                    Runtime-->>Audit: worker events (containment ... finish, same chain)
                    Runtime-->>Orch: nil / error (ErrRunCancelled on cancel)
                else deny / own-repo
                    Orch->>Reporter: Report("Worker spawn denied")
                    Orch-->>Orch: record denied outcome (no dispatch)
                end
            else unknown recipe
                Orch-->>Orch: record failed outcome (no dispatch)
            end
        end
        Note over Orch,Audit: goroutines join (WaitGroup.Wait) — a worker failure is recorded best-effort and never halts siblings, and the shared audit chain + Store serialize writes (race-safe)
        Orch->>Audit: completion (after join — last orchestrator event)
        Orch->>Reporter: Report(RenderPlanResult)
    else require_approval (pause)
        Orch->>Store: Put(plan)
        Orch->>Reporter: Report("Approve? <plan>")
        Note over Orch,Store: dispatch NOTHING, hold plan in durable memory-guard store (DurableStore)
        Channel-->>Orch: Resume(approval) — verified From=operator,To=orchestrator
        alt role mismatch
            Orch-->>Orch: reject (no dispatch, plan stays pending)
        else approved
            Orch->>Store: Get + Delete(goalID)
            Orch->>Runtime: dispatch each sub-goal (spawn-worker gated, as in allow branch)
            Orch->>Reporter: Report(RenderPlanResult)
        end
    else deny
        Orch->>Reporter: Report("Plan denied")
    end
```

**Load-bearing edges:** the `spawn-plan` decision (plan-level) is distinct from the
per-sub-goal `spawn-worker` decision (task 085) and from the worker `run-task` gate — a
dispatched worker is gated twice (spawn-worker + run-task), defense-in-depth. The
**self-repo bright line** denies any worker whose `target_repo`/`sink` is the own-repo
**before** the policy call, fail-closed (ADR 042/050; the static half is fitness check
F-013). The orchestrator itself is **contained** (exec-sandbox, default-deny egress —
L2 run-record posture; L6 live enforcement operator-deferred) and emits its own
**fleet-audit** events (`goal-intake`/`plan-decided`/`spawn-decided`/`completion`) onto
the SAME `audit.Sink` chain its workers write to, so one chain is tamper-evident across
both tiers. `require_approval` is **pause-and-resume**, not a terminal halt; `Resume`
asserts the verified envelope roles (operator → orchestrator) before acting (task 098
SEC-001); dispatch is one `runtime.Run` per sub-goal, run **concurrently** (task 086 /
ADR 042) — one goroutine per sub-goal, all started before any completes, best-effort on
partial failure (a worker failure never halts siblings), outcomes aggregated into a
pre-sized slice by index (deterministic order), and the shared audit chain + `PlanStore`
serialized so `go test -race` is clean.

**Async control plane (task 112 / ADR 054 §1/§3; inbound message protocol task 113 /
ADR 054 §2).** Above this per-goal flow, the `orchestrate` entry point runs a
**non-blocking control loop** that is the sole reader of the typed
`supervisor.MessageSource` (generalized from goal-only `GoalSource` — a NEW seam,
`GoalSource` left intact for the in-box recipe path) and **routes each message by kind**:
`new-goal` creates the goal's command mailbox + registry entry then spawns **one
goal-actor goroutine** (register-then-start, so an `info`/`cancel` arriving at actor
startup is never lost); `status` reads the registry (handler body = task 114);
`info`/`cancel` deliver to the addressed goal's per-goal **command mailbox** (a buffered
`chan supervisor.Message` keyed by goalID), with an unknown goalID answered by a graceful
"no such goal" report — never a panic. A malformed control line (`ErrMalformedInput`) is
reported and skipped, never silently accepted as a goal. M goals run the flow above
concurrently. Two caps compose: `AGENT_BUILDER_MAX_GOALS` is a goal-admission
cap enforced at the loop (excess goals park `Queued` until a live goal terminates), and
`AGENT_BUILDER_MAX_WORKERS` is the **fleet-wide** worker semaphore acquired **inside** the
per-sub-goal dispatch goroutine (`Acquire(1)`→dispatch→deferred `Release(1)`), so total
live workers across all goals never exceeds the bound and no permit leaks on the error
path. The goal-actor projects lifecycle transitions into a goalID-keyed, mutex-guarded
**status registry** (`Queued`→`Planning`→[`AwaitingApproval`]→`Dispatching`→`Done`/`Failed`,
plus per-sub-goal `running`/`done`/`failed`); the registry is a **projection for
observability only**, never the source of control-flow truth (the `PlanStore` is), so a
registry write failure never halts a goal. All user-visible output flows through the one
mutex-guarded Reporter, keeping stdout race-free; the audit chain stays `verify`-clean
across M goals × N workers on the single mutex-guarded `Append`.

**Telegram inbound channel (task 117 / ADR 054 §2).** When `AGENT_BUILDER_INBOUND=telegram`, `assembleOrchestrate` wires `*telegram.Adapter` as the `MessageSource` and `*telegram.ReplyAdapter` as the `Reporter`. `telegram.Adapter` performs the full envelope-verify (Ed25519) + AEAD-decrypt (X25519) + armor pipeline on each Telegram `getUpdates` poll before any kind derivation; `MessageKind`/`GoalID` are derived at the adapter edge from verified plaintext + reply-to identity (never from unverified text). A `new-goal` gets a fresh `tg-<chatID>-<msgID>` goalID (stored in the adapter's `goalIDCache`); a `status`/`info`/`cancel` reply-to message threads the original goalID from the cache so concurrent goals track independently. The env/stdin `MessageSource` remains the default (`AGENT_BUILDER_INBOUND` unset or `env`).

**Telegram inbound auth-mode branch (task 151 / ADR 063).** `AGENT_BUILDER_TELEGRAM_AUTH_MODE` inserts an opt-in sender-ID mode decision into `telegram.Adapter.Next()` **ahead of** the envelope pipeline above. The decision is owned by the `internal/channel/telegram/authz` sub-unit (a stdlib-only leaf on the channel side of the `MessageSource` seam — never imports `internal/supervisor`, so F-003/F-007 are unaffected), which also owns the persisted `0600` JSON approved-sender store. Per update, the branch is: **`envelope` (default, unset ⇒ this)** → the untouched `VerifyAndOpen` → armor path above (sender ID ignored); **`disabled`** → reject before any parse/armor (`channel_disabled` audit); **`allowlist`** → the `authz` store's normalized sender-ID membership gates the update — an approved sender's **plaintext** runs the SAME size-cap + `armor.Guard` + `deriveMessage` pipeline (`plaintext_accepted` audit), an unapproved sender is rejected before armor (`sender_not_approved` audit). Plaintext modes forfeit the envelope's confidentiality/replay protection (ADR 063 Decision 2); armor, size caps, and audit stay load-bearing on every accepted plaintext. **`pairing` (task 152)** extends `allowlist`: an approved sender routes identically, while an **unknown** sender enters an owner-approved in-chat flow — `authz.DecidePairing` gates the `approve <id>`/`deny <id>` grammar on the **owner sender ID first** (before the text is inspected, so a stranger's `approve <own-id>` can never self-approve) and, on the owner's `approve`, adds the target to the same persisted `0600` store so the approval survives a restart. The pairing flow's plaintext "pending" reply to the sender and approve/deny notification to the owner go out over a `PairingNotifier` (`PlaintextNotifier`) — a NEW plaintext outbound edge distinct from the envelope-sealing `ReplyAdapter`, since the unknown sender holds no envelope key. **`open` (task 153)** closes out the branch: it accepts plaintext from **any** sender ID with no store lookup and no owner gate at all — the SAME size-cap + `armor.Guard` + `deriveMessage` pipeline runs as `allowlist`/`pairing` (armor and audit are never bypassed), it is reachable only by the exact literal `"open"` (no case-folding, no whitespace tolerance), and resolving to it makes `orchestrate` assembly print one mandatory `WARNING` line to stderr naming the risk. No new box or edge is introduced for `open` — it is another leaf on the same mode-decision branch. The flow arrow into the orchestrator (`goal (supervisor.Task, envelope-verified + armor-guarded)`) is unchanged — the mode branch only widens *how* an update becomes trusted plaintext, not what the supervisor receives.

**Cancellation teardown (task 116 / ADR 054 §5).** Each goal runs under a per-goal
`context.WithCancel` derived at `routeNewGoal`; its `CancelFunc` lives in the registry.
A `cancel <goalID>` fires that `CancelFunc`, cancelling ONLY that goal's context (no
blast radius). The cancellation threads through `Handle` → `dispatchPlan` →
`runtime.Run` → `Supervisor.Run` to the run-loop `select`, which now has a
`case <-ctx.Done():` arm beside the wall-clock `case <-timer.C:` arm — both run the
**same** `box.Kill`/`Teardown` path (no new teardown mechanism). The cancel handler then
sets `Cancelled`, consumes the plan from the `PlanStore` under the same delete path
`Resume` uses (no double-dispatch on a racing approval), and the deferred
`Semaphore.Release` frees the worker permit (no leak). Partial-teardown failures surface
in the goal report as a leak; the wall-clock timeout remains the backstop. The
status-query handler body (task 114) and apply-info fold (task 115) are live; this leaves
only L6 live-sandbox cancellation operator-deferred.

**Durable run journal, optional (task 168 / ADR 065).** When the orchestrator is
constructed `WithRunStore(runstore.Store)`, two write points and one read/resume point
overlay the flow above without changing it. On the `spawn-plan` allow (inside
`ConfirmAndPlan`, before the approval pause or `dispatchPlan`), it persists a
`runstore.Record{GoalID, Goal, Plan, Status: running}`. Inside each per-sub-goal goroutine
(`dispatchOne`), it records that sub-goal's `AttemptState` as `running` before `o.dispatch`
and updates the SAME entry to `completed`/`failed` after (serialized across goroutines by
an orchestrator mutex). When all sub-goals are completed the goal `Status` flips to
`completed` (dropping it from `ListInFlight`). A fresh process reads the journal with
`RehydrateInFlight(store)` and calls `ResumeFromRecord(ctx, rec)`, which re-drives the
SAME `dispatchSubGoals` path for ONLY the sub-goals with no `completed` attempt (never
double-dispatching a completed one). All journal writes are best-effort and behind an
`o.runStore != nil` guard, so an orchestrator built without `WithRunStore` is byte-for-byte
unchanged. `internal/runstore` stays a leaf (F-015); the orchestrator is its first consumer.

---

## Adding more diagrams

Add additional numbered sections (5., 6., …) for any of:

- **Per-flow sequence diagrams** — error handling, reconnect, batch processing, auth, etc. One per flow that crosses two or more components and matters to operate the system.
- **State machines** — if a subsystem has explicit states with transitions
- **Deployment topology** — `C4Deployment` if the runtime layout (nodes, hosts, regions) is non-obvious
- **Dynamic collaboration** — `C4Dynamic` for showing how containers collaborate during a specific use case

One concept per diagram. If a diagram tries to show both a component layout and a runtime sequence, split it.

---

## Maintaining these diagrams

- **Trigger to update:** any time a new actor, container, or component appears; a boundary moves; an external dependency is added or removed; an ADR changes a diagrammed flow. Keep [`../spec/architecture.md`](../spec/architecture.md) in sync — the catalog and these diagrams describe the same elements.
- **Edit existing over adding new.** Duplicates rot independently. If a diagram has grown unwieldy, split it by extracting a self-contained subflow into its own numbered section.
- **Note ADRs that don't change diagrams.** When an ADR introduces a refactor that preserves the diagrammed runtime shape, add a one-line note here saying so. This prevents future contributors from re-asking "should this have been drawn?"
- **Update the date at the top** when you change anything substantive.
