package orchestrator_test

import (
	"context"
	"os/exec"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/tkdtaylor/agent-builder/internal/audit"
	"github.com/tkdtaylor/agent-builder/internal/orchestrator"
	"github.com/tkdtaylor/agent-builder/internal/runtime"
	"github.com/tkdtaylor/agent-builder/internal/supervisor"
)

type staticSubGoalPlanner191 struct {
	sub orchestrator.SubGoal
}

func (p staticSubGoalPlanner191) Plan(goal supervisor.Task) (orchestrator.Plan, error) {
	sub := p.sub
	if sub.Task.ID == "" {
		sub.Task.ID = goal.ID + "-sub-1"
	}
	if sub.Task.Spec == "" {
		sub.Task.Spec = goal.Spec
	}
	return orchestrator.Plan{
		Goal:     goal.Spec,
		GoalID:   goal.ID,
		SubGoals: []orchestrator.SubGoal{sub},
	}, nil
}

func initGitRepoWithRemote191(t *testing.T, remoteName, remoteURL string) string {
	t.Helper()
	dir := t.TempDir()
	if out, err := exec.Command("git", "init", dir).CombinedOutput(); err != nil {
		t.Fatalf("git init %s: %v (%s)", dir, err, string(out))
	}
	if out, err := exec.Command("git", "-C", dir, "remote", "add", remoteName, remoteURL).CombinedOutput(); err != nil {
		t.Fatalf("git remote add %s %s: %v (%s)", remoteName, remoteURL, err, string(out))
	}
	return dir
}

// TC-191-03: targetsOwnRepo blocks StructuredPlanner sub-goals when PublishRemote,
// Worktree git remote, stacked-scheme TargetRepo/Sink, or goal Spec targets agent-builder.
func TestTC191_03_TargetsOwnRepoBlocksBaseConfigAndStackedSchemes(t *testing.T) {
	t.Run("PublishRemote URL points to agent-builder", func(t *testing.T) {
		var dispatched atomic.Int32
		sink := audit.NewFakeSink()
		o := orchestrator.New(
			orchestrator.NewStructuredPlanner(),
			allowAllPolicy191{},
			nopReporter191{},
			runtime.Config{
				PublishRemote: "https://github.com/tkdtaylor/agent-builder.git",
			},
			orchestrator.WithDispatchFunc(func(_ context.Context, _ orchestrator.SubGoal, _ runtime.Config) error {
				dispatched.Add(1)
				return nil
			}),
			orchestrator.WithAuditSink(sink),
			orchestrator.WithRequireApproval(false),
		)

		res, err := o.Handle(context.Background(), supervisor.Task{ID: "g191-3a", Spec: "fix lint issue"})
		if err != nil {
			t.Fatalf("Handle failed: %v", err)
		}
		if dispatched.Load() != 0 {
			t.Fatalf("dispatched %d workers, want 0", dispatched.Load())
		}
		if len(res.Outcomes) != 1 || res.Outcomes[0].Success {
			t.Fatalf("expected 1 denied outcome, got %+v", res.Outcomes)
		}
		if !strings.Contains(res.Outcomes[0].Detail, "self-repo bright line") {
			t.Errorf("outcome detail = %q, want self-repo bright line reason", res.Outcomes[0].Detail)
		}
	})

	t.Run("PublishRemote origin alias in Worktree pointing to agent-builder", func(t *testing.T) {
		wt := initGitRepoWithRemote191(t, "origin", "git@github.com:tkdtaylor/agent-builder.git")
		var dispatched atomic.Int32
		sink := audit.NewFakeSink()
		o := orchestrator.New(
			orchestrator.NewStructuredPlanner(),
			allowAllPolicy191{},
			nopReporter191{},
			runtime.Config{
				Worktree:      wt,
				PublishRemote: "origin",
			},
			orchestrator.WithDispatchFunc(func(_ context.Context, _ orchestrator.SubGoal, _ runtime.Config) error {
				dispatched.Add(1)
				return nil
			}),
			orchestrator.WithAuditSink(sink),
			orchestrator.WithRequireApproval(false),
		)

		res, err := o.Handle(context.Background(), supervisor.Task{ID: "g191-3b", Spec: "fix lint issue"})
		if err != nil {
			t.Fatalf("Handle failed: %v", err)
		}
		if dispatched.Load() != 0 {
			t.Fatalf("dispatched %d workers, want 0", dispatched.Load())
		}
		if len(res.Outcomes) != 1 || res.Outcomes[0].Success {
			t.Fatalf("expected 1 denied outcome, got %+v", res.Outcomes)
		}
		if !strings.Contains(res.Outcomes[0].Detail, "self-repo bright line") {
			t.Errorf("outcome detail = %q, want self-repo bright line reason", res.Outcomes[0].Detail)
		}
	})

	t.Run("Stacked URL schemes on TargetRepo and goal text repo references", func(t *testing.T) {
		stackedTargets := []string{
			"git+https://github.com/tkdtaylor/agent-builder",
			"https://https://github.com/tkdtaylor/agent-builder.git",
			"ssh://git@github.com/tkdtaylor/agent-builder.git",
		}
		for _, target := range stackedTargets {
			var dispatched atomic.Int32
			o := orchestrator.New(
				staticSubGoalPlanner191{
					sub: orchestrator.SubGoal{
						RecipeName: "coding-agent",
						TargetRepo: target,
					},
				},
				allowAllPolicy191{},
				nopReporter191{},
				runtime.Config{},
				orchestrator.WithDispatchFunc(func(_ context.Context, _ orchestrator.SubGoal, _ runtime.Config) error {
					dispatched.Add(1)
					return nil
				}),
				orchestrator.WithAuditSink(audit.NewFakeSink()),
				orchestrator.WithRequireApproval(false),
			)

			res, err := o.Handle(context.Background(), supervisor.Task{ID: "g191-3c", Spec: "fix lint issue"})
			if err != nil {
				t.Fatalf("Handle(%q) failed: %v", target, err)
			}
			if dispatched.Load() != 0 {
				t.Fatalf("target %q dispatched %d workers, want 0", target, dispatched.Load())
			}
			if len(res.Outcomes) != 1 || res.Outcomes[0].Success || !strings.Contains(res.Outcomes[0].Detail, "self-repo bright line") {
				t.Errorf("target %q outcomes = %+v, want self-repo bright line denial", target, res.Outcomes)
			}
		}

		// Also verify StructuredPlanner goal text naming agent-builder directly (with empty TargetRepo/Sink/PublishRemote).
		var specDispatched atomic.Int32
		oSpec := orchestrator.New(
			orchestrator.NewStructuredPlanner(),
			allowAllPolicy191{},
			nopReporter191{},
			runtime.Config{},
			orchestrator.WithDispatchFunc(func(_ context.Context, _ orchestrator.SubGoal, _ runtime.Config) error {
				specDispatched.Add(1)
				return nil
			}),
			orchestrator.WithAuditSink(audit.NewFakeSink()),
			orchestrator.WithRequireApproval(false),
		)
		resSpec, err := oSpec.Handle(context.Background(), supervisor.Task{
			ID:   "g191-3c-spec",
			Spec: "fix lint issue in git+https://github.com/tkdtaylor/agent-builder.git",
		})
		if err != nil {
			t.Fatalf("Handle(spec repo ref) failed: %v", err)
		}
		if specDispatched.Load() != 0 {
			t.Fatalf("spec repo ref dispatched %d workers, want 0", specDispatched.Load())
		}
		if len(resSpec.Outcomes) != 1 || resSpec.Outcomes[0].Success || !strings.Contains(resSpec.Outcomes[0].Detail, "self-repo bright line") {
			t.Errorf("spec repo ref outcomes = %+v, want self-repo bright line denial", resSpec.Outcomes)
		}
	})

	t.Run("Non-own-repo Worktree origin dispatches normally", func(t *testing.T) {
		wt := initGitRepoWithRemote191(t, "origin", "git@github.com:example/other-service.git")
		var dispatched atomic.Int32
		o := orchestrator.New(
			orchestrator.NewStructuredPlanner(),
			allowAllPolicy191{},
			nopReporter191{},
			runtime.Config{
				Worktree:      wt,
				PublishRemote: "origin",
			},
			orchestrator.WithDispatchFunc(func(_ context.Context, _ orchestrator.SubGoal, _ runtime.Config) error {
				dispatched.Add(1)
				return nil
			}),
			orchestrator.WithAuditSink(audit.NewFakeSink()),
			orchestrator.WithRequireApproval(false),
		)

		res, err := o.Handle(context.Background(), supervisor.Task{ID: "g191-3d", Spec: "fix lint issue"})
		if err != nil {
			t.Fatalf("Handle failed: %v", err)
		}
		if dispatched.Load() != 1 {
			t.Fatalf("dispatched %d workers, want 1 for non-own-repo remote", dispatched.Load())
		}
		if len(res.Outcomes) != 1 || !res.Outcomes[0].Success {
			t.Fatalf("expected successful outcome, got %+v", res.Outcomes)
		}
	})
}
