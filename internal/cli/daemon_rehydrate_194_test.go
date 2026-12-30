package cli

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/tkdtaylor/agent-builder/internal/orchestrator"
	"github.com/tkdtaylor/agent-builder/internal/runstore"
	runtimewiring "github.com/tkdtaylor/agent-builder/internal/runtime"
	"github.com/tkdtaylor/agent-builder/internal/supervisor"
)

type tc194ErrRunStore struct {
	err error
}

func (s tc194ErrRunStore) Save(runstore.Record) error {
	return s.err
}

func (s tc194ErrRunStore) Load(string) (runstore.Record, bool, error) {
	return runstore.Record{}, false, s.err
}

func (s tc194ErrRunStore) ListInFlight() ([]runstore.Record, error) {
	return nil, s.err
}

func (s tc194ErrRunStore) Delete(string) error {
	return s.err
}

func (s tc194ErrRunStore) Compact() error {
	return s.err
}

func tc194MarshalPlan(t *testing.T, goalID, goalSpec, taskID string) json.RawMessage {
	t.Helper()
	p := orchestrator.Plan{
		GoalID: goalID,
		Goal:   goalSpec,
		SubGoals: []orchestrator.SubGoal{
			{
				RecipeName: orchestrator.DefaultRecipeName,
				Task:       supervisor.Task{ID: taskID, Spec: goalSpec},
			},
		},
	}
	raw, err := json.Marshal(p)
	if err != nil {
		t.Fatalf("marshal plan %q: %v", goalID, err)
	}
	return raw
}

func tc194WaitForReport(t *testing.T, rep *spyReporter, timeout time.Duration, match func(string) bool) string {
	t.Helper()
	deadline := time.Now().Add(timeout)
	for time.Now().Before(deadline) {
		for _, txt := range rep.all() {
			if match(txt) {
				return txt
			}
		}
		time.Sleep(5 * time.Millisecond)
	}
	t.Fatalf("timed out after %s waiting for matching report; got reports=%v", timeout, rep.all())
	return ""
}

func tc194WaitForState(t *testing.T, reg *orchestrator.StatusRegistry, goalID string, want orchestrator.GoalState, timeout time.Duration) {
	t.Helper()
	deadline := time.Now().Add(timeout)
	for time.Now().Before(deadline) {
		if gs, ok := reg.Get(goalID); ok && gs.State == want {
			return
		}
		time.Sleep(5 * time.Millisecond)
	}
	gs, ok := reg.Get(goalID)
	t.Fatalf("goal %q state = (%v, found=%v), want %v within %s", goalID, gs.State, ok, want, timeout)
}

// TC-194-05: daemon rehydration distinguishes StatusRunning, StatusAwaitingApproval,
// and StatusNeedsHuman (plus PlanStore pending plans) without blocking intake, and
// fails loud on a corrupted journal.jsonl.
func TestTC194_05_DaemonRehydrationStatusAwareAndNonBlocking(t *testing.T) {
	t.Run("a_running_awaiting_approval_and_needs_human_records", func(t *testing.T) {
		lockPath := filepath.Join(t.TempDir(), "daemon.lock")
		t.Setenv(EnvDaemonLock, lockPath)
		t.Setenv(EnvInbound, inboundEnv)
		t.Setenv(EnvGoalSpec, "")
		t.Setenv(EnvSchedulePath, "")

		storeDir := t.TempDir()
		store, err := runstore.NewFileStore(storeDir)
		if err != nil {
			t.Fatalf("TC-194-05: NewFileStore: %v", err)
		}

		now := time.Now().UTC()
		if err := store.Save(runstore.Record{
			GoalID: "goal-run",
			Goal:   "resume running goal",
			Plan:   tc194MarshalPlan(t, "goal-run", "resume running goal", "goal-run-0"),
			Status: runstore.StatusRunning,
		}); err != nil {
			t.Fatalf("seed goal-run: %v", err)
		}
		if err := store.Save(runstore.Record{
			GoalID: "goal-wait",
			Goal:   "resume awaiting sub-goal approval",
			Plan:   tc194MarshalPlan(t, "goal-wait", "resume awaiting sub-goal approval", "goal-wait-0"),
			Status: runstore.StatusAwaitingApproval,
			Pending: []runstore.PendingApproval{
				{TaskID: "goal-wait-0", Reason: "policy: requires human approval", RequestedAt: now},
			},
			Attempts: []runstore.AttemptState{
				{TaskID: "goal-wait-0", Attempt: 1, Status: runstore.StatusAwaitingApproval, Detail: "requires human approval", UpdatedAt: now},
			},
		}); err != nil {
			t.Fatalf("seed goal-wait: %v", err)
		}
		if err := store.Save(runstore.Record{
			GoalID: "goal-human",
			Goal:   "parked human intervention goal",
			Plan:   tc194MarshalPlan(t, "goal-human", "parked human intervention goal", "goal-human-0"),
			Status: runstore.StatusNeedsHuman,
		}); err != nil {
			t.Fatalf("seed goal-human: %v", err)
		}

		// Also pre-seed a PlanStore pending plan not present in RunStore to verify
		// durable PlanStore pending-plan rehydration registers a mailbox + actor.
		planStore := orchestrator.NewMemoryPlanStore()
		planStore.Put(orchestrator.Plan{
			GoalID: "goal-plan-wait",
			Goal:   "coding-agent: plan-level pending goal",
			SubGoals: []orchestrator.SubGoal{
				{
					RecipeName: orchestrator.DefaultRecipeName,
					Task:       supervisor.Task{ID: "goal-plan-wait-0", Spec: "plan-level pending goal"},
				},
			},
		})

		var mu sync.Mutex
		dispatchCounts := make(map[string]int)
		countFor := func(taskID string) int {
			mu.Lock()
			defer mu.Unlock()
			return dispatchCounts[taskID]
		}

		goalRunStarted := make(chan struct{})
		var goalRunOnce sync.Once
		unblockGoalRun := make(chan struct{})

		goalWaitDispatched := make(chan struct{})
		var goalWaitOnce sync.Once

		reg := orchestrator.NewStatusRegistry()
		rep := &spyReporter{}

		ov := daemonAssembleOK(t)
		ov.source = nil
		ov.messageSource = nil
		ov.runStore = store
		ov.planStore = planStore
		ov.registry = reg
		ov.reporter = rep
		ov.dispatch = func(dctx context.Context, sub orchestrator.SubGoal, _ runtimewiring.Config) error {
			mu.Lock()
			dispatchCounts[sub.Task.ID]++
			mu.Unlock()

			switch sub.Task.ID {
			case "goal-run-0":
				goalRunOnce.Do(func() { close(goalRunStarted) })
				select {
				case <-unblockGoalRun:
					return nil
				case <-dctx.Done():
					return dctx.Err()
				}
			case "goal-wait-0":
				goalWaitOnce.Do(func() { close(goalWaitDispatched) })
				return nil
			default:
				return nil
			}
		}

		pr, pw := io.Pipe()
		t.Cleanup(func() {
			_ = pw.Close()
			_ = pr.Close()
		})

		ctx, cancel := context.WithCancel(context.Background())
		defer cancel()

		var stdout, stderr bytes.Buffer
		done := make(chan int, 1)
		go func() {
			done <- runDaemonWith(Config{
				Stdin:  pr,
				Stdout: &stdout,
				Stderr: &stderr,
			}, nil, ctx, ov)
		}()

		// Wait until goal-run is actively executing and blocked in its worker.
		select {
		case <-goalRunStarted:
		case <-time.After(3 * time.Second):
			t.Fatalf("TC-194-05: goal-run did not start rehydrated worker within 3s; stderr=%q", stderr.String())
		}

		// Before any approval arrives, neither goal-wait nor goal-human nor goal-plan-wait may auto-dispatch.
		if got := countFor("goal-wait-0"); got != 0 {
			t.Fatalf("TC-194-05: goal-wait-0 auto-dispatched %d times before approval, want 0", got)
		}
		if got := countFor("goal-human-0"); got != 0 {
			t.Fatalf("TC-194-05: goal-human-0 dispatched %d times on startup, want 0", got)
		}
		if got := countFor("goal-plan-wait-0"); got != 0 {
			t.Fatalf("TC-194-05: goal-plan-wait-0 auto-dispatched %d times before approval, want 0", got)
		}

		// goal-human must be projected as failed/needs-human and reported to the operator.
		tc194WaitForState(t, reg, "goal-human", orchestrator.StateFailed, 1*time.Second)
		tc194WaitForReport(t, rep, 1*time.Second, func(s string) bool {
			return strings.Contains(s, "goal-human") && strings.Contains(s, "needs-human")
		})

		// 1. Send "status" while goal-run is STILL blocked in its worker: intake must
		// answer immediately without waiting for goal-run to finish.
		if _, err := io.WriteString(pw, "status\n"); err != nil {
			t.Fatalf("TC-194-05: write status command: %v", err)
		}
		fleetTxt := tc194WaitForReport(t, rep, 1500*time.Millisecond, func(s string) bool {
			return strings.Contains(s, "fleet status")
		})
		for _, wantLine := range []string{"goal-run: dispatching", "goal-wait: awaiting-approval", "goal-human: failed"} {
			if !strings.Contains(fleetTxt, wantLine) {
				t.Errorf("TC-194-05: fleet status %q missing %q", fleetTxt, wantLine)
			}
		}

		// 2. Send "approve goal-wait goal-wait-0" while goal-run is STILL blocked:
		// goal-wait's mailbox and approval actor must receive it and complete goal-wait.
		if _, err := io.WriteString(pw, "approve goal-wait goal-wait-0\n"); err != nil {
			t.Fatalf("TC-194-05: write sub-goal approve command: %v", err)
		}
		select {
		case <-goalWaitDispatched:
		case <-time.After(2 * time.Second):
			t.Fatalf("TC-194-05: goal-wait-0 did not dispatch after 'approve goal-wait goal-wait-0'; reports=%v", rep.all())
		}
		tc194WaitForState(t, reg, "goal-wait", orchestrator.StateDone, 2*time.Second)
		waitRec, ok, err := store.Load("goal-wait")
		if err != nil || !ok || waitRec.Status != runstore.StatusCompleted {
			t.Fatalf("TC-194-05: goal-wait store record = (%+v, ok=%v, err=%v), want StatusCompleted", waitRec, ok, err)
		}

		// Also verify the rehydrated PlanStore pending plan completes on 2-token approve.
		if _, err := io.WriteString(pw, "approve goal-plan-wait\n"); err != nil {
			t.Fatalf("TC-194-05: write plan-level approve command: %v", err)
		}
		tc194WaitForState(t, reg, "goal-plan-wait", orchestrator.StateDone, 2*time.Second)

		// 3. Unblock goal-run and verify it completes cleanly while goal-human remains at 0 dispatches.
		close(unblockGoalRun)
		tc194WaitForState(t, reg, "goal-run", orchestrator.StateDone, 2*time.Second)
		runRec, ok, err := store.Load("goal-run")
		if err != nil || !ok || runRec.Status != runstore.StatusCompleted {
			t.Fatalf("TC-194-05: goal-run store record = (%+v, ok=%v, err=%v), want StatusCompleted", runRec, ok, err)
		}
		if got := countFor("goal-human-0"); got != 0 {
			t.Fatalf("TC-194-05: goal-human-0 dispatched %d times, want 0", got)
		}

		cancel()
		select {
		case code := <-done:
			if code != ExitOK {
				t.Fatalf("TC-194-05: daemon exit = %d, want ExitOK; stderr=%q", code, stderr.String())
			}
		case <-time.After(2 * time.Second):
			t.Fatal("TC-194-05: daemon did not shut down within 2s")
		}
	})

	t.Run("b_corrupted_journal_fails_startup_nonzero", func(t *testing.T) {
		// Sub-case 1: corrupted on-disk journal.jsonl via AGENT_BUILDER_RUN_STORE_DIR.
		lockPath := filepath.Join(t.TempDir(), "daemon.lock")
		t.Setenv(EnvDaemonLock, lockPath)
		corruptDir := t.TempDir()
		journalPath := filepath.Join(corruptDir, "journal.jsonl")
		corruptContent := "{\"goal_id\":\"g1\",\"status\":\"running\"}\n{corrupt-json-line\n{\"goal_id\":\"g2\",\"status\":\"running\"}\n"
		if err := os.WriteFile(journalPath, []byte(corruptContent), 0o600); err != nil {
			t.Fatalf("write corrupt journal: %v", err)
		}
		t.Setenv(EnvRunStoreDir, corruptDir)

		loopEntered := false
		setDaemonRunLoop(t, func(context.Context, orchestrateConfig) error {
			loopEntered = true
			return nil
		})

		ov := daemonAssembleOK(t)
		var stderr bytes.Buffer
		code := runDaemonWith(Config{Stdout: discard(), Stderr: &stderr}, nil, context.Background(), ov)
		if code == ExitOK {
			t.Fatalf("TC-194-05(b): expected non-zero exit on corrupted journal.jsonl, got ExitOK")
		}
		if loopEntered {
			t.Error("TC-194-05(b): control loop entered despite corrupted journal.jsonl")
		}
		if !strings.Contains(stderr.String(), "journal") {
			t.Errorf("TC-194-05(b): stderr = %q, want corruption message naming journal", stderr.String())
		}
		if _, err := os.Stat(lockPath); !os.IsNotExist(err) {
			t.Errorf("TC-194-05(b): lock file not removed after corrupt journal failure: %v", err)
		}

		// Sub-case 2: injected RunStore returning error from RehydrateInFlight.
		lockPath2 := filepath.Join(t.TempDir(), "daemon2.lock")
		t.Setenv(EnvDaemonLock, lockPath2)
		t.Setenv(EnvRunStoreDir, "")
		ov2 := daemonAssembleOK(t)
		ov2.runStore = tc194ErrRunStore{err: errors.New("corrupt store index")}
		var stderr2 bytes.Buffer
		code2 := runDaemonWith(Config{Stdout: discard(), Stderr: &stderr2}, nil, context.Background(), ov2)
		if code2 != ExitGeneric {
			t.Fatalf("TC-194-05(b): RehydrateInFlight error exit = %d, want ExitGeneric (%d)", code2, ExitGeneric)
		}
		if loopEntered {
			t.Error("TC-194-05(b): control loop entered despite RehydrateInFlight error")
		}
		if !strings.Contains(stderr2.String(), "corrupt store index") {
			t.Errorf("TC-194-05(b): stderr = %q, want RehydrateInFlight error", stderr2.String())
		}
	})
}
