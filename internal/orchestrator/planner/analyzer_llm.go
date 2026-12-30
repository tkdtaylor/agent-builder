package planner

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"

	"github.com/tkdtaylor/agent-builder/internal/orchestrator"
	"github.com/tkdtaylor/agent-builder/internal/router"
	"github.com/tkdtaylor/agent-builder/internal/supervisor"
)

// LLMGoalAnalyzer is an LLM-backed GoalAnalyzer that classifies a goal's Kind
// and Complexity with a model via the Invoker seam (ADR 060 §4, task 142).
// It mirrors the LLMClarifier pattern (task 131) and the LLMPlanner (ADR 053).
// On parse failure or invoke error, it falls back to the heuristic analyzer
// to ensure analysis never breaks goal intake.
type LLMGoalAnalyzer struct {
	resolver ExecutorResolver
	invoke   Invoker
	// fallback is the heuristic analyzer for fail-safe fallback on LLM failures.
	fallback *orchestrator.HeuristicGoalAnalyzer
}

// Compile-time assertion: *LLMGoalAnalyzer satisfies orchestrator.ContextGoalAnalyzer.
var _ orchestrator.ContextGoalAnalyzer = (*LLMGoalAnalyzer)(nil)

// NewLLMGoalAnalyzer constructs an LLMGoalAnalyzer. Resolver and invoker are
// required; a nil resolver or invoker is a programmer error and panics.
func NewLLMGoalAnalyzer(resolver ExecutorResolver, invoke Invoker) *LLMGoalAnalyzer {
	if resolver == nil {
		panic("planner.NewLLMGoalAnalyzer: nil ExecutorResolver")
	}
	if invoke == nil {
		panic("planner.NewLLMGoalAnalyzer: nil Invoker")
	}
	return &LLMGoalAnalyzer{
		resolver: resolver,
		invoke:   invoke,
		fallback: orchestrator.NewHeuristicGoalAnalyzer(),
	}
}

// Analyze classifies a goal using context.Background(). Callers with a live
// context (such as Orchestrator) invoke AnalyzeContext via ContextGoalAnalyzer.
func (a *LLMGoalAnalyzer) Analyze(goal supervisor.Task) (orchestrator.GoalAnalysis, error) {
	return a.AnalyzeContext(context.Background(), goal)
}

// AnalyzeContext classifies a goal's Kind, Complexity, and CapabilityTier by
// sending it to a model via the Invoker seam under ctx (REQ-142-01, REQ-191-04).
// If ctx is cancelled, the cancellation error is returned directly so intake
// aborts immediately. On any other error (resolver, invoker, or non-JSON/invalid
// output), it falls back to HeuristicGoalAnalyzer (REQ-142-02).
func (a *LLMGoalAnalyzer) AnalyzeContext(ctx context.Context, goal supervisor.Task) (orchestrator.GoalAnalysis, error) {
	if ctx == nil {
		ctx = context.Background()
	}

	entry, err := a.resolver.Resolve(ctx, router.RoutingSpec{
		MinCapability:   1,
		SensitivityHint: router.SensitivityNone,
	})
	if err != nil {
		if ctx.Err() != nil {
			return orchestrator.GoalAnalysis{}, ctx.Err()
		}
		return a.fallback.AnalyzeContext(ctx, goal)
	}

	prompt := a.buildPrompt(goal.Spec)
	response, err := a.invoke(ctx, entry, prompt)
	if err != nil {
		if ctx.Err() != nil {
			return orchestrator.GoalAnalysis{}, ctx.Err()
		}
		return a.fallback.AnalyzeContext(ctx, goal)
	}
	if ctx.Err() != nil {
		return orchestrator.GoalAnalysis{}, ctx.Err()
	}

	analysis, err := a.parse(response)
	if err != nil {
		return a.fallback.AnalyzeContext(ctx, goal)
	}

	return analysis, nil
}

func (a *LLMGoalAnalyzer) buildPrompt(goalText string) string {
	var b strings.Builder
	b.WriteString("Classify the following goal as either a general question (answer) or a coding task (coding).\n")
	b.WriteString("Also estimate its complexity (simple or complex).\n")
	b.WriteString("Also assign the required model-capability tier as an integer:\n")
	b.WriteString("  1 = simple / mechanical work\n")
	b.WriteString("  2 = complex work with no design/security angle\n")
	b.WriteString("  3 = design, architecture, security, concurrency, or cryptography work\n")
	b.WriteString("You MUST respond in this exact JSON format (and nothing else):\n")
	b.WriteString("{\n")
	b.WriteString("  \"kind\": \"answer\",\n")
	b.WriteString("  \"complexity\": \"simple\",\n")
	b.WriteString("  \"tier\": 1,\n")
	b.WriteString("  \"rationale\": \"...\"\n")
	b.WriteString("}\n")
	b.WriteString("Goal text:\n")
	b.WriteString(goalText)
	b.WriteString("\n")
	return b.String()
}

type rawAnalysis struct {
	Kind       *string `json:"kind"`
	Complexity *string `json:"complexity"`
	Tier       *int    `json:"tier"`
	Rationale  *string `json:"rationale"`
}

// parse extracts Kind, Complexity, CapabilityTier, and Rationale from a JSON
// classification object in the model response. When no valid JSON classification
// object is present or any required field (kind, complexity, tier 1..3) is
// missing or invalid, parse returns an error so AnalyzeContext falls back to
// HeuristicGoalAnalyzer rather than guessing KindCoding from non-JSON prose.
func (a *LLMGoalAnalyzer) parse(response string) (orchestrator.GoalAnalysis, error) {
	trimmed := strings.TrimSpace(response)
	if trimmed == "" {
		return orchestrator.GoalAnalysis{}, errors.New("analyzer_llm: empty model response")
	}

	start := strings.IndexByte(trimmed, '{')
	end := strings.LastIndexByte(trimmed, '}')
	if start == -1 || end == -1 || start >= end {
		return orchestrator.GoalAnalysis{}, errors.New("analyzer_llm: no JSON classification object in model response")
	}
	trimmed = trimmed[start : end+1]

	var ra rawAnalysis
	if err := json.Unmarshal([]byte(trimmed), &ra); err != nil {
		return orchestrator.GoalAnalysis{}, fmt.Errorf("analyzer_llm: unmarshal JSON classification: %w", err)
	}
	if ra.Kind == nil || ra.Complexity == nil {
		return orchestrator.GoalAnalysis{}, errors.New("analyzer_llm: missing kind or complexity")
	}

	kind := orchestrator.GoalKind(strings.ToLower(strings.TrimSpace(*ra.Kind)))
	if kind != orchestrator.KindAnswer && kind != orchestrator.KindCoding {
		return orchestrator.GoalAnalysis{}, fmt.Errorf("analyzer_llm: invalid kind %q (want answer or coding)", *ra.Kind)
	}

	complexity := orchestrator.GoalComplexity(strings.ToLower(strings.TrimSpace(*ra.Complexity)))
	if complexity != orchestrator.ComplexitySimple && complexity != orchestrator.ComplexityComplex {
		return orchestrator.GoalAnalysis{}, fmt.Errorf("analyzer_llm: invalid complexity %q (want simple or complex)", *ra.Complexity)
	}

	if ra.Tier == nil {
		return orchestrator.GoalAnalysis{}, errors.New("analyzer_llm: missing tier")
	}
	if *ra.Tier < 1 || *ra.Tier > 3 {
		return orchestrator.GoalAnalysis{}, fmt.Errorf("analyzer_llm: invalid tier %d (want 1..3)", *ra.Tier)
	}

	rationale := ""
	if ra.Rationale != nil {
		rationale = *ra.Rationale
	}

	return orchestrator.GoalAnalysis{
		Kind:           kind,
		Complexity:     complexity,
		CapabilityTier: *ra.Tier,
		Rationale:      rationale,
	}, nil
}
