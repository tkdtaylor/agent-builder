package orchestrator

import (
	"sort"
	"testing"

	"github.com/tkdtaylor/agent-builder/internal/skill"
	"github.com/tkdtaylor/agent-builder/internal/supervisor"
)

// TC-178-04: Built-in skills registered and routed.
func TestTC178_04_BuiltInSkillsRegisteredAndRouted(t *testing.T) {
	t.Run("skill.List contains all three built-in skills", func(t *testing.T) {
		names := skill.List()
		sort.Strings(names)

		wantSkills := []string{"agent-builder-worker", "coding-agent", "docs-fix"}
		for _, want := range wantSkills {
			found := false
			for _, name := range names {
				if name == want {
					found = true
					break
				}
			}
			if !found {
				t.Errorf("skill.List() missing %q; got %v", want, names)
			}
		}

		for _, name := range wantSkills {
			m, err := skill.Select(name)
			if err != nil {
				t.Fatalf("skill.Select(%q) error = %v", name, err)
			}
			if m.RecipeName != name {
				t.Errorf("skill %q RecipeName = %q, want %q", name, m.RecipeName, name)
			}
			if m.Description == "" {
				t.Errorf("skill %q has empty description", name)
			}
		}
	})

	t.Run("resolveRecipeName routes goals to appropriate recipes", func(t *testing.T) {
		reg := liveSkillRegistry()

		// Docs-fix skill matching by description or name
		docsGoals := []string{
			"please run docsfix markdown lint",
			"docs-fix the stale README",
			"fix documentation using docsfix markdown lint",
		}
		for _, g := range docsGoals {
			recipe, err := resolveRecipeName(g, reg, DefaultRecipeName)
			if err != nil {
				t.Fatalf("resolveRecipeName(%q): %v", g, err)
			}
			if recipe != "docs-fix" {
				t.Errorf("resolveRecipeName(%q) = %q, want \"docs-fix\"", g, recipe)
			}
		}

		// Agent-builder-worker skill matching by description or name
		workerGoals := []string{
			"agentbuilderworker recipe verification",
			"agent-builder-worker: generate new worker recipe",
			"run agentbuilderworker recipe verification for new agent",
		}
		for _, g := range workerGoals {
			recipe, err := resolveRecipeName(g, reg, DefaultRecipeName)
			if err != nil {
				t.Fatalf("resolveRecipeName(%q): %v", g, err)
			}
			if recipe != "agent-builder-worker" {
				t.Errorf("resolveRecipeName(%q) = %q, want \"agent-builder-worker\"", g, recipe)
			}
		}

		// General Go feature goals fall back to coding-agent
		genericGoals := []string{
			"implement retry logic with exponential backoff for database connection",
			"add streaming response handler to http server",
			"fix documentation drift in the operator guide",
		}
		for _, g := range genericGoals {
			recipe, err := resolveRecipeName(g, reg, DefaultRecipeName)
			if err != nil {
				t.Fatalf("resolveRecipeName(%q): %v", g, err)
			}
			if recipe != "coding-agent" {
				t.Errorf("resolveRecipeName(%q) = %q, want \"coding-agent\"", g, recipe)
			}
		}
	})

	t.Run("StructuredPlanner plan routes to registered skill recipes", func(t *testing.T) {
		p := NewStructuredPlanner()

		// Docs-fix
		planDocs, err := p.Plan(supervisor.Task{ID: "t-docs", Spec: "docs-fix the stale README"})
		if err != nil {
			t.Fatalf("Plan(docs-fix): %v", err)
		}
		if len(planDocs.SubGoals) != 1 || planDocs.SubGoals[0].RecipeName != "docs-fix" {
			t.Fatalf("got sub-goals %v, want 1 with recipe \"docs-fix\"", recipeNamesOf(planDocs))
		}

		// Agent-builder-worker
		planWorker, err := p.Plan(supervisor.Task{ID: "t-worker", Spec: "run agentbuilderworker recipe verification"})
		if err != nil {
			t.Fatalf("Plan(worker): %v", err)
		}
		if len(planWorker.SubGoals) != 1 || planWorker.SubGoals[0].RecipeName != "agent-builder-worker" {
			t.Fatalf("got sub-goals %v, want 1 with recipe \"agent-builder-worker\"", recipeNamesOf(planWorker))
		}

		// Generic coding goal
		planGeneric, err := p.Plan(supervisor.Task{ID: "t-generic", Spec: "add telemetry tracing to grpc middleware"})
		if err != nil {
			t.Fatalf("Plan(generic): %v", err)
		}
		if len(planGeneric.SubGoals) != 1 || planGeneric.SubGoals[0].RecipeName != "coding-agent" {
			t.Fatalf("got sub-goals %v, want 1 with recipe \"coding-agent\"", recipeNamesOf(planGeneric))
		}
	})
}
