package orchestrator_test

// Task 179: TC-179-01: ConfirmAndPlanToCompletion retries on terminal failure and respects approval pause.

import (
	"context"
	"strings"
	"testing"

	"github.com/tkdtaylor/agent-builder/internal/orchestrator"
	"github.com/tkdtaylor/agent-builder/internal/runstore"
	"github.com/tkdtaylor/agent-builder/internal/supervisor"
)

// TC-179-01 (a): ConfirmAndPlanToCompletion with maxAttempts=3 where attempt 1 fails
// and attempt 2 succeeds. Planner is called twice with folded failure text on call 2,
// and RunStore records Attempt == 2.
func TestTC179_01a_ConfirmAndPlanToCompletion_RetriesAndPersistsAttempt(t *testing.T) {
	dir := t.TempDir()
	store, err := runstore.NewFileStore(dir)
	if err != nil {
		t.Fatalf("runstore: %v", err)
	}
	planner := &countingPlanner{plan: orchestrator.Plan{SubGoals: codingSubGoals("s1")}}
	rep := &capturingReporter{}
	disp := &failCountDispatch{failUntil: 1, detail: "sub-goal failed: test error"}
	o := newRTCOrchestrator(planner, rep, disp.fn, orchestrator.WithRunStore(store))

	res, err := o.ConfirmAndPlanToCompletion(context.Background(), supervisor.Task{ID: "g179a", Spec: "build service"}, 3)
	if err != nil {
		t.Fatalf("ConfirmAndPlanToCompletion: %v", err)
	}
	if res.HasTerminalFailure() {
		t.Errorf("expected success on attempt 2, got terminal failure")
	}
	if planner.callCount() != 2 {
		t.Fatalf("Planner invoked %d times, want 2", planner.callCount())
	}
	first, second := planner.goalAt(0), planner.goalAt(1)
	if first == second {
		t.Errorf("second plan goal text unchanged (%q); want folded failure detail", second)
	}
	if !strings.Contains(second, "test error") {
		t.Errorf("second plan goal text = %q, want folded failure detail 'test error'", second)
	}
	rec, ok, err := store.Load("g179a")
	if err != nil || !ok {
		t.Fatalf("store.Load failed: ok=%v, err=%v", ok, err)
	}
	if rec.Attempt != 2 {
		t.Errorf("store Record.Attempt = %d, want 2", rec.Attempt)
	}
}

// TC-179-01 (b): ConfirmAndPlanToCompletion with WithRequireApproval(true).
// Pauses in StateAwaitingApproval after 1 planner call without looping.
func TestTC179_01b_ConfirmAndPlanToCompletion_PausesAwaitingApprovalWithoutLooping(t *testing.T) {
	planner := &countingPlanner{plan: orchestrator.Plan{SubGoals: codingSubGoals("s1")}}
	rep := &capturingReporter{}
	disp := &failCountDispatch{failUntil: -1, detail: "should not be called"}
	reg := orchestrator.NewStatusRegistry()
	o := newRTCOrchestrator(planner, rep, disp.fn, orchestrator.WithRequireApproval(true), orchestrator.WithStatusRegistry(reg))

	res, err := o.ConfirmAndPlanToCompletion(context.Background(), supervisor.Task{ID: "g179b", Spec: "require approval goal"}, 3)
	if err != nil {
		t.Fatalf("ConfirmAndPlanToCompletion: %v", err)
	}
	if len(res.Outcomes) != 0 {
		t.Errorf("expected 0 outcomes when paused for approval, got %d", len(res.Outcomes))
	}
	if planner.callCount() != 1 {
		t.Errorf("Planner invoked %d times, want 1 (must not loop when paused for approval)", planner.callCount())
	}
	st, ok := reg.Get("g179b")
	if !ok || st.State != orchestrator.StateAwaitingApproval {
		t.Errorf("registry state = %v (ok=%v), want StateAwaitingApproval", st.State, ok)
	}
}
