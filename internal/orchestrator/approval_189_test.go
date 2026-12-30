package orchestrator_test

import (
	"context"
	"strings"
	"sync"
	"testing"

	"github.com/tkdtaylor/agent-builder/internal/audit"
	"github.com/tkdtaylor/agent-builder/internal/orchestrator"
	"github.com/tkdtaylor/agent-builder/internal/policy"
	"github.com/tkdtaylor/agent-builder/internal/runstore"
	"github.com/tkdtaylor/agent-builder/internal/runtime"
	"github.com/tkdtaylor/agent-builder/internal/supervisor"
)

// TestTC189_06_PauseForApprovalPersistsAwaitingAndBlocksCrashRestartDispatch
// verifies TC-189-06: pauseForApproval persists StatusAwaitingApproval (never
// StatusRunning) in RunStore, and across a simulated crash/restart
// RehydrateInFlight surfaces StatusAwaitingApproval while ResumeFromRecord
// refuses to auto-dispatch any unapproved sub-goal.
func TestTC189_06_PauseForApprovalPersistsAwaitingAndBlocksCrashRestartDispatch(t *testing.T) {
	t.Run("plan_level_pause", func(t *testing.T) {
		dir := t.TempDir()
		store1, err := runstore.NewFileStore(dir)
		if err != nil {
			t.Fatalf("NewFileStore(1): %v", err)
		}
		disp1 := &recordingDispatch{}
		reg1 := orchestrator.NewStatusRegistry()
		rep1 := &capturingReporter{}
		plan := orchestrator.Plan{SubGoals: codingSubGoals("g189-a", "g189-b")}

		o1 := orchestrator.New(
			planReturningPlanner{plan: plan},
			&fakePolicy{decision: policy.DecisionAllow},
			rep1,
			runtime.Config{},
			orchestrator.WithRunStore(store1),
			orchestrator.WithDispatchFunc(disp1.fn),
			orchestrator.WithRequireApproval(true),
			orchestrator.WithStatusRegistry(reg1),
			orchestrator.WithAuditSink(audit.NewFakeSink()),
		)

		goal := supervisor.Task{ID: "goal-189", Spec: "implement approval crash safety"}
		reg1.Register(goal.ID, orchestrator.StateQueued)
		if _, err := o1.ConfirmAndPlan(context.Background(), goal); err != nil {
			t.Fatalf("ConfirmAndPlan: %v", err)
		}
		if len(disp1.calls) != 0 {
			t.Fatalf("disp1 calls = %v, want 0 before plan approval", disp1.calls)
		}
		if !o1.HasPendingPlan(goal.ID) {
			t.Fatalf("expected HasPendingPlan(%q) == true", goal.ID)
		}
		if st, ok := reg1.Get(goal.ID); !ok || st.State != orchestrator.StateAwaitingApproval {
			t.Fatalf("registry state = %+v (ok=%v), want %q", st, ok, orchestrator.StateAwaitingApproval)
		}

		// Simulate crash + restart with a brand-new FileStore and Orchestrator on dir.
		store2, err := runstore.NewFileStore(dir)
		if err != nil {
			t.Fatalf("NewFileStore(2): %v", err)
		}
		disp2 := &recordingDispatch{}
		o2 := orchestrator.New(
			planReturningPlanner{plan: plan},
			&fakePolicy{decision: policy.DecisionAllow},
			&capturingReporter{},
			runtime.Config{},
			orchestrator.WithRunStore(store2),
			orchestrator.WithDispatchFunc(disp2.fn),
			orchestrator.WithRequireApproval(true),
			orchestrator.WithAuditSink(audit.NewFakeSink()),
		)

		records, err := orchestrator.RehydrateInFlight(store2)
		if err != nil {
			t.Fatalf("RehydrateInFlight: %v", err)
		}
		if len(records) != 1 {
			t.Fatalf("RehydrateInFlight len = %d, want 1", len(records))
		}
		if records[0].Status != runstore.StatusAwaitingApproval {
			t.Fatalf("rehydrated Record.Status = %q, want %q (must never persist StatusRunning on pause)",
				records[0].Status, runstore.StatusAwaitingApproval)
		}

		if _, err := o2.ResumeFromRecord(context.Background(), records[0]); err == nil {
			t.Fatal("ResumeFromRecord succeeded on StatusAwaitingApproval record; want refusal error")
		} else if !strings.Contains(err.Error(), "awaiting") {
			t.Errorf("ResumeFromRecord error = %q, want substring 'awaiting'", err.Error())
		}
		if len(disp2.calls) != 0 {
			t.Fatalf("ResumeFromRecord dispatched %v on unapproved plan; want 0 dispatches", disp2.calls)
		}
	})

	t.Run("sub_goal_pause", func(t *testing.T) {
		dir := t.TempDir()
		store1, err := runstore.NewFileStore(dir)
		if err != nil {
			t.Fatalf("NewFileStore(1): %v", err)
		}
		plan := orchestrator.Plan{SubGoals: codingSubGoals("sub-a", "sub-b")}
		disp1 := &approvalHookDispatch{
			requireApproval: map[string]bool{"sub-a": true},
			reason:          "policy: destructive command requires human approval",
		}
		o1 := orchestrator.New(
			planReturningPlanner{plan: plan},
			&fakePolicy{decision: policy.DecisionAllow},
			&capturingReporter{},
			runtime.Config{},
			orchestrator.WithRunStore(store1),
			orchestrator.WithDispatchFunc(disp1.fn),
			orchestrator.WithRequireApproval(false),
			orchestrator.WithWorkerSemaphore(orchestrator.NewSemaphore(1)),
			orchestrator.WithAuditSink(audit.NewFakeSink()),
		)
		if _, err := o1.Handle(context.Background(), supervisor.Task{ID: "goal-sub-189", Spec: "run migration"}); err != nil {
			t.Fatalf("Handle: %v", err)
		}

		store2, err := runstore.NewFileStore(dir)
		if err != nil {
			t.Fatalf("NewFileStore(2): %v", err)
		}
		disp2 := &recordingDispatch{}
		o2 := orchestrator.New(
			planReturningPlanner{plan: plan},
			&fakePolicy{decision: policy.DecisionAllow},
			&capturingReporter{},
			runtime.Config{},
			orchestrator.WithRunStore(store2),
			orchestrator.WithDispatchFunc(disp2.fn),
			orchestrator.WithRequireApproval(false),
			orchestrator.WithAuditSink(audit.NewFakeSink()),
		)

		records, err := orchestrator.RehydrateInFlight(store2)
		if err != nil {
			t.Fatalf("RehydrateInFlight: %v", err)
		}
		if len(records) != 1 {
			t.Fatalf("RehydrateInFlight len = %d, want 1", len(records))
		}
		if records[0].Status != runstore.StatusAwaitingApproval || len(records[0].Pending) != 1 {
			t.Fatalf("rehydrated record = {Status:%q Pending:%+v}, want StatusAwaitingApproval with 1 pending item",
				records[0].Status, records[0].Pending)
		}
		if _, err := o2.ResumeFromRecord(context.Background(), records[0]); err == nil {
			t.Fatal("ResumeFromRecord succeeded on sub-goal awaiting-approval record; want refusal error")
		} else if !strings.Contains(err.Error(), "awaiting") {
			t.Errorf("ResumeFromRecord error = %q, want substring 'awaiting'", err.Error())
		}
		if len(disp2.calls) != 0 {
			t.Fatalf("ResumeFromRecord dispatched %v while sub-goal approval pending; want 0", disp2.calls)
		}
	})
}

type firstCallApprovalDispatch struct {
	mu          sync.Mutex
	targetID    string
	reason      string
	hookedOnce  bool
	completions []string
}

func (d *firstCallApprovalDispatch) fn(_ context.Context, sub orchestrator.SubGoal, cfg runtime.Config) error {
	d.mu.Lock()
	shouldPause := sub.Task.ID == d.targetID && !d.hookedOnce
	if shouldPause {
		d.hookedOnce = true
	}
	d.mu.Unlock()

	if shouldPause && cfg.OnRequireApproval != nil {
		cfg.OnRequireApproval(sub.Task, d.reason)
		return nil
	}

	d.mu.Lock()
	d.completions = append(d.completions, sub.Task.ID)
	d.mu.Unlock()
	return nil
}

// TestTC189_03_OrchestratorSubGoalPauseShortCircuitsRetryAndResumesSiblings
// exercises the orchestrator seam for TC-189-03 / REQ-189-03: PlanResult.HasPendingApproval
// short-circuits ConfirmAndPlanToCompletion before HasTerminalFailure without
// burning retries or wiping Record.Pending, and ResumeApproval dispatches both
// the approved sub-goal and halted siblings before emitting ActionCompletion.
func TestTC189_03_OrchestratorSubGoalPauseShortCircuitsRetryAndResumesSiblings(t *testing.T) {
	dir := t.TempDir()
	store, err := runstore.NewFileStore(dir)
	if err != nil {
		t.Fatalf("NewFileStore: %v", err)
	}
	planner := &countingPlanner{plan: orchestrator.Plan{SubGoals: codingSubGoals("sg-a", "sg-b")}}
	rep := &capturingReporter{}
	disp := &firstCallApprovalDispatch{
		targetID: "sg-a",
		reason:   "policy: requires operator approval",
	}
	reg := orchestrator.NewStatusRegistry()
	sink := audit.NewFakeSink()

	o := orchestrator.New(
		planner,
		&fakePolicy{decision: policy.DecisionAllow},
		rep,
		runtime.Config{},
		orchestrator.WithRunStore(store),
		orchestrator.WithDispatchFunc(disp.fn),
		orchestrator.WithRequireApproval(false),
		orchestrator.WithWorkerSemaphore(orchestrator.NewSemaphore(1)),
		orchestrator.WithStatusRegistry(reg),
		orchestrator.WithAuditSink(sink),
		orchestrator.WithGoalMaxAttempts(3),
	)

	goal := supervisor.Task{ID: "goal-rtc-189", Spec: "deploy two-step workflow"}
	reg.Register(goal.ID, orchestrator.StateQueued)

	res, err := o.ConfirmAndPlanToCompletion(context.Background(), goal, 3)
	if err != nil {
		t.Fatalf("ConfirmAndPlanToCompletion: %v", err)
	}
	if !res.HasPendingApproval() {
		t.Fatalf("res.HasPendingApproval() = false, want true; outcomes=%+v", res.Outcomes)
	}
	if planner.callCount() != 1 {
		t.Fatalf("planner called %d times, want 1 (must short-circuit retry loop on sub-goal pause)", planner.callCount())
	}

	rec, ok, err := store.Load(goal.ID)
	if err != nil || !ok {
		t.Fatalf("store.Load: ok=%v err=%v", ok, err)
	}
	if rec.Attempt != 1 {
		t.Errorf("rec.Attempt = %d, want 1", rec.Attempt)
	}
	if rec.Status != runstore.StatusAwaitingApproval {
		t.Errorf("rec.Status = %q, want %q", rec.Status, runstore.StatusAwaitingApproval)
	}
	if len(rec.Pending) != 1 || rec.Pending[0].TaskID != "sg-a" {
		t.Fatalf("rec.Pending = %+v, want [sg-a]", rec.Pending)
	}
	if !o.HasPendingSubGoalApproval(goal.ID) {
		t.Errorf("HasPendingSubGoalApproval(%q) = false, want true", goal.ID)
	}
	if st, ok := reg.Get(goal.ID); !ok || st.State != orchestrator.StateAwaitingApproval {
		t.Errorf("registry state = %+v (ok=%v), want StateAwaitingApproval", st, ok)
	}
	for _, ev := range sink.Events() {
		if ev.Action == audit.ActionCompletion {
			t.Fatalf("premature ActionCompletion emitted while sub-goal awaiting approval: %+v", ev)
		}
	}
	if rep.countContaining("approve goal-rtc-189 sg-a") == 0 {
		t.Errorf("reporter did not emit sub-goal approval prompt naming goal and task; msgs=%v", rep.msgs)
	}

	// Approve sg-a: both sg-a and halted sibling sg-b must complete.
	if err := o.ResumeApproval(context.Background(), goal.ID, "sg-a", true); err != nil {
		t.Fatalf("ResumeApproval: %v", err)
	}
	disp.mu.Lock()
	completed := append([]string(nil), disp.completions...)
	disp.mu.Unlock()
	if len(completed) != 2 {
		t.Fatalf("completed dispatches after ResumeApproval = %v, want [sg-a sg-b]", completed)
	}
	seen := map[string]bool{}
	for _, id := range completed {
		seen[id] = true
	}
	if !seen["sg-a"] || !seen["sg-b"] {
		t.Errorf("completed sub-goals = %v, want both sg-a and sg-b", completed)
	}

	recAfter, ok, _ := store.Load(goal.ID)
	if !ok || recAfter.Status != runstore.StatusCompleted || len(recAfter.Pending) != 0 {
		t.Fatalf("recAfter = {Status:%q Pending:%+v}, want StatusCompleted and empty Pending",
			recAfter.Status, recAfter.Pending)
	}
	if st, ok := reg.Get(goal.ID); !ok || st.State != orchestrator.StateDone {
		t.Errorf("registry state after ResumeApproval = %+v (ok=%v), want StateDone", st, ok)
	}
	completionsCount := 0
	for _, ev := range sink.Events() {
		if ev.Action == audit.ActionCompletion && ev.TaskID == goal.ID {
			completionsCount++
		}
	}
	if completionsCount != 1 {
		t.Errorf("ActionCompletion count = %d, want 1", completionsCount)
	}
	if rep.countContaining("resolved after approval: completed") != 1 || rep.countContaining("[OK]") == 0 {
		t.Errorf("expected final PlanResult report after ResumeApproval; msgs=%v", rep.msgs)
	}
}
