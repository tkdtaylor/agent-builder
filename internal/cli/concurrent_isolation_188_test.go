package cli

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/tkdtaylor/agent-builder/internal/audit"
	"github.com/tkdtaylor/agent-builder/internal/orchestrator"
	"github.com/tkdtaylor/agent-builder/internal/policy"
	"github.com/tkdtaylor/agent-builder/internal/registry"
	"github.com/tkdtaylor/agent-builder/internal/runstore"
	runtimewiring "github.com/tkdtaylor/agent-builder/internal/runtime"
	"github.com/tkdtaylor/agent-builder/internal/supervisor"
)

func runGit188(t *testing.T, dir string, args ...string) string {
	t.Helper()
	cmd := exec.Command("git", append([]string{"-C", dir}, args...)...)
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("git -C %s %v failed: %v\n%s", dir, args, err, string(out))
	}
	return strings.TrimSpace(string(out))
}

func writeExecutable188(t *testing.T, path, content string) {
	t.Helper()
	if err := os.WriteFile(path, []byte(content), 0o755); err != nil {
		t.Fatalf("write executable %s: %v", path, err)
	}
}

type barrierTracker188 struct {
	target      int32
	active      atomic.Int32
	maxObserved atomic.Int32
	reachedCh   chan struct{}
	reachedOnce sync.Once
}

func newBarrierTracker188(target int32) *barrierTracker188 {
	return &barrierTracker188{
		target:    target,
		reachedCh: make(chan struct{}),
	}
}

func (b *barrierTracker188) enterAndWait(ctx context.Context) {
	cur := b.active.Add(1)
	for {
		prev := b.maxObserved.Load()
		if cur <= prev || b.maxObserved.CompareAndSwap(prev, cur) {
			break
		}
	}
	if cur >= b.target {
		b.reachedOnce.Do(func() { close(b.reachedCh) })
	}
	select {
	case <-b.reachedCh:
	case <-time.After(5 * time.Second):
	case <-ctx.Done():
	}
	time.Sleep(20 * time.Millisecond)
	b.active.Add(-1)
}

type gitBranchCodingExecutor188 struct {
	worktree string
	barrier  *barrierTracker188
}

func (e gitBranchCodingExecutor188) Run(ctx context.Context, task supervisor.Task) (supervisor.Result, error) {
	e.barrier.enterAndWait(ctx)

	branch := "branch-" + strings.ReplaceAll(task.ID, "/", "-")
	if out, err := exec.CommandContext(ctx, "git", "-C", e.worktree, "checkout", "-b", branch).CombinedOutput(); err != nil {
		return supervisor.Result{}, fmt.Errorf("git checkout -b %s: %w (%s)", branch, err, string(out))
	}
	if out, err := exec.CommandContext(ctx, "git", "-C", e.worktree, "config", "user.email", "worker@example.com").CombinedOutput(); err != nil {
		return supervisor.Result{}, fmt.Errorf("git config email: %w (%s)", err, string(out))
	}
	if out, err := exec.CommandContext(ctx, "git", "-C", e.worktree, "config", "user.name", "Worker").CombinedOutput(); err != nil {
		return supervisor.Result{}, fmt.Errorf("git config name: %w (%s)", err, string(out))
	}

	safeName := strings.NewReplacer("-", "_", "/", "_").Replace(task.ID)
	goFile := filepath.Join(e.worktree, "sub_"+safeName+".go")
	code := fmt.Sprintf("package tc188\n\nfunc Sub_%s() string {\n\treturn %q\n}\n", safeName, task.Spec)
	if err := os.WriteFile(goFile, []byte(code), 0o600); err != nil {
		return supervisor.Result{}, err
	}
	if out, err := exec.CommandContext(ctx, "git", "-C", e.worktree, "add", "-A").CombinedOutput(); err != nil {
		return supervisor.Result{}, fmt.Errorf("git add: %w (%s)", err, string(out))
	}
	if out, err := exec.CommandContext(ctx, "git", "-C", e.worktree, "commit", "-m", "implement "+task.ID).CombinedOutput(); err != nil {
		return supervisor.Result{}, fmt.Errorf("git commit: %w (%s)", err, string(out))
	}
	return supervisor.Result{Branch: branch, OK: true}, nil
}

type barrierCompleter188 struct {
	barrier *barrierTracker188
}

func (c barrierCompleter188) Complete(ctx context.Context, _ registry.RegistryEntry, prompt string) (string, error) {
	c.barrier.enterAndWait(ctx)
	return "Result artifact for: " + prompt + "\n", nil
}

// TC-188-01: Concurrent coding and general-task sub-goals execute in distinct
// isolated worktrees with zero .git/index.lock or result.md collisions, push
// verified branches to the bare remote, and remove all ephemeral worktrees on
// completion.
func TestTC188_01_ConcurrentCodingAndGeneralTaskSubGoalsExecuteInDistinctWorktrees(t *testing.T) {
	bareRemote := filepath.Join(t.TempDir(), "remote.git")
	if out, err := exec.Command("git", "init", "--bare", bareRemote).CombinedOutput(); err != nil {
		t.Fatalf("git init --bare: %v\n%s", err, string(out))
	}

	baseWorktree := filepath.Join(t.TempDir(), "base-repo")
	if err := os.MkdirAll(baseWorktree, 0o755); err != nil {
		t.Fatalf("mkdir base repo: %v", err)
	}
	runGit188(t, baseWorktree, "init")
	runGit188(t, baseWorktree, "config", "user.email", "seed@example.com")
	runGit188(t, baseWorktree, "config", "user.name", "Seed")

	if err := os.WriteFile(filepath.Join(baseWorktree, "go.mod"), []byte("module example.com/tc188\n\ngo 1.22\n"), 0o600); err != nil {
		t.Fatalf("write go.mod: %v", err)
	}
	if err := os.WriteFile(filepath.Join(baseWorktree, "base.go"), []byte("package tc188\n\nfunc Base() int {\n\treturn 1\n}\n"), 0o600); err != nil {
		t.Fatalf("write base.go: %v", err)
	}
	runGit188(t, baseWorktree, "add", "-A")
	runGit188(t, baseWorktree, "commit", "-m", "seed repo")
	runGit188(t, baseWorktree, "remote", "add", "origin", bareRemote)

	shimDir := t.TempDir()
	writeExecutable188(t, filepath.Join(shimDir, "golangci-lint"), "#!/bin/sh\nexit 0\n")
	writeExecutable188(t, filepath.Join(shimDir, "dep-scan"), "#!/bin/sh\nexit 0\n")
	writeExecutable188(t, filepath.Join(shimDir, "code-scanner"), "#!/bin/sh\nexit 0\n")
	ghShim := filepath.Join(shimDir, "gh")
	writeExecutable188(t, ghShim, "#!/bin/sh\nif [ \"$1\" = \"pr\" ] && [ \"$2\" = \"view\" ]; then\n  exit 1\nfi\necho \"https://example.invalid/pull/188\"\nexit 0\n")
	launcherPath := filepath.Join(shimDir, "fake-launcher.sh")
	writeExecutable188(t, launcherPath, "#!/bin/sh\nexit 0\n")

	t.Setenv("PATH", shimDir+string(os.PathListSeparator)+os.Getenv("PATH"))
	t.Setenv(runtimewiring.EnvTaskRoot, t.TempDir())
	t.Setenv(runtimewiring.EnvWorktree, baseWorktree)
	t.Setenv(runtimewiring.EnvPublishRemote, bareRemote)
	t.Setenv(runtimewiring.EnvGitHubCLI, ghShim)
	t.Setenv(runtimewiring.EnvExecBoxLauncher, launcherPath)
	t.Setenv(runtimewiring.EnvRunTimeout, "30s")
	t.Setenv(runtimewiring.EnvMaxAttempts, "1")
	t.Setenv("ANTHROPIC_API_KEY", "test-key-188")
	t.Setenv(EnvIntake, "auto")
	t.Setenv(EnvRequireApproval, "false")

	barrier := newBarrierTracker188(4)
	var recordedMu sync.Mutex
	recordedWorktrees := make(map[string]string)

	origRunWorker := runWorker
	runWorker = func(ctx context.Context, cfg runtimewiring.Config, stdout io.Writer) error {
		taskID := ""
		if cfg.DispatchedTask != nil {
			taskID = cfg.DispatchedTask.ID
		}
		recordedMu.Lock()
		recordedWorktrees[taskID] = cfg.Worktree
		recordedMu.Unlock()

		if cfg.RecipeName == "general-task" {
			cfg.Completer = barrierCompleter188{barrier: barrier}
		} else {
			cfg.Executor = gitBranchCodingExecutor188{worktree: cfg.Worktree, barrier: barrier}
		}
		return origRunWorker(ctx, cfg, stdout)
	}
	t.Cleanup(func() { runWorker = origRunWorker })

	goal := supervisor.Task{
		ID: "g188",
		Spec: strings.Join([]string{
			"coding-agent: implement feature alpha",
			"coding-agent: implement feature beta",
			"coding-agent: implement feature gamma",
			"general-task: summarize architecture notes",
			"general-task: draft release checklist",
		}, "\n"),
	}

	pol := &perActionPolicy{
		spawnPlan:   policy.DecisionAllow,
		spawnWorker: map[string]policy.Decision{},
	}
	oc, cleanup, err := assembleOrchestrate(
		Config{Stdout: discard(), Stderr: discard()},
		assembleOverrides{
			policyClient:    pol,
			planner:         orchestrator.NewStructuredPlanner("coding-agent", "general-task"),
			source:          &stubGoalSource{goals: []supervisor.Task{goal}},
			signingKey:      testSigningKey(t),
			maxWorkers:      4,
			goalMaxAttempts: 1,
		},
	)
	if err != nil {
		t.Fatalf("assembleOrchestrate: %v", err)
	}
	defer cleanup()

	if err := runControlLoop(context.Background(), oc); err != nil {
		t.Fatalf("runControlLoop: %v", err)
	}

	if got := barrier.maxObserved.Load(); got < 4 {
		t.Fatalf("peak overlapping workers = %d, want >= 4 (MAX_WORKERS=4 overlap)", got)
	}

	recordedMu.Lock()
	defer recordedMu.Unlock()
	if len(recordedWorktrees) != 5 {
		t.Fatalf("recorded sub-goal worktrees = %d, want 5: %v", len(recordedWorktrees), recordedWorktrees)
	}

	distinct := make(map[string]bool, 5)
	for taskID, wt := range recordedWorktrees {
		if wt == "" {
			t.Fatalf("sub-goal %q observed blank Worktree", taskID)
		}
		if filepath.Clean(wt) == filepath.Clean(baseWorktree) {
			t.Fatalf("sub-goal %q mutated baseWorktree %q instead of an isolated checkout", taskID, baseWorktree)
		}
		if distinct[wt] {
			t.Fatalf("duplicate Worktree %q shared across sub-goals: %v", wt, recordedWorktrees)
		}
		distinct[wt] = true

		// Every ephemeral git worktree and general-task temp directory must be removed after dispatchPlan returns.
		if _, statErr := os.Stat(wt); !os.IsNotExist(statErr) {
			t.Errorf("ephemeral worktree %q for %q still exists after dispatch (err=%v)", wt, taskID, statErr)
		}
	}

	// Base worktree must have no stray result.md or index.lock, and git worktree list must show only baseWorktree.
	if _, err := os.Stat(filepath.Join(baseWorktree, "result.md")); !os.IsNotExist(err) {
		t.Errorf("baseWorktree %q was polluted with result.md", baseWorktree)
	}
	if _, err := os.Stat(filepath.Join(baseWorktree, ".git", "index.lock")); !os.IsNotExist(err) {
		t.Errorf("baseWorktree %q left .git/index.lock behind", baseWorktree)
	}
	wtList := runGit188(t, baseWorktree, "worktree", "list", "--porcelain")
	if count := strings.Count(wtList, "worktree "); count != 1 {
		t.Errorf("git worktree list count = %d, want 1 (only baseWorktree); output:\n%s", count, wtList)
	}

	// All 3 coding branches must exist on the bare remote.
	for _, subID := range []string{"g188-0", "g188-1", "g188-2"} {
		ref := "refs/heads/branch-" + subID
		runGit188(t, bareRemote, "show-ref", "--verify", ref)
	}
}

const fakePlanPolicyEngineSrc188 = `package main

import (
	"bufio"
	"encoding/json"
	"flag"
	"net"
	"os"
	"path/filepath"
	"strings"
	"time"
)

type decideWire struct {
	Op      string ` + "`json:\"op\"`" + `
	Request struct {
		Action struct {
			Name string ` + "`json:\"name\"`" + `
		} ` + "`json:\"action\"`" + `
		Resource struct {
			ID string ` + "`json:\"id\"`" + `
		} ` + "`json:\"resource\"`" + `
	} ` + "`json:\"request\"`" + `
}

func main() {
	if len(os.Args) < 2 || os.Args[1] != "serve" {
		os.Exit(2)
	}
	fs := flag.NewFlagSet("serve", flag.ExitOnError)
	sock := fs.String("socket", "", "")
	allowCSV := fs.String("allow", "", "")
	_ = fs.Parse(os.Args[2:])
	if *sock == "" {
		os.Exit(2)
	}

	allowed := make(map[string]bool)
	for _, part := range strings.Split(*allowCSV, ",") {
		if p := strings.TrimSpace(part); p != "" {
			allowed[p] = true
		}
	}

	coordDir := os.Getenv("FAKE_POLICY_COORD_DIR")

	ln, err := net.Listen("unix", *sock)
	if err != nil {
		os.Exit(1)
	}
	defer func() { _ = ln.Close() }()

	for {
		conn, err := ln.Accept()
		if err != nil {
			return
		}
		go func(c net.Conn) {
			defer func() { _ = c.Close() }()
			line, rerr := bufio.NewReader(c).ReadBytes('\n')
			if rerr != nil && len(line) == 0 {
				return
			}
			var req decideWire
			if err := json.Unmarshal(line, &req); err != nil {
				return
			}
			if req.Op == "ping" {
				_, _ = c.Write([]byte("{\"ok\":true}\n"))
				return
			}
			resID := req.Request.Resource.ID
			actName := req.Request.Action.Name

			if coordDir != "" {
				if actName == "spawn-plan" && resID == "goal-A" {
					_ = os.WriteFile(filepath.Join(coordDir, "goalA_planned"), []byte("1"), 0o600)
				}
				if actName == "spawn-plan" && resID == "goal-B" {
					_ = os.WriteFile(filepath.Join(coordDir, "goalB_configured"), []byte("1"), 0o600)
				}
				if actName == "spawn-worker" && resID == "coding-agent" && allowed["goal-A"] {
					deadline := time.Now().Add(3 * time.Second)
					for time.Now().Before(deadline) {
						if _, err := os.Stat(filepath.Join(coordDir, "goalB_configured")); err == nil {
							break
						}
						time.Sleep(10 * time.Millisecond)
					}
				}
			}

			decision := "deny"
			reason := "resource not in plan allowlist"
			if allowed[resID] {
				decision = "allow"
				reason = "allowed by plan scope"
			}
			resp, _ := json.Marshal(map[string]any{
				"decision": decision,
				"context":  map[string]any{"reason": reason},
			})
			resp = append(resp, '\n')
			_, _ = c.Write(resp)
		}(conn)
	}
}
`

func buildFakePlanPolicyEngine188(t *testing.T) string {
	t.Helper()
	dir := t.TempDir()
	src := filepath.Join(dir, "main.go")
	if err := os.WriteFile(src, []byte(fakePlanPolicyEngineSrc188), 0o600); err != nil {
		t.Fatalf("write fake policy engine: %v", err)
	}
	bin := filepath.Join(dir, "fake-policy-engine")
	if out, err := exec.Command("go", "build", "-o", bin, src).CombinedOutput(); err != nil {
		t.Fatalf("compile fake policy engine: %v\n%s", err, string(out))
	}
	return bin
}

type blockingGoalSource188 struct {
	mu    sync.Mutex
	idx   int
	coord string
	goalA supervisor.Task
	goalB supervisor.Task
}

func (s *blockingGoalSource188) Next() (supervisor.Task, bool, error) {
	s.mu.Lock()
	step := s.idx
	s.idx++
	s.mu.Unlock()

	switch step {
	case 0:
		return s.goalA, true, nil
	case 1:
		// Wait until goal-A has configured its plan before admitting goal-B, so
		// goal-B's ConfigureForPlan executes while goal-A is paused right before
		// decideSpawnWorker.
		deadline := time.Now().Add(3 * time.Second)
		for time.Now().Before(deadline) {
			if _, err := os.Stat(filepath.Join(s.coord, "goalA_planned")); err == nil {
				break
			}
			time.Sleep(5 * time.Millisecond)
		}
		return s.goalB, true, nil
	default:
		return supervisor.Task{}, false, nil
	}
}

// TC-188-02: Concurrent goals do not clobber each other's plan-scoped policy
// allowlist, and Resume / ResumeWithFold / ResumeApproval / ResumeFromRecord
// configure plan-scoped policy before dispatching sub-goals.
func TestTC188_02_ConcurrentGoalsAndResumesIsolatePlanScopedPolicy(t *testing.T) {
	policyBin := buildFakePlanPolicyEngine188(t)
	coordDir := t.TempDir()

	setBaseConfigEnv(t)
	t.Setenv(runtimewiring.EnvPolicyBin, policyBin)
	t.Setenv(runtimewiring.EnvPolicySocket, "")
	t.Setenv("FAKE_POLICY_COORD_DIR", coordDir)

	// Part A: Concurrent goal-A (coding-agent) and goal-B (docs-fix) through live
	// policyClientFromEnv (*planScopedPolicy).
	spy := &spyDispatch{}
	src := &blockingGoalSource188{
		coord: coordDir,
		goalA: supervisor.Task{ID: "goal-A", Spec: "coding-agent: implement module A"},
		goalB: supervisor.Task{ID: "goal-B", Spec: "docs-fix: update documentation B"},
	}
	reg := orchestrator.NewStatusRegistry()
	oc, cleanup, err := assembleOrchestrate(
		Config{Stdout: discard(), Stderr: discard()},
		assembleOverrides{
			dispatch:        spy.fn,
			auditSink:       audit.NewFakeSink(),
			planner:         twoRecipePlanner(),
			source:          src,
			signingKey:      testSigningKey(t),
			registry:        reg,
			maxGoals:        4,
			maxWorkers:      4,
			goalMaxAttempts: 1,
		},
	)
	if err != nil {
		t.Fatalf("assembleOrchestrate: %v", err)
	}

	if err := runControlLoop(context.Background(), oc); err != nil {
		cleanup()
		t.Fatalf("runControlLoop: %v", err)
	}
	cleanup()

	if spy.count() != 2 {
		t.Fatalf("concurrent goals dispatched %d sub-goals, want 2 (both goal-A and goal-B allowed); recipes=%v", spy.count(), spy.recipes)
	}
	for _, gid := range []string{"goal-A", "goal-B"} {
		snap, ok := reg.Get(gid)
		if !ok {
			t.Fatalf("missing status registry entry for %s", gid)
		}
		if snap.State != orchestrator.StateDone {
			t.Errorf("goal %s terminal state = %q, want %q", gid, snap.State, orchestrator.StateDone)
		}
	}

	// Clear coordination pause for Part B single-goal resume tests.
	t.Setenv("FAKE_POLICY_COORD_DIR", "")

	// Part B1: Resume on a fresh orchestrator configures policy for the stored plan.
	t.Run("Resume", func(t *testing.T) {
		planStore := orchestrator.NewMemoryPlanStore()
		plan := orchestrator.Plan{
			Goal:   "coding-agent: resumed task",
			GoalID: "goal-resume-188",
			SubGoals: []orchestrator.SubGoal{
				{RecipeName: "coding-agent", Task: supervisor.Task{ID: "goal-resume-188-0", Spec: "resumed task"}},
			},
		}
		planStore.Put(plan)

		resumeSpy := &spyDispatch{}
		ocR, cleanupR, err := assembleOrchestrate(
			Config{Stdout: discard(), Stderr: discard()},
			assembleOverrides{
				planStore:       planStore,
				dispatch:        resumeSpy.fn,
				auditSink:       audit.NewFakeSink(),
				planner:         twoRecipePlanner(),
				source:          &stubGoalSource{},
				signingKey:      testSigningKey(t),
				goalMaxAttempts: 1,
			},
		)
		if err != nil {
			t.Fatalf("assembleOrchestrate(Resume): %v", err)
		}
		defer cleanupR()

		res, err := ocR.orch.Resume(context.Background(), orchestrator.Approval{
			From: "operator", To: "orchestrator", GoalID: "goal-resume-188", Approved: true,
		})
		if err != nil {
			t.Fatalf("Resume: %v", err)
		}
		if len(res.Outcomes) != 1 || !res.Outcomes[0].Success {
			t.Fatalf("Resume outcomes = %+v, want 1 successful outcome", res.Outcomes)
		}
	})

	// Part B2: ResumeWithFold configures policy for the newly folded/re-planned sub-goals.
	t.Run("ResumeWithFold", func(t *testing.T) {
		planStore := orchestrator.NewMemoryPlanStore()
		origGoal := supervisor.Task{ID: "goal-fold-188", Spec: "coding-agent: initial code"}
		planStore.Put(orchestrator.Plan{
			Goal:   origGoal.Spec,
			GoalID: origGoal.ID,
			SubGoals: []orchestrator.SubGoal{
				{RecipeName: "coding-agent", Task: supervisor.Task{ID: "goal-fold-188-0", Spec: "initial code"}},
			},
		})
		foldReg := orchestrator.NewStatusRegistry()
		foldReg.Register(origGoal.ID, orchestrator.StateAwaitingApproval)
		foldReg.EnqueueInfo(origGoal.ID, "docs-fix: update docs too")

		// Custom planner that turns folded spec into both coding-agent and docs-fix sub-goals.
		foldPlanner := stubFoldPlanner188{}
		foldSpy := &spyDispatch{}
		ocF, cleanupF, err := assembleOrchestrate(
			Config{Stdout: discard(), Stderr: discard()},
			assembleOverrides{
				planStore:       planStore,
				registry:        foldReg,
				dispatch:        foldSpy.fn,
				auditSink:       audit.NewFakeSink(),
				planner:         foldPlanner,
				source:          &stubGoalSource{},
				signingKey:      testSigningKey(t),
				goalMaxAttempts: 1,
			},
		)
		if err != nil {
			t.Fatalf("assembleOrchestrate(ResumeWithFold): %v", err)
		}
		defer cleanupF()

		res, err := ocF.orch.ResumeWithFold(context.Background(), orchestrator.Approval{
			From: "operator", To: "orchestrator", GoalID: origGoal.ID, Approved: true,
		}, origGoal)
		if err != nil {
			t.Fatalf("ResumeWithFold: %v", err)
		}
		if len(res.Outcomes) != 2 || !res.Outcomes[0].Success || !res.Outcomes[1].Success {
			t.Fatalf("ResumeWithFold outcomes = %+v, want 2 successful outcomes", res.Outcomes)
		}
	})

	// Part B3: ResumeApproval configures policy before re-dispatching the approved sub-goal.
	t.Run("ResumeApproval", func(t *testing.T) {
		rs, err := runstore.NewFileStore(t.TempDir())
		if err != nil {
			t.Fatalf("NewFileStore: %v", err)
		}
		plan := orchestrator.Plan{
			Goal:   "docs-fix: fix guide",
			GoalID: "goal-ra-188",
			SubGoals: []orchestrator.SubGoal{
				{RecipeName: "docs-fix", Task: supervisor.Task{ID: "sub-ra-0", Spec: "fix guide"}},
			},
		}
		planJSON, err := json.Marshal(plan)
		if err != nil {
			t.Fatalf("marshal plan: %v", err)
		}
		if err := rs.Save(runstore.Record{
			GoalID: plan.GoalID,
			Goal:   plan.Goal,
			Plan:   planJSON,
			Status: runstore.StatusAwaitingApproval,
			Attempts: []runstore.AttemptState{
				{TaskID: "sub-ra-0", Attempt: 1, Status: runstore.StatusAwaitingApproval},
			},
			Pending: []runstore.PendingApproval{
				{TaskID: "sub-ra-0", Reason: "policy: requires human approval", RequestedAt: time.Now().UTC()},
			},
		}); err != nil {
			t.Fatalf("seed runstore: %v", err)
		}

		raSpy := &spyDispatch{}
		ocRA, cleanupRA, err := assembleOrchestrate(
			Config{Stdout: discard(), Stderr: discard()},
			assembleOverrides{
				runStore:        rs,
				dispatch:        raSpy.fn,
				auditSink:       audit.NewFakeSink(),
				planner:         twoRecipePlanner(),
				source:          &stubGoalSource{},
				signingKey:      testSigningKey(t),
				goalMaxAttempts: 1,
			},
		)
		if err != nil {
			t.Fatalf("assembleOrchestrate(ResumeApproval): %v", err)
		}
		defer cleanupRA()

		if err := ocRA.orch.ResumeApproval(context.Background(), plan.GoalID, "sub-ra-0", true); err != nil {
			t.Fatalf("ResumeApproval: %v", err)
		}
		if raSpy.count() != 1 {
			t.Fatalf("ResumeApproval dispatched %d, want 1", raSpy.count())
		}
		rec, ok, err := rs.Load(plan.GoalID)
		if err != nil || !ok {
			t.Fatalf("Load(%q): ok=%v err=%v", plan.GoalID, ok, err)
		}
		if rec.Status != runstore.StatusCompleted {
			t.Fatalf("record status after ResumeApproval = %q, want %q", rec.Status, runstore.StatusCompleted)
		}
	})

	// Part B4: ResumeFromRecord configures policy on a fresh orchestrator (daemon crash recovery).
	t.Run("ResumeFromRecord", func(t *testing.T) {
		rs, err := runstore.NewFileStore(t.TempDir())
		if err != nil {
			t.Fatalf("NewFileStore: %v", err)
		}
		plan := orchestrator.Plan{
			Goal:   "coding-agent: done\ndocs-fix: remaining",
			GoalID: "goal-rfr-188",
			SubGoals: []orchestrator.SubGoal{
				{RecipeName: "coding-agent", Task: supervisor.Task{ID: "sub-rfr-0", Spec: "done"}},
				{RecipeName: "docs-fix", Task: supervisor.Task{ID: "sub-rfr-1", Spec: "remaining"}},
			},
		}
		planJSON, err := json.Marshal(plan)
		if err != nil {
			t.Fatalf("marshal plan: %v", err)
		}
		rec := runstore.Record{
			GoalID: plan.GoalID,
			Goal:   plan.Goal,
			Plan:   planJSON,
			Status: runstore.StatusRunning,
			Attempts: []runstore.AttemptState{
				{TaskID: "sub-rfr-0", Attempt: 1, Status: runstore.StatusCompleted},
				{TaskID: "sub-rfr-1", Attempt: 1, Status: runstore.StatusRunning},
			},
		}
		if err := rs.Save(rec); err != nil {
			t.Fatalf("seed runstore: %v", err)
		}

		rfrSpy := &spyDispatch{}
		ocRFR, cleanupRFR, err := assembleOrchestrate(
			Config{Stdout: discard(), Stderr: discard()},
			assembleOverrides{
				runStore:        rs,
				dispatch:        rfrSpy.fn,
				auditSink:       audit.NewFakeSink(),
				planner:         twoRecipePlanner(),
				source:          &stubGoalSource{},
				signingKey:      testSigningKey(t),
				goalMaxAttempts: 1,
			},
		)
		if err != nil {
			t.Fatalf("assembleOrchestrate(ResumeFromRecord): %v", err)
		}
		defer cleanupRFR()

		res, err := ocRFR.orch.ResumeFromRecord(context.Background(), rec)
		if err != nil {
			t.Fatalf("ResumeFromRecord: %v", err)
		}
		if len(res.Outcomes) != 1 || !res.Outcomes[0].Success {
			t.Fatalf("ResumeFromRecord outcomes = %+v, want 1 successful remaining outcome", res.Outcomes)
		}
		if rfrSpy.count() != 1 || rfrSpy.recipes[0] != "docs-fix" {
			t.Fatalf("ResumeFromRecord dispatched = %v, want [docs-fix]", rfrSpy.recipes)
		}
	})
}

type stubFoldPlanner188 struct{}

func (stubFoldPlanner188) Plan(goal supervisor.Task) (orchestrator.Plan, error) {
	subs := []orchestrator.SubGoal{
		{RecipeName: "coding-agent", Task: supervisor.Task{ID: goal.ID + "-0", Spec: "initial code"}},
	}
	if strings.Contains(goal.Spec, "docs-fix") {
		subs = append(subs, orchestrator.SubGoal{
			RecipeName: "docs-fix",
			Task:       supervisor.Task{ID: goal.ID + "-1", Spec: "update docs too"},
		})
	}
	return orchestrator.Plan{Goal: goal.Spec, GoalID: goal.ID, SubGoals: subs}, nil
}

const fakeAuditTrailSrc188 = `package main

import (
	"bufio"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"flag"
	"fmt"
	"os"
	"strings"
	"time"
)

type chainEntry struct {
	Seq      int64  ` + "`json:\"seq\"`" + `
	PrevHash string ` + "`json:\"prev_hash\"`" + `
	Actor    string ` + "`json:\"actor\"`" + `
	Action   string ` + "`json:\"action\"`" + `
	Target   string ` + "`json:\"target\"`" + `
	Decision string ` + "`json:\"decision,omitempty\"`" + `
	Hash     string ` + "`json:\"hash\"`" + `
}

func computeHash(seq int64, prev, actor, action, target, decision string) string {
	payload := fmt.Sprintf("%d|%s|%s|%s|%s|%s", seq, prev, actor, action, target, decision)
	sum := sha256.Sum256([]byte(payload))
	return hex.EncodeToString(sum[:])
}

func readEntries(path string) ([]chainEntry, int, error) {
	f, err := os.Open(path)
	if err != nil {
		if os.IsNotExist(err) {
			return nil, 0, nil
		}
		return nil, 1, err
	}
	defer func() { _ = f.Close() }()

	var out []chainEntry
	prev := "genesis"
	sc := bufio.NewScanner(f)
	idx := 0
	for sc.Scan() {
		line := strings.TrimSpace(sc.Text())
		if line == "" {
			continue
		}
		idx++
		var e chainEntry
		if err := json.Unmarshal([]byte(line), &e); err != nil {
			return nil, idx, err
		}
		wantHash := computeHash(int64(idx), prev, e.Actor, e.Action, e.Target, e.Decision)
		if e.Seq != int64(idx) || e.PrevHash != prev || e.Hash != wantHash {
			return nil, idx, fmt.Errorf("hash chain mismatch at seq %d", idx)
		}
		prev = e.Hash
		out = append(out, e)
	}
	if err := sc.Err(); err != nil {
		return nil, idx + 1, err
	}
	return out, 0, nil
}

func main() {
	if len(os.Args) < 2 {
		os.Exit(2)
	}
	switch os.Args[1] {
	case "emit":
		fs := flag.NewFlagSet("emit", flag.ExitOnError)
		logfile := fs.String("logfile", "", "")
		actor := fs.String("actor", "", "")
		action := fs.String("action", "", "")
		target := fs.String("target", "", "")
		decision := fs.String("decision", "", "")
		_ = fs.Parse(os.Args[2:])
		if *logfile == "" {
			os.Exit(2)
		}

		// Exclusive inflight lockfile detects overlapping concurrent emit calls.
		inflight := *logfile + ".inflight"
		lf, err := os.OpenFile(inflight, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0o600)
		if err != nil {
			_, _ = fmt.Fprintf(os.Stderr, "overlapping emit detected: %v\n", err)
			os.Exit(1)
		}
		defer func() {
			_ = lf.Close()
			_ = os.Remove(inflight)
		}()
		time.Sleep(3 * time.Millisecond)

		entries, badSeq, err := readEntries(*logfile)
		if err != nil {
			_, _ = fmt.Fprintf(os.Stderr, "corrupt chain at %d: %v\n", badSeq, err)
			os.Exit(1)
		}
		prev := "genesis"
		if len(entries) > 0 {
			prev = entries[len(entries)-1].Hash
		}
		nextSeq := int64(len(entries) + 1)
		h := computeHash(nextSeq, prev, *actor, *action, *target, *decision)
		rec, _ := json.Marshal(chainEntry{
			Seq:      nextSeq,
			PrevHash: prev,
			Actor:    *actor,
			Action:   *action,
			Target:   *target,
			Decision: *decision,
			Hash:     h,
		})
		af, err := os.OpenFile(*logfile, os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0o600)
		if err != nil {
			os.Exit(1)
		}
		if _, err := af.Write(append(rec, '\n')); err != nil {
			_ = af.Close()
			os.Exit(1)
		}
		_ = af.Sync()
		_ = af.Close()

		resp, _ := json.Marshal(map[string]any{"seq": nextSeq, "hash": h})
		_, _ = os.Stdout.Write(append(resp, '\n'))

	case "verify":
		fs := flag.NewFlagSet("verify", flag.ExitOnError)
		logfile := fs.String("logfile", "", "")
		_ = fs.Parse(os.Args[2:])
		if *logfile == "" {
			os.Exit(2)
		}
		entries, badSeq, err := readEntries(*logfile)
		if err != nil || len(entries) == 0 {
			if badSeq == 0 {
				badSeq = 1
			}
			resp, _ := json.Marshal(map[string]any{
				"valid":              false,
				"tamper_detected_at": badSeq,
				"message":            "chain verification failed",
			})
			_, _ = os.Stdout.Write(append(resp, '\n'))
			os.Exit(1)
		}
		resp, _ := json.Marshal(map[string]any{
			"valid":              true,
			"tamper_detected_at": nil,
			"message":            "ok",
		})
		_, _ = os.Stdout.Write(append(resp, '\n'))

	default:
		os.Exit(2)
	}
}
`

func buildFakeAuditTrail188(t *testing.T) string {
	t.Helper()
	dir := t.TempDir()
	src := filepath.Join(dir, "main.go")
	if err := os.WriteFile(src, []byte(fakeAuditTrailSrc188), 0o600); err != nil {
		t.Fatalf("write fake audit-trail: %v", err)
	}
	bin := filepath.Join(dir, "fake-audit-trail")
	if out, err := exec.Command("go", "build", "-o", bin, src).CombinedOutput(); err != nil {
		t.Fatalf("compile fake audit-trail: %v\n%s", err, string(out))
	}
	return bin
}

// TC-188-04: Shared audit.Sink serializes concurrent orchestrator and worker
// events through one 0600 hash-chained logfile without premature worker Seal,
// enforces 0600 RunRecord permissions, preserves policy/tamper details, and
// seals cleanly on orchestrator cleanup.
func TestTC188_04_SharedAuditSinkSerializesOrchestratorAndWorkersWithoutPrematureSeal(t *testing.T) {
	auditBin := buildFakeAuditTrail188(t)
	tmpDir := t.TempDir()

	// Pre-seed logfile with overly permissive 0644 permissions to prove
	// auditSinkFromEnv tightens existing files to 0600.
	logfile := filepath.Join(tmpDir, "fleet-audit.jsonl")
	if err := os.WriteFile(logfile, nil, 0o644); err != nil {
		t.Fatalf("seed audit logfile: %v", err)
	}
	if err := os.Chmod(logfile, 0o644); err != nil {
		t.Fatalf("chmod seed audit logfile: %v", err)
	}

	runRecordDir := filepath.Join(tmpDir, "run-records")
	if err := os.MkdirAll(runRecordDir, 0o755); err != nil {
		t.Fatalf("mkdir run-records: %v", err)
	}

	launcherPath := filepath.Join(tmpDir, "fake-launcher.sh")
	writeExecutable188(t, launcherPath, "#!/bin/sh\nexit 0\n")

	setBaseConfigEnv(t)
	t.Setenv(runtimewiring.EnvExecBoxLauncher, launcherPath)
	t.Setenv(runtimewiring.EnvMaxAttempts, "1")
	t.Setenv(runtimewiring.EnvAuditBin, auditBin)
	t.Setenv(runtimewiring.EnvAuditRecord, logfile)

	barrier := newBarrierTracker188(3)
	var sinkMu sync.Mutex
	var capturedWorkerSink audit.Sink
	var runRecordPaths []string
	var emittedPolicyOnce atomic.Bool

	origRunWorker := runWorker
	runWorker = func(ctx context.Context, cfg runtimewiring.Config, stdout io.Writer) error {
		taskID := "worker"
		if cfg.DispatchedTask != nil && cfg.DispatchedTask.ID != "" {
			taskID = cfg.DispatchedTask.ID
		}
		if cfg.AuditSink == nil {
			return fmt.Errorf("worker %q expected shared non-sealing cfg.AuditSink, got nil", taskID)
		}

		rrPath := filepath.Join(runRecordDir, strings.ReplaceAll(taskID, "/", "_")+".ndjson")
		// Pre-seed one RunRecord at 0644 to verify Supervisor.openRunRecord tightens to 0600.
		if emittedPolicyOnce.CompareAndSwap(false, true) {
			_ = os.WriteFile(rrPath, []byte("stale\n"), 0o644)
			_ = os.Chmod(rrPath, 0o644)
			if err := cfg.AuditSink.Append(audit.AuditEvent{
				Action: audit.ActionPolicyDecision,
				RunID:  taskID,
				TaskID: taskID,
				Detail: audit.EventDetail{
					PolicyDecision: "allow",
					PolicyReason:   "scoped_plan_match",
					Reason:         "worker_gate_check",
				},
			}); err != nil {
				return fmt.Errorf("append worker policy-decision: %w", err)
			}
		}

		sinkMu.Lock()
		if capturedWorkerSink == nil {
			capturedWorkerSink = cfg.AuditSink
		}
		runRecordPaths = append(runRecordPaths, rrPath)
		sinkMu.Unlock()

		cfg.RunRecordPath = rrPath
		cfg.Completer = barrierCompleter188{barrier: barrier}
		return origRunWorker(ctx, cfg, stdout)
	}
	t.Cleanup(func() { runWorker = origRunWorker })

	goal := supervisor.Task{
		ID: "g188-audit",
		Spec: strings.Join([]string{
			"general-task: worker one summary",
			"general-task: worker two summary",
			"general-task: worker three summary",
			"docs-fix: denied subgoal",
		}, "\n"),
	}
	pol := &perActionPolicy{
		spawnPlan: policy.DecisionAllow,
		spawnWorker: map[string]policy.Decision{
			"general-task": policy.DecisionAllow,
			"docs-fix":     policy.DecisionDeny,
		},
	}

	oc, cleanup, err := assembleOrchestrate(
		Config{Stdout: discard(), Stderr: discard()},
		assembleOverrides{
			policyClient:    pol,
			planner:         orchestrator.NewStructuredPlanner("general-task", "docs-fix"),
			source:          &stubGoalSource{goals: []supervisor.Task{goal}},
			signingKey:      testSigningKey(t),
			maxWorkers:      3,
			goalMaxAttempts: 1,
		},
	)
	if err != nil {
		t.Fatalf("assembleOrchestrate: %v", err)
	}

	if info, statErr := os.Stat(logfile); statErr != nil {
		cleanup()
		t.Fatalf("stat audit logfile: %v", statErr)
	} else if perm := info.Mode().Perm(); perm != 0o600 {
		cleanup()
		t.Fatalf("audit logfile permissions = %04o, want 0600", perm)
	}

	if err := runControlLoop(context.Background(), oc); err != nil {
		cleanup()
		t.Fatalf("runControlLoop: %v", err)
	}

	if got := barrier.maxObserved.Load(); got < 3 {
		cleanup()
		t.Fatalf("peak overlapping workers = %d, want >= 3", got)
	}

	sinkMu.Lock()
	workerSink := capturedWorkerSink
	rrPaths := append([]string(nil), runRecordPaths...)
	sinkMu.Unlock()

	if workerSink == nil {
		cleanup()
		t.Fatal("expected workerSink to be captured from newTransportDispatch")
	}

	// All 3 workers completed Supervisor.Run (which calls s.sealSink() on
	// nonSealingSink), yet the underlying shared BlockSink must still accept
	// events until assembleOrchestrate's cleanup() runs.
	if err := workerSink.Append(audit.AuditEvent{
		Action: audit.ActionTamper,
		RunID:  goal.ID,
		TaskID: goal.ID,
		Detail: audit.EventDetail{
			TamperDetected: true,
			Reason:         "residue_detected",
		},
	}); err != nil {
		cleanup()
		t.Fatalf("Append(ActionTamper) before cleanup failed (premature seal?): %v", err)
	}

	// Orchestrator cleanup seals the shared audit sink once; further Appends fail with ErrAfterSeal.
	cleanup()
	if err := workerSink.Append(audit.AuditEvent{
		Action: audit.ActionGoalIntake,
		RunID:  "post-seal",
		TaskID: "post-seal",
	}); !errors.Is(err, audit.ErrAfterSeal) {
		t.Fatalf("Append after cleanup() = %v, want audit.ErrAfterSeal", err)
	}

	// Every worker RunRecord file must have 0600 permissions.
	if len(rrPaths) != 3 {
		t.Fatalf("worker RunRecord count = %d, want 3", len(rrPaths))
	}
	for _, p := range rrPaths {
		info, statErr := os.Stat(p)
		if statErr != nil {
			t.Fatalf("stat RunRecord %s: %v", p, statErr)
		}
		if perm := info.Mode().Perm(); perm != 0o600 {
			t.Errorf("RunRecord %s permissions = %04o, want 0600", p, perm)
		}
	}

	// Verify the hash chain through audit.VerifyChain.
	res, err := audit.VerifyChain(auditBin, logfile)
	if err != nil {
		t.Fatalf("VerifyChain: %v", err)
	}
	if !res.Valid || res.IsTampered() {
		t.Fatalf("expected valid hash chain, got %+v", res)
	}

	rawChain, err := os.ReadFile(logfile)
	if err != nil {
		t.Fatalf("read audit logfile: %v", err)
	}
	chainText := string(rawChain)
	for _, needle := range []string{
		`"action":"goal-intake"`,
		`"action":"plan-decided"`,
		`"action":"spawn-decided"`,
		`"action":"policy-decision"`,
		`"action":"containment"`,
		`"action":"finish"`,
		`"action":"completion"`,
		`"action":"tamper"`,
		`policy_reason=scoped_plan_match`,
		`reason=worker_gate_check`,
		`"decision":"tamper_detected"`,
		`tamper_detected=true`,
		`reason=residue_detected`,
	} {
		if !strings.Contains(chainText, needle) {
			t.Errorf("shared audit chain missing %s; logfile:\n%s", needle, chainText)
		}
	}
}
