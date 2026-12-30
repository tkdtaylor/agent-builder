package planner

import (
	"context"
	"testing"

	"github.com/tkdtaylor/agent-builder/internal/orchestrator"
	"github.com/tkdtaylor/agent-builder/internal/registry"
	"github.com/tkdtaylor/agent-builder/internal/router"
	"github.com/tkdtaylor/agent-builder/internal/supervisor"
)

type staticAnalyzerResolver191 struct{}

func (staticAnalyzerResolver191) Resolve(_ context.Context, _ router.RoutingSpec) (registry.RegistryEntry, error) {
	return registry.RegistryEntry{ID: "stub-191"}, nil
}

// TC-191-05: LLMGoalAnalyzer.parse returns a non-nil error on non-JSON prose so
// Analyze falls back to HeuristicGoalAnalyzer and classifies questions as KindAnswer.
func TestTC191_05_LLMGoalAnalyzerFallsBackToHeuristicOnNonJSONProse(t *testing.T) {
	const (
		nonJSONProse = "Sorry, I cannot output JSON right now"
		question     = "What does the verification gate check?"
	)

	analyzer := NewLLMGoalAnalyzer(
		staticAnalyzerResolver191{},
		func(_ context.Context, _ registry.RegistryEntry, _ string) (string, error) {
			return nonJSONProse, nil
		},
	)

	if _, err := analyzer.parse(nonJSONProse); err == nil {
		t.Fatalf("parse(%q) returned nil error, want non-nil error on non-JSON prose", nonJSONProse)
	}

	got, err := analyzer.Analyze(supervisor.Task{ID: "g191-05", Spec: question})
	if err != nil {
		t.Fatalf("Analyze returned unexpected error: %v", err)
	}
	if got.Kind != orchestrator.KindAnswer {
		t.Fatalf("Analyze(%q) Kind = %q, want %q via HeuristicGoalAnalyzer fallback", question, got.Kind, orchestrator.KindAnswer)
	}

	want, err := orchestrator.NewHeuristicGoalAnalyzer().Analyze(supervisor.Task{ID: "g191-05", Spec: question})
	if err != nil {
		t.Fatalf("HeuristicGoalAnalyzer.Analyze: %v", err)
	}
	if got != want {
		t.Errorf("fallback GoalAnalysis = %+v, want heuristic result %+v", got, want)
	}

	// Even when non-JSON prose contains words like "coding", parse must still error
	// rather than guessing KindCoding from prose keywords.
	codingWordProse := "Sorry, I cannot output JSON for your coding question right now"
	if _, err := analyzer.parse(codingWordProse); err == nil {
		t.Fatalf("parse(%q) returned nil error, want non-nil error when no JSON object is present", codingWordProse)
	}
}
