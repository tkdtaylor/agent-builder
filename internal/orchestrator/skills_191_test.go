package orchestrator

import (
	"testing"

	"github.com/tkdtaylor/agent-builder/internal/supervisor"
)

// TC-191-04: Live built-in skill registry routes natural-language general-task,
// docs-fix, and coding-agent goals accurately while preserving word-boundary safety.
func TestTC191_04_LiveSkillRegistryNaturalLanguageRouting(t *testing.T) {
	reg := liveSkillRegistry()
	planner := NewStructuredPlanner()
	clarifier := NewHeuristicClarifier()

	t.Run("Natural-language threat model report routes to general-task without repo question", func(t *testing.T) {
		const prompt = "Write a threat model report summarizing authentication risks"

		recipe, err := resolveRecipeName(prompt, reg, DefaultRecipeName)
		if err != nil {
			t.Fatalf("resolveRecipeName(%q): %v", prompt, err)
		}
		if recipe != "general-task" {
			t.Fatalf("resolveRecipeName(%q) = %q, want %q", prompt, recipe, "general-task")
		}

		plan, err := planner.Plan(supervisor.Task{ID: "g191-4a", Spec: prompt})
		if err != nil {
			t.Fatalf("StructuredPlanner.Plan: %v", err)
		}
		if len(plan.SubGoals) != 1 || plan.SubGoals[0].RecipeName != "general-task" {
			t.Fatalf("Plan.SubGoals = %+v, want 1 general-task sub-goal", plan.SubGoals)
		}

		clar, err := clarifier.Clarify(supervisor.Task{ID: "g191-4a", Spec: prompt})
		if err != nil {
			t.Fatalf("HeuristicClarifier.Clarify: %v", err)
		}
		if !clar.Ready || len(clar.Questions) != 0 {
			t.Errorf("HeuristicClarifier.Clarify(%q) = %+v, want Ready=true and 0 questions", prompt, clar)
		}
	})

	t.Run("Natural-language markdown lint goal routes to docs-fix", func(t *testing.T) {
		const prompt = "Fix markdown lint formatting in docs/operating.md"

		recipe, err := resolveRecipeName(prompt, reg, DefaultRecipeName)
		if err != nil {
			t.Fatalf("resolveRecipeName(%q): %v", prompt, err)
		}
		if recipe != "docs-fix" {
			t.Fatalf("resolveRecipeName(%q) = %q, want %q", prompt, recipe, "docs-fix")
		}

		plan, err := planner.Plan(supervisor.Task{ID: "g191-4b", Spec: prompt})
		if err != nil {
			t.Fatalf("StructuredPlanner.Plan: %v", err)
		}
		if len(plan.SubGoals) != 1 || plan.SubGoals[0].RecipeName != "docs-fix" {
			t.Fatalf("Plan.SubGoals = %+v, want 1 docs-fix sub-goal", plan.SubGoals)
		}
	})

	t.Run("Natural-language Go implementation goal routes to coding-agent", func(t *testing.T) {
		const prompt = "Implement retry backoff in internal/client/http.go for github.com/example/app"

		recipe, err := resolveRecipeName(prompt, reg, DefaultRecipeName)
		if err != nil {
			t.Fatalf("resolveRecipeName(%q): %v", prompt, err)
		}
		if recipe != "coding-agent" {
			t.Fatalf("resolveRecipeName(%q) = %q, want %q", prompt, recipe, "coding-agent")
		}

		plan, err := planner.Plan(supervisor.Task{ID: "g191-4c", Spec: prompt})
		if err != nil {
			t.Fatalf("StructuredPlanner.Plan: %v", err)
		}
		if len(plan.SubGoals) != 1 || plan.SubGoals[0].RecipeName != "coding-agent" {
			t.Fatalf("Plan.SubGoals = %+v, want 1 coding-agent sub-goal", plan.SubGoals)
		}
	})

	t.Run("Word-boundary safety on live registry", func(t *testing.T) {
		codingGoals := []string{
			"Implement error reporting in internal/client/reporter.go for github.com/example/app",
			"Refactor draft_handler in internal/api/redraft.go for github.com/example/app",
		}
		for _, g := range codingGoals {
			recipe, err := resolveRecipeName(g, reg, DefaultRecipeName)
			if err != nil {
				t.Fatalf("resolveRecipeName(%q): %v", g, err)
			}
			if recipe != "coding-agent" {
				t.Errorf("resolveRecipeName(%q) = %q, want %q", g, recipe, "coding-agent")
			}
		}
	})
}
