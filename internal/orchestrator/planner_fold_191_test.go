package orchestrator_test

import (
	"context"
	"errors"
	"strings"
	"sync"
	"testing"

	"github.com/tkdtaylor/agent-builder/internal/audit"
	"github.com/tkdtaylor/agent-builder/internal/orchestrator"
	"github.com/tkdtaylor/agent-builder/internal/policy"
	"github.com/tkdtaylor/agent-builder/internal/runtime"
	"github.com/tkdtaylor/agent-builder/internal/supervisor"
)

type allowAllPolicy191 struct{}

func (allowAllPolicy191) Decide(_ policy.DecideRequest) (policy.DecideResponse, error) {
	return policy.DecideResponse{Decision: policy.DecisionAllow}, nil
}

type nopReporter191 struct{}

func (nopReporter191) Report(_ context.Context, _ string) error { return nil }

// TC-191-01: StructuredPlanner.Plan preserves folded "Additional information:" on
// sub-goal specs without splitting folded bullets into spurious sub-goals.
func TestTC191_01_StructuredPlannerPreservesFoldedAdditionalInformation(t *testing.T) {
	notes := []string{
		"target repo is github.com/example/svc",
		"prior gate failed: missing unit test",
	}
	baseSpec := "coding-agent: add handler\ndocs-fix: update README"
	foldedSpec := orchestrator.FoldGoalText(baseSpec, notes)

	planner := orchestrator.NewStructuredPlanner()
	plan, err := planner.Plan(supervisor.Task{ID: "g191-01", Spec: foldedSpec})
	if err != nil {
		t.Fatalf("StructuredPlanner.Plan failed: %v", err)
	}

	if len(plan.SubGoals) != 2 {
		t.Fatalf("len(plan.SubGoals) = %d, want 2 (folded bullets must not become extra sub-goals); got %+v", len(plan.SubGoals), plan.SubGoals)
	}
	if plan.SubGoals[0].RecipeName != "coding-agent" {
		t.Errorf("SubGoals[0].RecipeName = %q, want %q", plan.SubGoals[0].RecipeName, "coding-agent")
	}
	if plan.SubGoals[1].RecipeName != "docs-fix" {
		t.Errorf("SubGoals[1].RecipeName = %q, want %q", plan.SubGoals[1].RecipeName, "docs-fix")
	}

	wantPrimary := []string{"add handler", "update README"}
	for i, sg := range plan.SubGoals {
		if !strings.Contains(sg.Task.Spec, wantPrimary[i]) {
			t.Errorf("SubGoals[%d].Task.Spec = %q, missing primary instruction %q", i, sg.Task.Spec, wantPrimary[i])
		}
		if !strings.Contains(sg.Task.Spec, "Additional information:") {
			t.Errorf("SubGoals[%d].Task.Spec = %q, missing Additional information header", i, sg.Task.Spec)
		}
		for _, note := range notes {
			if !strings.Contains(sg.Task.Spec, "- "+note) {
				t.Errorf("SubGoals[%d].Task.Spec = %q, missing folded bullet %q", i, sg.Task.Spec, "- "+note)
			}
		}
	}
}

// TC-191-01 (end-to-end RunToCompletion): attempt 1 failure detail is folded into
// the goal text, preserved by StructuredPlanner.Plan, and delivered on attempt 2's
// runtime.Config.DispatchedTask.Spec.
func TestTC191_01_RunToCompletionPreservesFailureDetailOnDispatchedTaskSpec(t *testing.T) {
	const failureMsg = "prior gate failed: missing unit test"

	var (
		mu              sync.Mutex
		dispatchedSpecs []string
	)

	dispatchFn := func(_ context.Context, sub orchestrator.SubGoal, cfg runtime.Config) error {
		mu.Lock()
		defer mu.Unlock()
		if cfg.DispatchedTask == nil {
			t.Errorf("cfg.DispatchedTask is nil on dispatch of %q", sub.Task.ID)
			dispatchedSpecs = append(dispatchedSpecs, sub.Task.Spec)
		} else {
			dispatchedSpecs = append(dispatchedSpecs, cfg.DispatchedTask.Spec)
		}
		if len(dispatchedSpecs) == 1 {
			return errors.New(failureMsg)
		}
		return nil
	}

	o := orchestrator.New(
		orchestrator.NewStructuredPlanner(),
		allowAllPolicy191{},
		nopReporter191{},
		runtime.Config{},
		orchestrator.WithDispatchFunc(dispatchFn),
		orchestrator.WithAuditSink(audit.NewFakeSink()),
		orchestrator.WithRequireApproval(false),
	)

	res, err := o.RunToCompletion(
		context.Background(),
		supervisor.Task{ID: "g191-rtc", Spec: "coding-agent: add handler"},
		2,
	)
	if err != nil {
		t.Fatalf("RunToCompletion failed: %v", err)
	}
	if res.HasTerminalFailure() {
		t.Fatalf("expected attempt 2 to succeed, got outcomes: %+v", res.Outcomes)
	}

	mu.Lock()
	defer mu.Unlock()
	if len(dispatchedSpecs) != 2 {
		t.Fatalf("dispatch count = %d, want 2", len(dispatchedSpecs))
	}
	secondSpec := dispatchedSpecs[1]
	if !strings.Contains(secondSpec, "Additional information:") {
		t.Errorf("attempt 2 DispatchedTask.Spec = %q, missing Additional information block", secondSpec)
	}
	if !strings.Contains(secondSpec, failureMsg) {
		t.Errorf("attempt 2 DispatchedTask.Spec = %q, missing attempt 1 failure detail %q", secondSpec, failureMsg)
	}
}
