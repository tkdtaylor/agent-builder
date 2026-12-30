package cli

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/tkdtaylor/agent-builder/internal/audit"
	"github.com/tkdtaylor/agent-builder/internal/orchestrator"
	"github.com/tkdtaylor/agent-builder/internal/policy"
	"github.com/tkdtaylor/agent-builder/internal/runstore"
	runtimewiring "github.com/tkdtaylor/agent-builder/internal/runtime"
	"github.com/tkdtaylor/agent-builder/internal/supervisor"
)

type syncBuffer struct {
	mu  sync.Mutex
	buf bytes.Buffer
}

func (b *syncBuffer) Write(p []byte) (int, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.buf.Write(p)
}

func (b *syncBuffer) String() string {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.buf.String()
}

func waitForCondition189(t *testing.T, timeout time.Duration, desc string, fn func() bool) {
	t.Helper()
	deadline := time.Now().Add(timeout)
	for time.Now().Before(deadline) {
		if fn() {
			return
		}
		time.Sleep(5 * time.Millisecond)
	}
	t.Fatalf("timed out after %v waiting for %s", timeout, desc)
}

// TestTC189_01_TwoLevelApproveDenyGrammarAndConfirmSeparation verifies TC-189-01:
// 2-token approve/deny lines parse as plan-level approvals (TaskID == ""),
// 3-token approve/deny lines parse as sub-goal approvals (TaskID == fields[2]),
// 1-token or >=4-token lines fail with ErrMalformedInput (never MsgNewGoal),
// and confirm remains separated from StateAwaitingApproval.
func TestTC189_01_TwoLevelApproveDenyGrammarAndConfirmSeparation(t *testing.T) {
	validCases := []struct {
		line       string
		wantKind   supervisor.MessageKind
		wantGoalID string
		wantTaskID string
	}{
		{line: "approve goal-1", wantKind: supervisor.MsgApprove, wantGoalID: "goal-1", wantTaskID: ""},
		{line: "deny goal-1", wantKind: supervisor.MsgDeny, wantGoalID: "goal-1", wantTaskID: ""},
		{line: "approve goal-1 goal-1-0", wantKind: supervisor.MsgApprove, wantGoalID: "goal-1", wantTaskID: "goal-1-0"},
		{line: "deny goal-1 goal-1-0", wantKind: supervisor.MsgDeny, wantGoalID: "goal-1", wantTaskID: "goal-1-0"},
		{line: "confirm goal-1", wantKind: supervisor.MsgConfirm, wantGoalID: "goal-1", wantTaskID: ""},
	}
	for _, tc := range validCases {
		seq := 0
		msg, ok, err := parseMessageLine(tc.line, &seq)
		if !ok || err != nil {
			t.Fatalf("parseMessageLine(%q) = (ok=%v, err=%v), want (true, nil)", tc.line, ok, err)
		}
		if msg.Kind != tc.wantKind || msg.GoalID != tc.wantGoalID || msg.TaskID != tc.wantTaskID {
			t.Errorf("parseMessageLine(%q) = {Kind:%v GoalID:%q TaskID:%q}, want {Kind:%v GoalID:%q TaskID:%q}",
				tc.line, msg.Kind, msg.GoalID, msg.TaskID, tc.wantKind, tc.wantGoalID, tc.wantTaskID)
		}
		if seq != 0 {
			t.Errorf("parseMessageLine(%q) incremented goal seq to %d; control commands must not allocate goal IDs", tc.line, seq)
		}
	}

	malformedCases := []string{
		"approve",
		"deny",
		"approve a b c",
		"deny a b c",
		"confirm",
	}
	for _, line := range malformedCases {
		seq := 0
		msg, ok, err := parseMessageLine(line, &seq)
		if ok {
			t.Errorf("parseMessageLine(%q) ok = true (msg=%+v), want false", line, msg)
		}
		if !errors.Is(err, ErrMalformedInput) {
			t.Errorf("parseMessageLine(%q) err = %v (msg=%+v), want ErrMalformedInput", line, err, msg)
		}
	}

	// Verify confirm does not approve a plan waiting in StateAwaitingApproval.
	reg := orchestrator.NewStatusRegistry()
	disp := &cli171Dispatch{}
	orch := orchestrator.New(
		orchestrator.NewStructuredPlanner("coding-agent"),
		cli171Policy{},
		cli171Reporter{},
		runtimewiring.Config{},
		orchestrator.WithDispatchFunc(disp.fn),
		orchestrator.WithStatusRegistry(reg),
		orchestrator.WithRequireApproval(true),
		orchestrator.WithAuditSink(audit.NewFakeSink()),
	)
	goal := supervisor.Task{ID: "goal-1", Spec: "coding-agent: fix bug in github.com/example/repo"}
	reg.Register(goal.ID, orchestrator.StateQueued)
	if _, err := orch.ConfirmAndPlan(context.Background(), goal); err != nil {
		t.Fatalf("ConfirmAndPlan: %v", err)
	}
	actor := &goalActor{
		oc:   orchestrateConfig{orch: orch, registry: reg, reporter: cli171Reporter{}},
		goal: goal,
	}

	actor.handleCommand(context.Background(), supervisor.Message{Kind: supervisor.MsgConfirm, GoalID: "goal-1"}, nil)
	if len(disp.ids) != 0 || !orch.HasPendingPlan("goal-1") {
		t.Fatalf("MsgConfirm in StateAwaitingApproval must not approve plan: dispatches=%v pending=%v",
			disp.ids, orch.HasPendingPlan("goal-1"))
	}
}

// TestTC189_02_LiveControlLoopPlanApproval verifies TC-189-02 across the real
// assembleOrchestrate + runControlLoop path:
//   - clarify -> confirm -> info -> approve <goalID> -> folded ResumeWithFold dispatch
//   - piped all-at-once stdin sequence without race drops
//   - deny <goalID> -> zero dispatches + terminal StateFailed / StatusFailed
//   - 9 goals paused in StateAwaitingApproval under MAX_GOALS=2 do not deadlock goal-10.
func TestTC189_02_LiveControlLoopPlanApproval(t *testing.T) {
	t.Run("interactive_approve_with_folded_info", func(t *testing.T) {
		writeSigningKeyFile(t)
		setBaseConfigEnv(t)

		runStoreDir := t.TempDir()
		t.Setenv(EnvRunStoreDir, runStoreDir)
		t.Setenv(EnvIntake, "")          // default interactive clarification
		t.Setenv(EnvRequireApproval, "") // default true

		prevWorker := runWorker
		defer func() { runWorker = prevWorker }()

		var mu sync.Mutex
		var dispatchedSpecs []string
		runWorker = func(_ context.Context, cfg runtimewiring.Config, _ io.Writer) error {
			mu.Lock()
			defer mu.Unlock()
			if cfg.DispatchedTask != nil {
				dispatchedSpecs = append(dispatchedSpecs, cfg.DispatchedTask.Spec)
			}
			return nil
		}

		pr, pw := io.Pipe()
		var stdout, stderr syncBuffer

		ctx, cancel := context.WithCancel(context.Background())
		defer cancel()

		oc, cleanup, err := assembleOrchestrate(Config{
			Stdin:  pr,
			Stdout: &stdout,
			Stderr: &stderr,
		}, assembleOverrides{
			ctx:          ctx,
			policyClient: &perActionPolicy{spawnPlan: policy.DecisionAllow, spawnWorker: map[string]policy.Decision{}},
		})
		if err != nil {
			t.Fatalf("assembleOrchestrate: %v", err)
		}
		defer cleanup()

		loopErr := make(chan error, 1)
		go func() {
			loopErr <- runControlLoop(ctx, oc)
		}()

		// 1. Submit new goal -> pauses in StateClarifying.
		_, _ = io.WriteString(pw, "fix bug in github.com/example/repo\n")
		waitForCondition189(t, 3*time.Second, "goal-1 StateClarifying", func() bool {
			st, ok := oc.registry.Get("goal-1")
			return ok && st.State == orchestrator.StateClarifying
		})

		// 2. Confirm goal-1 -> pauses in StateAwaitingApproval and persists StatusAwaitingApproval.
		_, _ = io.WriteString(pw, "confirm goal-1\n")
		waitForCondition189(t, 3*time.Second, "goal-1 StateAwaitingApproval", func() bool {
			st, ok := oc.registry.Get("goal-1")
			return ok && st.State == orchestrator.StateAwaitingApproval && oc.orch.HasPendingPlan("goal-1")
		})

		store, err := runstore.NewFileStore(runStoreDir)
		if err != nil {
			t.Fatalf("NewFileStore: %v", err)
		}
		recPaused, ok, err := store.Load("goal-1")
		if err != nil || !ok {
			t.Fatalf("store.Load(goal-1) while paused: ok=%v err=%v", ok, err)
		}
		if recPaused.Status != runstore.StatusAwaitingApproval {
			t.Fatalf("paused RunStore Status = %q, want %q (never StatusRunning)", recPaused.Status, runstore.StatusAwaitingApproval)
		}
		mu.Lock()
		if len(dispatchedSpecs) != 0 {
			mu.Unlock()
			t.Fatalf("dispatched before approval: %v", dispatchedSpecs)
		}
		mu.Unlock()

		// 3. Queue info at approval checkpoint.
		_, _ = io.WriteString(pw, "info goal-1 add regression test\n")
		waitForCondition189(t, 3*time.Second, "re-solicited approval with folded info", func() bool {
			return strings.Contains(stdout.String(), "add regression test")
		})

		// 4. Approve plan -> ResumeWithFold folds info, dispatches once, finalizes Done/Completed.
		_, _ = io.WriteString(pw, "approve goal-1\n")
		_ = pw.Close()

		if err := <-loopErr; err != nil {
			t.Fatalf("runControlLoop: %v", err)
		}

		mu.Lock()
		gotSpecs := append([]string(nil), dispatchedSpecs...)
		mu.Unlock()
		if len(gotSpecs) != 1 {
			t.Fatalf("worker dispatch count = %d (%v), want 1", len(gotSpecs), gotSpecs)
		}
		if !strings.Contains(gotSpecs[0], "add regression test") {
			t.Errorf("dispatched spec %q missing folded info 'add regression test'", gotSpecs[0])
		}

		if st, ok := oc.registry.Get("goal-1"); !ok || st.State != orchestrator.StateDone {
			t.Errorf("final registry state = %+v (ok=%v), want StateDone", st, ok)
		}
		storeAfter, err := runstore.NewFileStore(runStoreDir)
		if err != nil {
			t.Fatalf("NewFileStore(after): %v", err)
		}
		recDone, ok, err := storeAfter.Load("goal-1")
		if err != nil || !ok || recDone.Status != runstore.StatusCompleted {
			t.Fatalf("final RunStore record = {Status:%q ok:%v err:%v}, want StatusCompleted", recDone.Status, ok, err)
		}
		if !strings.Contains(stdout.String(), "1 sub-goal(s):") || !strings.Contains(stdout.String(), "[OK]") {
			t.Errorf("stdout missing PlanResult summary: %q", stdout.String())
		}
	})

	t.Run("piped_stdin_sequence", func(t *testing.T) {
		writeSigningKeyFile(t)
		setBaseConfigEnv(t)

		runStoreDir := t.TempDir()
		t.Setenv(EnvRunStoreDir, runStoreDir)
		t.Setenv(EnvIntake, "")
		t.Setenv(EnvRequireApproval, "true")

		runOrchestrateOverrides = assembleOverrides{
			policyClient: &perActionPolicy{spawnPlan: policy.DecisionAllow, spawnWorker: map[string]policy.Decision{}},
		}
		defer func() { runOrchestrateOverrides = assembleOverrides{} }()

		prevWorker := runWorker
		defer func() { runWorker = prevWorker }()

		var mu sync.Mutex
		var specs []string
		runWorker = func(_ context.Context, cfg runtimewiring.Config, _ io.Writer) error {
			mu.Lock()
			defer mu.Unlock()
			if cfg.DispatchedTask != nil {
				specs = append(specs, cfg.DispatchedTask.Spec)
			}
			return nil
		}

		var stdout, stderr bytes.Buffer
		script := strings.Join([]string{
			"fix bug in github.com/example/repo",
			"confirm goal-1",
			"info goal-1 add regression test",
			"approve goal-1",
		}, "\n") + "\n"

		code := runOrchestrate(Config{
			Stdin:  strings.NewReader(script),
			Stdout: &stdout,
			Stderr: &stderr,
		}, nil)
		if code != ExitOK {
			t.Fatalf("runOrchestrate exit = %d (stderr: %s), want ExitOK", code, stderr.String())
		}
		mu.Lock()
		defer mu.Unlock()
		if len(specs) != 1 || !strings.Contains(specs[0], "add regression test") {
			t.Fatalf("piped stdin dispatched specs = %v, want 1 dispatch containing folded info", specs)
		}
	})

	t.Run("deny_plan", func(t *testing.T) {
		writeSigningKeyFile(t)
		setBaseConfigEnv(t)

		runStoreDir := t.TempDir()
		t.Setenv(EnvRunStoreDir, runStoreDir)
		t.Setenv(EnvIntake, "")
		t.Setenv(EnvRequireApproval, "true")

		prevWorker := runWorker
		defer func() { runWorker = prevWorker }()

		var calls atomic.Int32
		runWorker = func(_ context.Context, _ runtimewiring.Config, _ io.Writer) error {
			calls.Add(1)
			return nil
		}

		var stdout, stderr syncBuffer
		ctx, cancel := context.WithCancel(context.Background())
		defer cancel()

		script := "fix bug in github.com/example/repo\nconfirm goal-1\ndeny goal-1\n"
		oc, cleanup, err := assembleOrchestrate(Config{
			Stdin:  strings.NewReader(script),
			Stdout: &stdout,
			Stderr: &stderr,
		}, assembleOverrides{
			ctx:          ctx,
			policyClient: &perActionPolicy{spawnPlan: policy.DecisionAllow, spawnWorker: map[string]policy.Decision{}},
		})
		if err != nil {
			t.Fatalf("assembleOrchestrate: %v", err)
		}
		defer cleanup()

		if err := runControlLoop(ctx, oc); err != nil {
			t.Fatalf("runControlLoop: %v", err)
		}
		if got := calls.Load(); got != 0 {
			t.Fatalf("worker dispatches on deny = %d, want 0", got)
		}
		if st, ok := oc.registry.Get("goal-1"); !ok || st.State != orchestrator.StateFailed {
			t.Errorf("registry state after deny = %+v (ok=%v), want StateFailed", st, ok)
		}
		store, err := runstore.NewFileStore(runStoreDir)
		if err != nil {
			t.Fatalf("NewFileStore: %v", err)
		}
		rec, ok, err := store.Load("goal-1")
		if err != nil || !ok || rec.Status != runstore.StatusFailed {
			t.Fatalf("RunStore after deny = {Status:%q ok:%v err:%v}, want StatusFailed", rec.Status, ok, err)
		}
		if !strings.Contains(stdout.String(), "Plan rejected for goal:") {
			t.Errorf("stdout %q missing plan rejection message", stdout.String())
		}
	})

	t.Run("max_goals_no_deadlock_with_9_paused_goals", func(t *testing.T) {
		writeSigningKeyFile(t)
		setBaseConfigEnv(t)

		t.Setenv(EnvIntake, "auto")
		t.Setenv(EnvRequireApproval, "true")
		t.Setenv(EnvMaxGoals, "2")

		prevWorker := runWorker
		defer func() { runWorker = prevWorker }()

		var dispatched atomic.Int32
		runWorker = func(_ context.Context, _ runtimewiring.Config, _ io.Writer) error {
			dispatched.Add(1)
			return nil
		}

		pr, pw := io.Pipe()
		var stdout, stderr syncBuffer
		ctx, cancel := context.WithCancel(context.Background())
		defer cancel()

		oc, cleanup, err := assembleOrchestrate(Config{
			Stdin:  pr,
			Stdout: &stdout,
			Stderr: &stderr,
		}, assembleOverrides{
			ctx:          ctx,
			maxGoals:     2,
			policyClient: &perActionPolicy{spawnPlan: policy.DecisionAllow, spawnWorker: map[string]policy.Decision{}},
		})
		if err != nil {
			t.Fatalf("assembleOrchestrate: %v", err)
		}
		defer cleanup()

		loopErr := make(chan error, 1)
		go func() {
			loopErr <- runControlLoop(ctx, oc)
		}()

		// Park 9 goals in StateAwaitingApproval under MAX_GOALS=2.
		for i := 1; i <= 9; i++ {
			_, _ = fmt.Fprintf(pw, "coding-agent: parked goal %d in github.com/example/repo\n", i)
		}
		waitForCondition189(t, 5*time.Second, "all 9 goals parked in StateAwaitingApproval", func() bool {
			for i := 1; i <= 9; i++ {
				gid := fmt.Sprintf("goal-%d", i)
				st, ok := oc.registry.Get(gid)
				if !ok || st.State != orchestrator.StateAwaitingApproval {
					return false
				}
			}
			return true
		})

		// Submit a 10th goal and approve it while goals 1..9 remain parked!
		_, _ = io.WriteString(pw, "coding-agent: active tenth goal in github.com/example/repo\n")
		waitForCondition189(t, 3*time.Second, "goal-10 parked in StateAwaitingApproval", func() bool {
			st, ok := oc.registry.Get("goal-10")
			return ok && st.State == orchestrator.StateAwaitingApproval
		})
		_, _ = io.WriteString(pw, "approve goal-10\n")
		waitForCondition189(t, 3*time.Second, "goal-10 completes StateDone while 9 goals remain parked", func() bool {
			st, ok := oc.registry.Get("goal-10")
			return ok && st.State == orchestrator.StateDone
		})
		if got := dispatched.Load(); got != 1 {
			t.Fatalf("dispatched count for goal-10 = %d, want 1", got)
		}

		// Cleanly resolve goals 1..9 via deny so actors drain before closing stdin.
		for i := 1; i <= 9; i++ {
			_, _ = fmt.Fprintf(pw, "deny goal-%d\n", i)
		}
		_ = pw.Close()

		if err := <-loopErr; err != nil {
			t.Fatalf("runControlLoop: %v", err)
		}
	})
}

const fakeConditionalPolicyEngine189Source = `package main

import (
	"bufio"
	"encoding/json"
	"flag"
	"net"
	"os"
)

type decideEnvelope struct {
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
	socket := fs.String("socket", "", "")
	allow := fs.String("allow", "", "")
	_ = allow
	_ = fs.Parse(os.Args[2:])

	_ = os.Remove(*socket)
	ln, err := net.Listen("unix", *socket)
	if err != nil {
		os.Exit(1)
	}
	defer ln.Close()

	targetTask := os.Getenv("FAKE_POLICY_189_TASK")
	markerPath := os.Getenv("FAKE_POLICY_189_MARKER")
	alwaysPause := os.Getenv("FAKE_POLICY_189_ALWAYS_PAUSE") == "1"

	for {
		conn, err := ln.Accept()
		if err != nil {
			return
		}
		go handleConn(conn, targetTask, markerPath, alwaysPause)
	}
}

func handleConn(conn net.Conn, targetTask, markerPath string, alwaysPause bool) {
	defer conn.Close()
	r := bufio.NewReader(conn)
	line, err := r.ReadBytes('\n')
	if err != nil && len(line) == 0 {
		return
	}
	var env decideEnvelope
	_ = json.Unmarshal(line, &env)
	switch env.Op {
	case "ping":
		_, _ = conn.Write([]byte("{\"ok\":true}\n"))
	case "decide":
		action := env.Request.Action.Name
		resID := env.Request.Resource.ID
		// Also support flat decide requests if fields were top-level.
		if action == "" {
			var flat struct {
				Action   struct{ Name string ` + "`json:\"name\"`" + ` } ` + "`json:\"action\"`" + `
				Resource struct{ ID string ` + "`json:\"id\"`" + ` } ` + "`json:\"resource\"`" + `
			}
			_ = json.Unmarshal(line, &flat)
			action = flat.Action.Name
			resID = flat.Resource.ID
		}
		if action == "run-task" && resID == targetTask {
			if alwaysPause {
				_, _ = conn.Write([]byte("{\"decision\":\"require_approval\",\"context\":{\"reason\":\"destructive step requires approval\",\"obligations\":[]}}\n"))
				return
			}
			if markerPath != "" {
				f, openErr := os.OpenFile(markerPath, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0o600)
				if openErr == nil {
					_ = f.Close()
					_, _ = conn.Write([]byte("{\"decision\":\"require_approval\",\"context\":{\"reason\":\"destructive step requires approval\",\"obligations\":[]}}\n"))
					return
				}
			}
		}
		_, _ = conn.Write([]byte("{\"decision\":\"allow\",\"context\":{\"reason\":\"allowed\",\"obligations\":[]}}\n"))
	default:
		_, _ = conn.Write([]byte("{\"error\":{\"code\":\"bad_op\",\"message\":\"unknown\"}}\n"))
	}
}
`

func buildFakeConditionalPolicyEngine189(t *testing.T) string {
	t.Helper()
	dir := t.TempDir()
	src := filepath.Join(dir, "main.go")
	if err := os.WriteFile(src, []byte(fakeConditionalPolicyEngine189Source), 0o600); err != nil {
		t.Fatalf("write fake policy engine source: %v", err)
	}
	bin := filepath.Join(dir, "policy-engine")
	if runtime.GOOS == "windows" {
		bin += ".exe"
	}
	cmd := exec.Command("go", "build", "-o", bin, src)
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("build fake policy engine: %v\n%s", err, string(out))
	}
	return bin
}

func writeFakeExecSandboxScript189(t *testing.T) string {
	t.Helper()
	scriptPath := filepath.Join(t.TempDir(), "exec-sandbox")
	script := "#!/bin/sh\ncat >/dev/null\nprintf '{\"exit_code\":0,\"stdout\":\"\",\"stderr\":\"\",\"sandbox_status\":{\"sandbox_id\":\"fake-189\",\"tier\":\"bubblewrap\",\"status\":\"clean\",\"duration_ms\":1}}\\n'\n"
	if err := os.WriteFile(scriptPath, []byte(script), 0o755); err != nil { //nolint:gosec // executable test fixture
		t.Fatalf("write fake exec-sandbox script: %v", err)
	}
	return scriptPath
}

// orderingAuditSink189 wraps a real FakeSink and deterministic-orders the initial
// concurrent goroutine startup so sub-goal "goal-1-0" enters the single-worker
// semaphore ahead of "goal-1-1" without touching production dispatch code.
type orderingAuditSink189 struct {
	inner     *audit.FakeSink
	firstDone chan struct{}
	once      sync.Once
}

func newOrderingAuditSink189() *orderingAuditSink189 {
	return &orderingAuditSink189{
		inner:     audit.NewFakeSink(),
		firstDone: make(chan struct{}),
	}
}

func (s *orderingAuditSink189) releaseSibling() {
	s.once.Do(func() { close(s.firstDone) })
}

func (s *orderingAuditSink189) Append(ev audit.AuditEvent) error {
	err := s.inner.Append(ev)
	if ev.Action == audit.ActionSpawnDecided && ev.TaskID == "goal-1-1" {
		select {
		case <-s.firstDone:
		case <-time.After(3 * time.Second):
		}
	}
	return err
}

func (s *orderingAuditSink189) Seal() error {
	return s.inner.Seal()
}

type subGoalL5Harness189 struct {
	runStoreDir string
	ollamaCalls *atomic.Int32
	auditSink   *orderingAuditSink189
	stdout      *syncBuffer
	stderr      *syncBuffer
	pw          *io.PipeWriter
	oc          orchestrateConfig
	loopErr     chan error
	cleanup     func()
}

func setupSubGoalL5Harness189(t *testing.T, policyBin string, approvalTimeout string) *subGoalL5Harness189 {
	t.Helper()
	writeSigningKeyFile(t)

	var ollamaCalls atomic.Int32
	ollamaSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		ollamaCalls.Add(1)
		w.Header().Set("Content-Type", "application/json")
		_, _ = io.WriteString(w, `{"model":"qwen3:8b","message":{"role":"assistant","content":"# General Task Artifact\n\nCompleted cleanly.\n"},"done":true}`)
	}))
	t.Cleanup(ollamaSrv.Close)

	fakeSandbox := writeFakeExecSandboxScript189(t)
	emptyTaskRoot := t.TempDir() // Real directory containing NO goal-1-0 markdown file!
	runStoreDir := t.TempDir()
	markerPath := filepath.Join(t.TempDir(), "goal-1-0-paused.marker")

	t.Setenv(runtimewiring.EnvTaskRoot, emptyTaskRoot)
	t.Setenv(runtimewiring.EnvWorktree, t.TempDir())
	t.Setenv(runtimewiring.EnvPublishRemote, "artifact://local")
	t.Setenv(runtimewiring.EnvRunTimeout, "30s")
	t.Setenv(runtimewiring.EnvMaxAttempts, "1")
	t.Setenv(runtimewiring.EnvExecSandboxBin, fakeSandbox)
	t.Setenv(runtimewiring.EnvPolicyBin, policyBin)
	t.Setenv("FAKE_POLICY_189_TASK", "goal-1-0")
	t.Setenv("FAKE_POLICY_189_MARKER", markerPath)
	t.Setenv("AGENT_BUILDER_REGISTRY_LOCAL_OLLAMA_ENABLED", "true")
	t.Setenv("AGENT_BUILDER_REGISTRY_LOCAL_OLLAMA_HARNESS", "ollama-native")
	t.Setenv("AGENT_BUILDER_REGISTRY_LOCAL_OLLAMA_ENDPOINT", ollamaSrv.URL)
	t.Setenv("AGENT_BUILDER_REGISTRY_LOCAL_OLLAMA_MODEL", "qwen3:8b")
	t.Setenv("AGENT_BUILDER_REGISTRY_LOCAL_OLLAMA_CAPABILITY_TIER", "1")
	t.Setenv("AGENT_BUILDER_REGISTRY_LOCAL_OLLAMA_COST_WEIGHT", "1")

	t.Setenv(EnvIntake, "auto")
	t.Setenv(EnvRequireApproval, "false")
	t.Setenv(EnvGoalMaxAttempts, "3")
	t.Setenv(EnvMaxWorkers, "1")
	t.Setenv(EnvRunStoreDir, runStoreDir)
	if approvalTimeout != "" {
		t.Setenv(EnvApprovalTimeout, approvalTimeout)
	}
	t.Setenv(EnvGoalID, "goal-1")
	t.Setenv(EnvGoalSpec, "general-task: draft release notes\ngeneral-task: draft changelog")

	pr, pw := io.Pipe()
	var stdout, stderr syncBuffer
	sink := newOrderingAuditSink189()
	ctx, cancel := context.WithCancel(context.Background())

	oc, assembleCleanup, err := assembleOrchestrate(Config{
		Stdin:  pr,
		Stdout: &stdout,
		Stderr: &stderr,
	}, assembleOverrides{
		ctx:       ctx,
		auditSink: sink,
	})
	if err != nil {
		cancel()
		t.Fatalf("assembleOrchestrate: %v", err)
	}

	// Release sibling ordering latch as soon as goal-1-0 records its pending approval.
	go func() {
		deadline := time.Now().Add(4 * time.Second)
		for time.Now().Before(deadline) {
			if oc.orch.HasPendingSubGoalApproval("goal-1") {
				sink.releaseSibling()
				return
			}
			time.Sleep(2 * time.Millisecond)
		}
		sink.releaseSibling()
	}()

	loopErr := make(chan error, 1)
	go func() {
		loopErr <- runControlLoop(ctx, oc)
	}()

	return &subGoalL5Harness189{
		runStoreDir: runStoreDir,
		ollamaCalls: &ollamaCalls,
		auditSink:   sink,
		stdout:      &stdout,
		stderr:      &stderr,
		pw:          pw,
		oc:          oc,
		loopErr:     loopErr,
		cleanup: func() {
			_ = pw.Close()
			cancel()
			assembleCleanup()
		},
	}
}

// TestTC189_03_LiveControlLoopSubGoalRequireApprovalAndResume verifies TC-189-03:
// full live assembleOrchestrate + runControlLoop + runtime.Run + policy-engine
// sub-goal require_approval pause (with non-empty TaskRoot containing no goal-1-0
// markdown file, maxAttempts=3, MAX_WORKERS=1) followed by "approve goal-1 goal-1-0"
// resuming BOTH goal-1-0 and halted sibling goal-1-1 to completion.
func TestTC189_03_LiveControlLoopSubGoalRequireApprovalAndResume(t *testing.T) {
	policyBin := buildFakeConditionalPolicyEngine189(t)
	h := setupSubGoalL5Harness189(t, policyBin, "")
	defer h.cleanup()

	// (a) Wait for goal-1 to pause in StateAwaitingApproval on goal-1-0.
	waitForCondition189(t, 5*time.Second, "goal-1 sub-goal StateAwaitingApproval", func() bool {
		st, ok := h.oc.registry.Get("goal-1")
		return ok && st.State == orchestrator.StateAwaitingApproval && h.oc.orch.HasPendingSubGoalApproval("goal-1")
	})

	if got := h.ollamaCalls.Load(); got != 0 {
		t.Fatalf("ollamaCalls while paused = %d, want 0 (box must not execute on require_approval or halted sibling)", got)
	}

	store, err := runstore.NewFileStore(h.runStoreDir)
	if err != nil {
		t.Fatalf("NewFileStore: %v", err)
	}
	recPaused, ok, err := store.Load("goal-1")
	if err != nil || !ok {
		t.Fatalf("store.Load(goal-1) while paused: ok=%v err=%v", ok, err)
	}
	if recPaused.Attempt != 1 {
		t.Fatalf("paused Record.Attempt = %d, want 1 (ConfirmAndPlanToCompletion must short-circuit retry loop)", recPaused.Attempt)
	}
	if recPaused.Status != runstore.StatusAwaitingApproval {
		t.Fatalf("paused Record.Status = %q, want %q", recPaused.Status, runstore.StatusAwaitingApproval)
	}
	if len(recPaused.Pending) != 1 || recPaused.Pending[0].TaskID != "goal-1-0" {
		t.Fatalf("paused Record.Pending = %+v, want [goal-1-0]", recPaused.Pending)
	}

	outPaused := h.stdout.String()
	if !strings.Contains(outPaused, "approve goal-1 goal-1-0") {
		t.Errorf("paused stdout %q missing sub-goal approval prompt naming 'approve goal-1 goal-1-0'", outPaused)
	}
	if strings.Contains(outPaused, "worker completed sub-goal") {
		t.Errorf("paused stdout %q falsely reported worker completion on require_approval halt", outPaused)
	}
	for _, ev := range h.auditSink.inner.Events() {
		if ev.Action == audit.ActionCompletion && ev.TaskID == "goal-1" {
			t.Fatalf("premature ActionCompletion emitted while paused on sub-goal approval")
		}
	}

	// (b) Deliver 3-token sub-goal approval over stdin -> resumes goal-1-0 AND halted sibling goal-1-1.
	_, _ = io.WriteString(h.pw, "approve goal-1 goal-1-0\n")
	_ = h.pw.Close()

	if err := <-h.loopErr; err != nil {
		t.Fatalf("runControlLoop: %v (stderr: %s)", err, h.stderr.String())
	}

	if got := h.ollamaCalls.Load(); got != 2 {
		t.Fatalf("ollamaCalls after approve = %d, want 2 (both goal-1-0 and halted sibling goal-1-1 must execute)", got)
	}

	stDone, ok := h.oc.registry.Get("goal-1")
	if !ok || stDone.State != orchestrator.StateDone {
		t.Fatalf("final registry state = %+v (ok=%v), want StateDone", stDone, ok)
	}

	storeAfter, err := runstore.NewFileStore(h.runStoreDir)
	if err != nil {
		t.Fatalf("NewFileStore(after): %v", err)
	}
	recDone, ok, err := storeAfter.Load("goal-1")
	if err != nil || !ok {
		t.Fatalf("storeAfter.Load(goal-1): ok=%v err=%v", ok, err)
	}
	if recDone.Status != runstore.StatusCompleted || len(recDone.Pending) != 0 {
		t.Fatalf("final RunStore = {Status:%q Pending:%+v}, want StatusCompleted with empty Pending",
			recDone.Status, recDone.Pending)
	}
	completedSubGoals := map[string]bool{}
	for _, a := range recDone.Attempts {
		if a.Status == runstore.StatusCompleted {
			completedSubGoals[a.TaskID] = true
		}
	}
	if !completedSubGoals["goal-1-0"] || !completedSubGoals["goal-1-1"] {
		t.Errorf("completed sub-goals in RunStore = %v, want both goal-1-0 and goal-1-1; attempts=%+v",
			completedSubGoals, recDone.Attempts)
	}

	completions := 0
	for _, ev := range h.auditSink.inner.Events() {
		if ev.Action == audit.ActionCompletion && ev.TaskID == "goal-1" {
			completions++
		}
	}
	if completions != 1 {
		t.Errorf("ActionCompletion audit events for goal-1 = %d, want 1", completions)
	}
	if !strings.Contains(h.stdout.String(), "resolved after approval: completed") || strings.Count(h.stdout.String(), "[OK]") != 2 {
		t.Errorf("final stdout %q missing 2-sub-goal PlanResult summary", h.stdout.String())
	}
}

// TestTC189_04_LiveControlLoopSubGoalDenyFinalizesFailed verifies TC-189-04:
// denying a paused sub-goal ("deny goal-1 goal-1-0") dispatches neither goal-1-0
// nor halted sibling goal-1-1, marks goal-1-0 needs-human and RunStore StatusFailed
// with empty Pending, transitions StatusRegistry to StateFailed, and emits the
// final failure summary once.
func TestTC189_04_LiveControlLoopSubGoalDenyFinalizesFailed(t *testing.T) {
	policyBin := buildFakeConditionalPolicyEngine189(t)
	h := setupSubGoalL5Harness189(t, policyBin, "")
	defer h.cleanup()

	waitForCondition189(t, 5*time.Second, "goal-1 sub-goal StateAwaitingApproval", func() bool {
		st, ok := h.oc.registry.Get("goal-1")
		return ok && st.State == orchestrator.StateAwaitingApproval && h.oc.orch.HasPendingSubGoalApproval("goal-1")
	})

	_, _ = io.WriteString(h.pw, "deny goal-1 goal-1-0\n")
	_ = h.pw.Close()

	if err := <-h.loopErr; err != nil {
		t.Fatalf("runControlLoop: %v (stderr: %s)", err, h.stderr.String())
	}

	if got := h.ollamaCalls.Load(); got != 0 {
		t.Fatalf("ollamaCalls after deny = %d, want 0 (neither goal-1-0 nor halted goal-1-1 may execute)", got)
	}

	if st, ok := h.oc.registry.Get("goal-1"); !ok || st.State != orchestrator.StateFailed {
		t.Errorf("registry state after deny = %+v (ok=%v), want StateFailed", st, ok)
	}

	storeAfter, err := runstore.NewFileStore(h.runStoreDir)
	if err != nil {
		t.Fatalf("NewFileStore: %v", err)
	}
	rec, ok, err := storeAfter.Load("goal-1")
	if err != nil || !ok {
		t.Fatalf("storeAfter.Load(goal-1): ok=%v err=%v", ok, err)
	}
	if rec.Status != runstore.StatusFailed {
		t.Errorf("RunStore Status = %q, want %q", rec.Status, runstore.StatusFailed)
	}
	if len(rec.Pending) != 0 {
		t.Errorf("RunStore Pending = %+v, want empty", rec.Pending)
	}
	sawNeedsHuman := false
	for _, a := range rec.Attempts {
		if a.TaskID == "goal-1-0" && a.Status == runstore.StatusNeedsHuman {
			sawNeedsHuman = true
		}
	}
	if !sawNeedsHuman {
		t.Errorf("expected goal-1-0 attempt StatusNeedsHuman; attempts=%+v", rec.Attempts)
	}

	out := h.stdout.String()
	if got := strings.Count(out, "resolved after approval: failed"); got != 1 {
		t.Errorf("failure resolution summary count = %d, want 1; stdout=%q", got, out)
	}
	if !strings.Contains(out, "[FAIL]") {
		t.Errorf("failure resolution summary %q missing [FAIL] sub-goal outcome", out)
	}
}

// TestTC189_05_IdleTimeoutSweepEscalatesPendingApproval verifies TC-189-05:
// while parked in drainPostHandle with zero inbound commands arriving, the
// periodic background sweep escalates an overdue pending approval exactly once
// (PendingApproval.Escalated == true).
func TestTC189_05_IdleTimeoutSweepEscalatesPendingApproval(t *testing.T) {
	policyBin := buildFakeConditionalPolicyEngine189(t)
	h := setupSubGoalL5Harness189(t, policyBin, "30ms")
	defer h.cleanup()

	waitForCondition189(t, 5*time.Second, "goal-1 sub-goal StateAwaitingApproval", func() bool {
		return h.oc.orch.HasPendingSubGoalApproval("goal-1")
	})

	// Send zero commands for 150ms; background ticker must fire and escalate once.
	time.Sleep(150 * time.Millisecond)

	out := h.stdout.String()
	if got := strings.Count(out, "Approval timeout:"); got != 1 {
		t.Fatalf("idle timeout escalation count = %d, want 1; stdout=%q", got, out)
	}
	if !strings.Contains(out, "goal-1") || !strings.Contains(out, "goal-1-0") {
		t.Errorf("timeout escalation output %q must name goal-1 and goal-1-0", out)
	}

	store, err := runstore.NewFileStore(h.runStoreDir)
	if err != nil {
		t.Fatalf("NewFileStore: %v", err)
	}
	rec, ok, err := store.Load("goal-1")
	if err != nil || !ok || len(rec.Pending) != 1 || !rec.Pending[0].Escalated {
		t.Fatalf("RunStore pending after idle sweep = %+v (ok=%v err=%v), want Escalated=true",
			rec.Pending, ok, err)
	}

	// Cleanly finish the parked actor.
	_, _ = io.WriteString(h.pw, "deny goal-1 goal-1-0\n")
	_ = h.pw.Close()
	if err := <-h.loopErr; err != nil {
		t.Fatalf("runControlLoop: %v", err)
	}
}

// TestTC189_07_PlanApprovalRetryContinuationRegression verifies TC-189-07:
// when AGENT_BUILDER_GOAL_MAX_ATTEMPTS=2 and AGENT_BUILDER_REQUIRE_APPROVAL=true,
// a plan approved via "approve goal-1" whose worker fails on attempt 1 re-plans
// attempt 2 (pausing again for operator approval rather than silently dropping
// the retry budget) and completes cleanly when attempt 2 is approved.
func TestTC189_07_PlanApprovalRetryContinuationRegression(t *testing.T) {
	writeSigningKeyFile(t)
	setBaseConfigEnv(t)

	runStoreDir := t.TempDir()
	t.Setenv(EnvRunStoreDir, runStoreDir)
	t.Setenv(EnvIntake, "auto")
	t.Setenv(EnvRequireApproval, "true")
	t.Setenv(EnvGoalMaxAttempts, "2")

	prevWorker := runWorker
	defer func() { runWorker = prevWorker }()

	var calls atomic.Int32
	runWorker = func(_ context.Context, _ runtimewiring.Config, _ io.Writer) error {
		n := calls.Add(1)
		if n == 1 {
			return errors.New("attempt 1 worker failure")
		}
		return nil
	}

	pr, pw := io.Pipe()
	var stdout, stderr syncBuffer
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	oc, cleanup, err := assembleOrchestrate(Config{
		Stdin:  pr,
		Stdout: &stdout,
		Stderr: &stderr,
	}, assembleOverrides{
		ctx:          ctx,
		policyClient: &perActionPolicy{spawnPlan: policy.DecisionAllow, spawnWorker: map[string]policy.Decision{}},
	})
	if err != nil {
		t.Fatalf("assembleOrchestrate: %v", err)
	}
	defer cleanup()

	loopErr := make(chan error, 1)
	go func() {
		loopErr <- runControlLoop(ctx, oc)
	}()

	_, _ = io.WriteString(pw, "coding-agent: recover across plan approvals in github.com/example/repo\n")
	waitForCondition189(t, 3*time.Second, "attempt 1 awaiting approval", func() bool {
		return oc.orch.HasPendingPlan("goal-1")
	})

	// Approve attempt 1 -> fails worker -> ContinueAfterResumeFailure re-plans attempt 2 and pauses for approval.
	_, _ = io.WriteString(pw, "approve goal-1\n")
	waitForCondition189(t, 3*time.Second, "attempt 2 awaiting approval", func() bool {
		return calls.Load() == 1 && oc.orch.HasPendingPlan("goal-1")
	})

	// Approve attempt 2 -> succeeds.
	_, _ = io.WriteString(pw, "approve goal-1\n")
	_ = pw.Close()

	if err := <-loopErr; err != nil {
		t.Fatalf("runControlLoop: %v", err)
	}
	if got := calls.Load(); got != 2 {
		t.Fatalf("worker calls = %d, want 2", got)
	}

	store, err := runstore.NewFileStore(runStoreDir)
	if err != nil {
		t.Fatalf("NewFileStore: %v", err)
	}
	rec, ok, err := store.Load("goal-1")
	if err != nil || !ok || rec.Attempt != 2 || rec.Status != runstore.StatusCompleted {
		t.Fatalf("final RunStore = {Attempt:%d Status:%q ok:%v err:%v}, want Attempt=2 StatusCompleted",
			rec.Attempt, rec.Status, ok, err)
	}
}
