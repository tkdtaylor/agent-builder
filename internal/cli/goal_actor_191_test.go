package cli

import (
	"context"
	"fmt"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/tkdtaylor/agent-builder/internal/audit"
	"github.com/tkdtaylor/agent-builder/internal/orchestrator"
	"github.com/tkdtaylor/agent-builder/internal/policy"
	runtimewiring "github.com/tkdtaylor/agent-builder/internal/runtime"
	"github.com/tkdtaylor/agent-builder/internal/supervisor"
)

type stubAnswerer191 struct{}

func (stubAnswerer191) Answer(_ context.Context, _ string, _ int) (string, error) {
	return "The verification gate checks formatting, linting, tests, and fitness.", nil
}

// TC-191-02 (a): goalActor a.goal.Spec is race-free under rapid interleaved MsgInfo
// and MsgConfirm deliveries, and StructuredPlanner delivers the folded notes to the
// dispatched worker's DispatchedTask.Spec.
func TestTC191_02_GoalActorConcurrentInfoAndConfirmRaceFree(t *testing.T) {
	reg := orchestrator.NewStatusRegistry()
	mboxes := newCommandMailboxes()

	clar := &spyClarifier{
		ready:     false,
		questions: []string{"Which repository?"},
	}

	var (
		dispMu          sync.Mutex
		dispatchedSpecs []string
	)
	dispatchFn := func(_ context.Context, sub orchestrator.SubGoal, _ runtimewiring.Config) error {
		dispMu.Lock()
		dispatchedSpecs = append(dispatchedSpecs, sub.Task.Spec)
		dispMu.Unlock()
		return nil
	}

	getenv := func(key string) string {
		if key == EnvRequireApproval {
			return "false"
		}
		return ""
	}

	setBaseConfigEnv(t)
	oc, cleanup, err := assembleOrchestrate(Config{Stdout: discard(), Stderr: discard()}, assembleOverrides{
		policyClient:  &perActionPolicy{spawnPlan: policy.DecisionAllow, spawnWorker: map[string]policy.Decision{}},
		dispatch:      dispatchFn,
		auditSink:     audit.NewFakeSink(),
		planner:       orchestrator.NewStructuredPlanner(),
		messageSource: newGatedMessageSource(),
		signingKey:    testSigningKey(t),
		registry:      reg,
		maxWorkers:    4,
		maxGoals:      8,
		clarifier:     clar,
		getenv:        getenv,
	})
	if err != nil {
		t.Fatalf("assembleOrchestrate: %v", err)
	}
	t.Cleanup(cleanup)

	reg.Register("goal-191-race", orchestrator.StateQueued)
	mailbox := mboxes.Create("goal-191-race")
	admitChan := make(chan struct{}, 8)
	var wg sync.WaitGroup
	shutdownChan := make(chan struct{})

	actor := &goalActor{
		oc:        oc,
		goal:      supervisor.Task{ID: "goal-191-race", Spec: "coding-agent: add retry logic"},
		mailbox:   mailbox,
		mailboxes: mboxes,
		admit:     admitChan,
		wg:        &wg,
		shutdown:  shutdownChan,
	}

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	actorDone := make(chan struct{})
	go func() {
		actor.run(ctx)
		close(actorDone)
	}()

	if st := waitState(t, reg, "goal-191-race", orchestrator.StateClarifying, 3*time.Second); st != orchestrator.StateClarifying {
		t.Fatalf("expected StateClarifying, got %v", st)
	}

	clar.setResponse(true, nil)

	// Interleave rapid MsgInfo deliveries with concurrent snapshotGoal reads and MsgConfirm.
	var senders sync.WaitGroup
	senders.Add(3)
	go func() {
		defer senders.Done()
		for i := 0; i < 6; i++ {
			mboxes.deliver(supervisor.Message{
				Kind:   supervisor.MsgInfo,
				GoalID: "goal-191-race",
				Text:   fmt.Sprintf("note-%d: repo is github.com/example/svc", i),
			})
		}
	}()
	go func() {
		defer senders.Done()
		for i := 0; i < 10; i++ {
			_ = actor.snapshotGoal().Spec
			time.Sleep(time.Millisecond)
		}
	}()
	go func() {
		defer senders.Done()
		time.Sleep(2 * time.Millisecond)
		mboxes.deliver(supervisor.Message{
			Kind:   supervisor.MsgConfirm,
			GoalID: "goal-191-race",
		})
	}()
	senders.Wait()

	select {
	case <-actorDone:
	case <-time.After(3 * time.Second):
		t.Fatal("actor did not exit after concurrent MsgInfo + MsgConfirm")
	}
	close(shutdownChan)
	wg.Wait()

	st, ok := reg.Get("goal-191-race")
	if !ok || st.State == orchestrator.StateClarifying {
		t.Fatalf("goal remained in clarifying state: %+v (ok=%v)", st, ok)
	}
	if !strings.Contains(actor.snapshotGoal().Spec, "github.com/example/svc") {
		t.Errorf("actor goal spec = %q, expected folded repo note", actor.snapshotGoal().Spec)
	}
}

// TC-191-02 (b): Delivering MsgCancel to a KindAnswer goal in StateConversing
// preserves StateCancelled after EndConversation runs on actor exit.
func TestTC191_02b_CancelConversingGoalPreservesStateCancelled(t *testing.T) {
	reg := orchestrator.NewStatusRegistry()
	rep := &spyReporter{}
	mboxes := newCommandMailboxes()

	orch := orchestrator.New(
		orchestrator.NewStructuredPlanner(),
		&perActionPolicy{spawnPlan: policy.DecisionAllow, spawnWorker: map[string]policy.Decision{}},
		rep,
		runtimewiring.Config{},
		orchestrator.WithStatusRegistry(reg),
		orchestrator.WithAuditSink(audit.NewFakeSink()),
		orchestrator.WithRequireApproval(false),
		orchestrator.WithGoalAnalyzer(orchestrator.NewHeuristicGoalAnalyzer()),
		orchestrator.WithAnswerer(stubAnswerer191{}),
	)

	src := newGatedMessageSource(
		supervisor.Message{
			Kind:   supervisor.MsgNewGoal,
			GoalID: "goal-conv-191",
			Goal:   supervisor.Task{ID: "goal-conv-191", Spec: "What does the verification gate check?"},
		},
		supervisor.Message{
			Kind:   supervisor.MsgCancel,
			GoalID: "goal-conv-191",
		},
	)

	oc := orchestrateConfig{
		orch:      orch,
		source:    src,
		reporter:  rep,
		registry:  reg,
		mailboxes: mboxes,
		maxGoals:  4,
	}

	loopDone := make(chan error, 1)
	go func() {
		loopDone <- runControlLoop(context.Background(), oc)
	}()

	if st := waitState(t, reg, "goal-conv-191", orchestrator.StateConversing, 3*time.Second); st != orchestrator.StateConversing {
		t.Fatalf("expected goal to enter StateConversing, got %v", st)
	}

	// Deliver MsgCancel while the actor is lingering in StateConversing.
	src.release(1)

	select {
	case err := <-loopDone:
		if err != nil {
			t.Fatalf("runControlLoop returned error: %v", err)
		}
	case <-time.After(3 * time.Second):
		t.Fatal("runControlLoop did not exit after MsgCancel")
	}

	st, ok := reg.Get("goal-conv-191")
	if !ok {
		t.Fatal("goal-conv-191 missing from StatusRegistry")
	}
	if st.State != orchestrator.StateCancelled {
		t.Fatalf("final state = %v, want %v (EndConversation must not overwrite StateCancelled with StateDone)", st.State, orchestrator.StateCancelled)
	}
}

// TC-191-07: End-to-end clarifying fold regression gate verifying MsgInfo notes
// survive ConfirmAndPlan + StructuredPlanner onto the dispatched sub-goal Spec.
func TestTC191_07_ClarifyingFoldReachesDispatchedSubGoalSpec(t *testing.T) {
	reg := orchestrator.NewStatusRegistry()
	mboxes := newCommandMailboxes()

	var (
		mu       sync.Mutex
		gotSpecs []string
	)
	dispatchFn := func(_ context.Context, sub orchestrator.SubGoal, cfg runtimewiring.Config) error {
		mu.Lock()
		defer mu.Unlock()
		if cfg.DispatchedTask != nil {
			gotSpecs = append(gotSpecs, cfg.DispatchedTask.Spec)
		} else {
			gotSpecs = append(gotSpecs, sub.Task.Spec)
		}
		return nil
	}

	getenv := func(key string) string {
		if key == EnvRequireApproval {
			return "false"
		}
		return ""
	}

	setBaseConfigEnv(t)
	oc, cleanup, err := assembleOrchestrate(Config{Stdout: discard(), Stderr: discard()}, assembleOverrides{
		policyClient:  &perActionPolicy{spawnPlan: policy.DecisionAllow, spawnWorker: map[string]policy.Decision{}},
		dispatch:      dispatchFn,
		auditSink:     audit.NewFakeSink(),
		planner:       orchestrator.NewStructuredPlanner(),
		messageSource: newGatedMessageSource(),
		signingKey:    testSigningKey(t),
		registry:      reg,
		maxWorkers:    4,
		maxGoals:      8,
		clarifier:     orchestrator.NewHeuristicClarifier(),
		getenv:        getenv,
	})
	if err != nil {
		t.Fatalf("assembleOrchestrate: %v", err)
	}
	t.Cleanup(cleanup)

	reg.Register("goal-191-e2e", orchestrator.StateQueued)
	mailbox := mboxes.Create("goal-191-e2e")
	admitChan := make(chan struct{}, 4)
	var wg sync.WaitGroup
	shutdownChan := make(chan struct{})

	actor := &goalActor{
		oc:        oc,
		goal:      supervisor.Task{ID: "goal-191-e2e", Spec: "add health endpoint"},
		mailbox:   mailbox,
		mailboxes: mboxes,
		admit:     admitChan,
		wg:        &wg,
		shutdown:  shutdownChan,
	}

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	actorDone := make(chan struct{})
	go func() {
		actor.run(ctx)
		close(actorDone)
	}()

	if st := waitState(t, reg, "goal-191-e2e", orchestrator.StateClarifying, 3*time.Second); st != orchestrator.StateClarifying {
		t.Fatalf("expected StateClarifying, got %v", st)
	}

	mboxes.deliver(supervisor.Message{
		Kind:   supervisor.MsgInfo,
		GoalID: "goal-191-e2e",
		Text:   "repo: github.com/example/health-svc",
	})
	mboxes.deliver(supervisor.Message{
		Kind:   supervisor.MsgConfirm,
		GoalID: "goal-191-e2e",
	})

	select {
	case <-actorDone:
	case <-time.After(3 * time.Second):
		t.Fatal("actor did not finish after MsgInfo + MsgConfirm")
	}

	mu.Lock()
	defer mu.Unlock()
	if len(gotSpecs) != 1 {
		t.Fatalf("dispatched sub-goals = %d, want 1", len(gotSpecs))
	}
	if !strings.Contains(gotSpecs[0], "Additional information:") || !strings.Contains(gotSpecs[0], "github.com/example/health-svc") {
		t.Errorf("dispatched DispatchedTask.Spec = %q, want folded repo note preserved", gotSpecs[0])
	}
}
