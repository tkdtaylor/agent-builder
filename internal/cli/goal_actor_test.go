package cli

import (
	"context"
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

// spyClarifier counts Clarify calls and allows configuring returns safely under -race.
type spyClarifier struct {
	mu        sync.Mutex
	ready     bool
	questions []string
	calls     int
}

func (s *spyClarifier) Clarify(_ supervisor.Task) (orchestrator.Clarification, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.calls++
	qs := make([]string, len(s.questions))
	copy(qs, s.questions)
	return orchestrator.Clarification{Ready: s.ready, Questions: qs}, nil
}

func (s *spyClarifier) setResponse(ready bool, questions []string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.ready = ready
	if questions == nil {
		s.questions = nil
		return
	}
	s.questions = append([]string(nil), questions...)
}

func (s *spyClarifier) callCount() int {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.calls
}

// TC-128-06: Clarifying linger loop drains the mailbox and exits on MsgConfirm
func TestTC128_06_ClarifyingLingerLoop(t *testing.T) {
	reg := orchestrator.NewStatusRegistry()
	mboxes := newCommandMailboxes()

	clar := &spyClarifier{
		ready:     false,
		questions: []string{"Which repository?"},
	}

	getenv := func(key string) string {
		if key == EnvIntake {
			return ""
		}
		if key == EnvRequireApproval {
			return "false"
		}
		return ""
	}

	src := newGatedMessageSource()
	setBaseConfigEnv(t)

	oc, cleanup, err := assembleOrchestrate(Config{Stdout: discard(), Stderr: discard()}, assembleOverrides{
		policyClient:  &perActionPolicy{spawnPlan: policy.DecisionAllow, spawnWorker: map[string]policy.Decision{}},
		dispatch:      func(ctx context.Context, sub orchestrator.SubGoal, _ runtimewiring.Config) error { return nil },
		auditSink:     audit.NewFakeSink(),
		planner:       newPerGoalPlanner(),
		messageSource: src,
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

	loopDone := make(chan error, 1)
	go func() { loopDone <- runControlLoop(context.Background(), oc) }()

	reg.Register("goal-1", orchestrator.StateQueued)
	mailbox := mboxes.Create("goal-1")
	admitChan := make(chan struct{}, 8)
	var wg sync.WaitGroup
	shutdownChan := make(chan struct{})

	actor := &goalActor{
		oc:        oc,
		goal:      supervisor.Task{ID: "goal-1", Spec: "fix bug"},
		mailbox:   mailbox,
		mailboxes: mboxes,
		admit:     admitChan,
		wg:        &wg,
		shutdown:  shutdownChan,
	}

	actorDone := make(chan struct{})
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	go func() {
		actor.run(ctx)
		close(actorDone)
	}()

	if st := waitState(t, reg, "goal-1", orchestrator.StateClarifying, 3*time.Second); st != orchestrator.StateClarifying {
		t.Fatalf("expected goal state StateClarifying, got %v", st)
	}

	// BeginGoal projects StateClarifying immediately before calling ClarifyAndReport;
	// wait boundedly for the initial Clarify call to complete.
	deadline := time.Now().Add(3 * time.Second)
	for time.Now().Before(deadline) && clar.callCount() < 1 {
		time.Sleep(2 * time.Millisecond)
	}
	if got := clar.callCount(); got != 1 {
		t.Fatalf("expected clarifier to be called 1 time, got %d", got)
	}

	clar.setResponse(true, nil)
	mboxes.deliver(supervisor.Message{Kind: supervisor.MsgInfo, GoalID: "goal-1", Text: "repo: github.com/tkdtaylor/exec-sandbox"})

	deadline = time.Now().Add(3 * time.Second)
	for time.Now().Before(deadline) && clar.callCount() < 2 {
		time.Sleep(2 * time.Millisecond)
	}
	if got := clar.callCount(); got != 2 {
		t.Fatalf("expected clarifier to be called 2 times after info, got %d", got)
	}

	if gotSpec := actor.snapshotGoal().Spec; !strings.Contains(gotSpec, "github.com/tkdtaylor/exec-sandbox") {
		t.Errorf("expected goal spec to contain folded info, got %q", gotSpec)
	}

	mboxes.deliver(supervisor.Message{Kind: supervisor.MsgConfirm, GoalID: "goal-1"})

	select {
	case <-actorDone:
	case <-time.After(3 * time.Second):
		t.Fatal("actor did not exit after MsgConfirm")
	}

	st, _ := reg.Get("goal-1")
	if st.State == orchestrator.StateClarifying {
		t.Errorf("goal is still in StateClarifying after MsgConfirm")
	}

	select {
	case err := <-loopDone:
		if err != nil {
			t.Fatalf("runControlLoop: %v", err)
		}
	case <-time.After(3 * time.Second):
		t.Fatal("control loop did not drain")
	}
}
