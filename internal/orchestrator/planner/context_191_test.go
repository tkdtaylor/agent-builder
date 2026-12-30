package planner_test

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/tkdtaylor/agent-builder/internal/audit"
	"github.com/tkdtaylor/agent-builder/internal/orchestrator"
	"github.com/tkdtaylor/agent-builder/internal/orchestrator/planner"
	"github.com/tkdtaylor/agent-builder/internal/registry"
	"github.com/tkdtaylor/agent-builder/internal/router"
	"github.com/tkdtaylor/agent-builder/internal/runtime"
	"github.com/tkdtaylor/agent-builder/internal/supervisor"
)

type ctxResolver191 struct{}

func (ctxResolver191) Resolve(ctx context.Context, _ router.RoutingSpec) (registry.RegistryEntry, error) {
	return registry.RegistryEntry{ID: "ctx-model-191"}, nil
}

// TC-191-06 (a): Orchestrator.BeginGoal and ConfirmAndPlan propagate context
// cancellation through LLMGoalAnalyzer, LLMClarifier, and LLMPlanner down to Invoker.
func TestTC191_06a_ContextCancellationPropagatesToLLMInvokers(t *testing.T) {
	t.Run("LLMGoalAnalyzer observes cancelled ctx via BeginGoal", func(t *testing.T) {
		invoked := make(chan error, 1)
		analyzer := planner.NewLLMGoalAnalyzer(
			ctxResolver191{},
			func(invCtx context.Context, _ registry.RegistryEntry, _ string) (string, error) {
				<-invCtx.Done()
				invoked <- invCtx.Err()
				return "", invCtx.Err()
			},
		)

		o := orchestrator.New(
			orchestrator.NewStructuredPlanner(),
			allowAllPolicy{},
			nopReporter{},
			runtime.Config{},
			orchestrator.WithGoalAnalyzer(analyzer),
			orchestrator.WithAuditSink(audit.NewFakeSink()),
			orchestrator.WithRequireApproval(false),
		)

		ctx, cancel := context.WithCancel(context.Background())
		cancel()

		err := o.BeginGoal(ctx, supervisor.Task{ID: "g191-ctx-an", Spec: "What does the gate check?"})
		if !errors.Is(err, context.Canceled) {
			t.Fatalf("BeginGoal error = %v, want context.Canceled", err)
		}
		select {
		case invErr := <-invoked:
			if !errors.Is(invErr, context.Canceled) {
				t.Errorf("invoker ctx.Err() = %v, want context.Canceled", invErr)
			}
		case <-time.After(time.Second):
			t.Fatal("LLMGoalAnalyzer invoker did not observe cancelled ctx")
		}
	})

	t.Run("LLMClarifier observes cancelled ctx via BeginGoal", func(t *testing.T) {
		invoked := make(chan error, 1)
		clar := planner.NewLLMClarifier(
			ctxResolver191{},
			func(invCtx context.Context, _ registry.RegistryEntry, _ string) (string, error) {
				<-invCtx.Done()
				invoked <- invCtx.Err()
				return "", invCtx.Err()
			},
		)

		o := orchestrator.New(
			orchestrator.NewStructuredPlanner(),
			allowAllPolicy{},
			nopReporter{},
			runtime.Config{},
			orchestrator.WithClarifier(clar),
			orchestrator.WithGetEnv(func(string) string { return "" }),
			orchestrator.WithAuditSink(audit.NewFakeSink()),
			orchestrator.WithRequireApproval(false),
		)

		ctx, cancel := context.WithCancel(context.Background())
		cancel()

		err := o.BeginGoal(ctx, supervisor.Task{ID: "g191-ctx-cl", Spec: "implement feature"})
		if !errors.Is(err, context.Canceled) {
			t.Fatalf("BeginGoal error = %v, want context.Canceled", err)
		}
		select {
		case invErr := <-invoked:
			if !errors.Is(invErr, context.Canceled) {
				t.Errorf("invoker ctx.Err() = %v, want context.Canceled", invErr)
			}
		case <-time.After(time.Second):
			t.Fatal("LLMClarifier invoker did not observe cancelled ctx")
		}
	})

	t.Run("LLMPlanner observes cancelled ctx via ConfirmAndPlan", func(t *testing.T) {
		invoked := make(chan error, 1)
		llmPlan := planner.New(
			ctxResolver191{},
			func(invCtx context.Context, _ registry.RegistryEntry, _ string) (string, error) {
				<-invCtx.Done()
				invoked <- invCtx.Err()
				return "", invCtx.Err()
			},
		)

		o := orchestrator.New(
			llmPlan,
			allowAllPolicy{},
			nopReporter{},
			runtime.Config{},
			orchestrator.WithAuditSink(audit.NewFakeSink()),
			orchestrator.WithRequireApproval(false),
		)

		ctx, cancel := context.WithCancel(context.Background())
		cancel()

		_, err := o.ConfirmAndPlan(ctx, supervisor.Task{ID: "g191-ctx-pl", Spec: "implement feature"})
		if !errors.Is(err, context.Canceled) {
			t.Fatalf("ConfirmAndPlan error = %v, want context.Canceled", err)
		}
		select {
		case invErr := <-invoked:
			if !errors.Is(invErr, context.Canceled) {
				t.Errorf("invoker ctx.Err() = %v, want context.Canceled", invErr)
			}
		case <-time.After(time.Second):
			t.Fatal("LLMPlanner invoker did not observe cancelled ctx")
		}
	})
}

// TC-191-06 (b): LLMPlanner renders KnownRecipes in deterministic sorted order
// ("a, m, z") across 20 repeated calls.
func TestTC191_06b_LLMPlannerDeterministicSortedKnownRecipesPrompt(t *testing.T) {
	var prompts []string
	p := planner.New(
		ctxResolver191{},
		func(_ context.Context, _ registry.RegistryEntry, prompt string) (string, error) {
			prompts = append(prompts, prompt)
			return "a: run step\n", nil
		},
	)
	p.KnownRecipes = map[string]bool{
		"z": true,
		"a": true,
		"m": true,
	}

	for i := 0; i < 20; i++ {
		if _, err := p.Plan(supervisor.Task{ID: "g191-sort", Spec: "run step"}); err != nil {
			t.Fatalf("Plan iteration %d failed: %v", i, err)
		}
	}

	if len(prompts) != 20 {
		t.Fatalf("captured %d prompts, want 20", len(prompts))
	}
	if !strings.Contains(prompts[0], "a, m, z") {
		t.Fatalf("prompt does not contain sorted recipe header 'a, m, z':\n%s", prompts[0])
	}
	if !strings.Contains(prompts[0], "  - a\n  - m\n  - z\n") {
		t.Fatalf("prompt does not contain sorted bullet list:\n%s", prompts[0])
	}
	for i := 1; i < len(prompts); i++ {
		if prompts[i] != prompts[0] {
			t.Fatalf("prompt[%d] differs from prompt[0]:\ngot:\n%s\nwant:\n%s", i, prompts[i], prompts[0])
		}
	}
}
