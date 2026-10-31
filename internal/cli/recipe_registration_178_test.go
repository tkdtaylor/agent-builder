package cli_test

import (
	"testing"

	_ "github.com/tkdtaylor/agent-builder/internal/cli"
	"github.com/tkdtaylor/agent-builder/internal/recipe"
)

// TC-178-03: agent-builder-worker recipe is registered when internal/cli is loaded.
func TestTC178_03_BuiltInRecipesRegistered(t *testing.T) {
	recipes := []string{"agent-builder-worker", "docs-fix", "coding-agent"}
	for _, name := range recipes {
		r, err := recipe.SelectRecipe(name)
		if err != nil {
			t.Fatalf("recipe.SelectRecipe(%q) error = %v, want nil", name, err)
		}
		if r.Name != name {
			t.Fatalf("recipe.SelectRecipe(%q) name = %q, want %q", name, r.Name, name)
		}
		if r.GoalSourceFactory == nil || r.GateFactory == nil || r.ResultSinkFactory == nil {
			t.Fatalf("recipe.SelectRecipe(%q) missing required seam factories", name)
		}
	}
}
