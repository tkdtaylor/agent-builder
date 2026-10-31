package cli

// Task 179: Live control loop sustained autonomy integration tests (TC-179-02, TC-179-03, TC-179-04).

import (
	"bytes"
	"context"
	"errors"
	"io"
	"strings"
	"sync"
	"testing"

	"github.com/tkdtaylor/agent-builder/internal/policy"
	"github.com/tkdtaylor/agent-builder/internal/runstore"
	runtimewiring "github.com/tkdtaylor/agent-builder/internal/runtime"
)

// TC-179-02: Live runControlLoop recovers on attempt 2 when AGENT_BUILDER_GOAL_MAX_ATTEMPTS=2.
func TestTC179_02_LiveControlLoop_RecoversOnAttempt2(t *testing.T) {
	writeSigningKeyFile(t)
	setBaseConfigEnv(t)

	runStoreDir := t.TempDir()
	t.Setenv(EnvRunStoreDir, runStoreDir)
	t.Setenv(EnvGoalMaxAttempts, "2")
	t.Setenv(EnvGoalID, "goal-179-02")
	t.Setenv(EnvGoalSpec, "build recovery service")

	runOrchestrateOverrides = assembleOverrides{
		policyClient: &perActionPolicy{spawnPlan: policy.DecisionAllow, spawnWorker: map[string]policy.Decision{}},
	}
	defer func() { runOrchestrateOverrides = assembleOverrides{} }()

	prevWorker := runWorker
	defer func() { runWorker = prevWorker }()

	var mu sync.Mutex
	calls := 0
	runWorker = func(_ context.Context, _ runtimewiring.Config, _ io.Writer) error {
		mu.Lock()
		defer mu.Unlock()
		calls++
		if calls == 1 {
			return errors.New("injected: attempt 1 failure")
		}
		return nil
	}

	var stdout, stderr bytes.Buffer
	code := runOrchestrate(Config{
		Stdin:  strings.NewReader(""),
		Stdout: &stdout,
		Stderr: &stderr,
	}, nil)

	if code != ExitOK {
		t.Fatalf("runOrchestrate exit code = %d (stderr: %s), want ExitOK", code, stderr.String())
	}

	mu.Lock()
	gotCalls := calls
	mu.Unlock()
	if gotCalls != 2 {
		t.Fatalf("runWorker called %d times, want 2", gotCalls)
	}

	store, err := runstore.NewFileStore(runStoreDir)
	if err != nil {
		t.Fatalf("NewFileStore: %v", err)
	}
	rec, ok, err := store.Load("goal-179-02")
	if err != nil || !ok {
		t.Fatalf("store.Load(goal-179-02): ok=%v, err=%v", ok, err)
	}
	if rec.Attempt != 2 {
		t.Errorf("store Record.Attempt = %d, want 2", rec.Attempt)
	}
	if rec.Status != runstore.StatusCompleted {
		t.Errorf("store Record.Status = %s, want %s", rec.Status, runstore.StatusCompleted)
	}

	if !strings.Contains(stdout.String(), "[OK]") {
		t.Errorf("stdout output = %q, want it to contain '[OK]'", stdout.String())
	}
}

// TC-179-03: Live runControlLoop escalates once when all AGENT_BUILDER_GOAL_MAX_ATTEMPTS=2 attempts fail.
func TestTC179_03_LiveControlLoop_EscalatesWhenAllAttemptsFail(t *testing.T) {
	writeSigningKeyFile(t)
	setBaseConfigEnv(t)

	runStoreDir := t.TempDir()
	t.Setenv(EnvRunStoreDir, runStoreDir)
	t.Setenv(EnvGoalMaxAttempts, "2")
	t.Setenv(EnvGoalID, "goal-179-03")
	t.Setenv(EnvGoalSpec, "build failing service")

	runOrchestrateOverrides = assembleOverrides{
		policyClient: &perActionPolicy{spawnPlan: policy.DecisionAllow, spawnWorker: map[string]policy.Decision{}},
	}
	defer func() { runOrchestrateOverrides = assembleOverrides{} }()

	prevWorker := runWorker
	defer func() { runWorker = prevWorker }()

	var mu sync.Mutex
	calls := 0
	runWorker = func(_ context.Context, _ runtimewiring.Config, _ io.Writer) error {
		mu.Lock()
		defer mu.Unlock()
		calls++
		return errors.New("injected: always fail")
	}

	var stdout, stderr bytes.Buffer
	code := runOrchestrate(Config{
		Stdin:  strings.NewReader(""),
		Stdout: &stdout,
		Stderr: &stderr,
	}, nil)

	if code != ExitOK {
		t.Fatalf("runOrchestrate exit code = %d (stderr: %s), want ExitOK", code, stderr.String())
	}

	mu.Lock()
	gotCalls := calls
	mu.Unlock()
	if gotCalls != 2 {
		t.Fatalf("runWorker called %d times, want exactly 2", gotCalls)
	}

	out := stdout.String()
	if !strings.Contains(out, "needs-human") {
		t.Errorf("stdout %q does not contain 'needs-human' escalation report", out)
	}
	if strings.Count(out, "needs-human:") != 1 {
		t.Errorf("stdout contains %d needs-human escalation lines, want exactly 1", strings.Count(out, "needs-human:"))
	}

	store, err := runstore.NewFileStore(runStoreDir)
	if err != nil {
		t.Fatalf("NewFileStore: %v", err)
	}
	rec, ok, err := store.Load("goal-179-03")
	if err != nil || !ok {
		t.Fatalf("store.Load(goal-179-03): ok=%v, err=%v", ok, err)
	}
	if rec.Attempt != 2 {
		t.Errorf("store Record.Attempt = %d, want 2", rec.Attempt)
	}
	if rec.Status != runstore.StatusFailed {
		t.Errorf("store Record.Status = %s, want %s", rec.Status, runstore.StatusFailed)
	}
}

// TC-179-04: AGENT_BUILDER_GOAL_MAX_ATTEMPTS=1 stops after one failed attempt.
func TestTC179_04_LiveControlLoop_MaxAttempts1StopsAfterOneAttempt(t *testing.T) {
	writeSigningKeyFile(t)
	setBaseConfigEnv(t)

	runStoreDir := t.TempDir()
	t.Setenv(EnvRunStoreDir, runStoreDir)
	t.Setenv(EnvGoalMaxAttempts, "1")
	t.Setenv(EnvGoalID, "goal-179-04")
	t.Setenv(EnvGoalSpec, "single attempt fail")

	runOrchestrateOverrides = assembleOverrides{
		policyClient: &perActionPolicy{spawnPlan: policy.DecisionAllow, spawnWorker: map[string]policy.Decision{}},
	}
	defer func() { runOrchestrateOverrides = assembleOverrides{} }()

	prevWorker := runWorker
	defer func() { runWorker = prevWorker }()

	var mu sync.Mutex
	calls := 0
	runWorker = func(_ context.Context, _ runtimewiring.Config, _ io.Writer) error {
		mu.Lock()
		defer mu.Unlock()
		calls++
		return errors.New("injected: fail attempt 1")
	}

	var stdout, stderr bytes.Buffer
	code := runOrchestrate(Config{
		Stdin:  strings.NewReader(""),
		Stdout: &stdout,
		Stderr: &stderr,
	}, nil)

	if code != ExitOK {
		t.Fatalf("runOrchestrate exit code = %d (stderr: %s), want ExitOK", code, stderr.String())
	}

	mu.Lock()
	gotCalls := calls
	mu.Unlock()
	if gotCalls != 1 {
		t.Fatalf("runWorker called %d times, want exactly 1", gotCalls)
	}
}
