// Package gate provides the verification orchestrator. It runs named blocking
// steps in order and returns the structured verdict that defines whether a task
// is complete.
package gate

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/tkdtaylor/agent-builder/internal/sandbox"
)

type gateRunnerContextKey struct{}

func withGateSandboxRunner(ctx context.Context, runner sandbox.Runner) context.Context {
	if runner == nil {
		return ctx
	}
	return context.WithValue(ctx, gateRunnerContextKey{}, runner)
}

func gateSandboxRunnerFromContext(ctx context.Context) sandbox.Runner {
	if ctx == nil {
		return nil
	}
	runner, _ := ctx.Value(gateRunnerContextKey{}).(sandbox.Runner)
	return runner
}

var (
	// ErrNoSteps means a Gate was constructed without any verification steps.
	ErrNoSteps = errors.New("gate: no steps configured")

	// ErrNilStep means a Gate was configured with a nil Step.
	ErrNilStep = errors.New("gate: nil step")

	// ErrBlankStepName means a Step returned an empty or whitespace-only name.
	ErrBlankStepName = errors.New("gate: blank step name")

	// ErrDuplicateStepName means two configured Steps share the same name.
	ErrDuplicateStepName = errors.New("gate: duplicate step name")

	// ErrBlankRepoPath means Verify or VerifyContext received an empty or whitespace-only path.
	ErrBlankRepoPath = errors.New("gate: blank repo path")
)

// Step is one blocking verification check in the gate.
type Step interface {
	Name() string
	Run(repoPath string) StepResult
}

// ContextStep is an optional extension implemented by Steps that observe
// context cancellation and deadlines.
type ContextStep interface {
	Step
	RunContext(ctx context.Context, repoPath string) StepResult
}

// Blocker is a marker interface that identifies a gate as a real, blocking verifier.
// A Gate that does not implement Blocker (or returns false from Blocks()) is
// considered a pass-through (always-OK) gate and will be rejected at runtime
// by the assembler (task 078).
type Blocker interface {
	Blocks() bool
}

// StepResult is the captured outcome for one verification Step.
type StepResult struct {
	Name     string
	OK       bool
	Output   string
	Duration time.Duration
}

// Verdict is the aggregate result of running the verification gate.
type Verdict struct {
	OK      bool
	Results []StepResult
}

// Gate runs configured verification steps in registration order.
type Gate struct {
	steps  []registeredStep
	runner sandbox.Runner
}

type registeredStep struct {
	name string
	step Step
}

// New returns a Gate configured with the supplied ordered steps.
func New(steps ...Step) (*Gate, error) {
	if len(steps) == 0 {
		return nil, ErrNoSteps
	}

	registered := make([]registeredStep, 0, len(steps))
	seen := make(map[string]struct{}, len(steps))

	for _, step := range steps {
		if step == nil {
			return nil, ErrNilStep
		}

		name := strings.TrimSpace(step.Name())
		if name == "" {
			return nil, ErrBlankStepName
		}
		if _, ok := seen[name]; ok {
			return nil, fmt.Errorf("%w: %s", ErrDuplicateStepName, name)
		}

		seen[name] = struct{}{}
		registered = append(registered, registeredStep{
			name: name,
			step: step,
		})
	}

	return &Gate{steps: registered}, nil
}

// SetSandboxRunner configures a sandbox.Runner so command-backed verification
// steps execute inside isolated sandbox invocations rather than directly on the
// host (task 187).
func (g *Gate) SetSandboxRunner(runner sandbox.Runner) {
	if g != nil {
		g.runner = runner
	}
}

// WithSandboxRunner attaches runner to g and returns g for fluent wiring.
func (g *Gate) WithSandboxRunner(runner sandbox.Runner) *Gate {
	g.SetSandboxRunner(runner)
	return g
}

// Verify runs every configured blocking step until all pass or one fails.
func (g *Gate) Verify(repoPath string) Verdict {
	return g.VerifyContext(context.Background(), repoPath)
}

// VerifyContext runs every configured blocking step with context cancellation
// until all pass, one fails, or ctx is cancelled.
func (g *Gate) VerifyContext(ctx context.Context, repoPath string) Verdict {
	if ctx == nil {
		ctx = context.Background()
	}
	if g == nil || len(g.steps) == 0 {
		return Verdict{
			OK: false,
			Results: []StepResult{
				{
					Name:   "gate",
					OK:     false,
					Output: ErrNoSteps.Error(),
				},
			},
		}
	}
	if strings.TrimSpace(repoPath) == "" {
		return Verdict{
			OK: false,
			Results: []StepResult{
				{
					Name:   "gate",
					OK:     false,
					Output: ErrBlankRepoPath.Error(),
				},
			},
		}
	}

	stepCtx := withGateSandboxRunner(ctx, g.runner)
	verdict := Verdict{
		OK:      true,
		Results: make([]StepResult, 0, len(g.steps)),
	}

	for _, step := range g.steps {
		if err := stepCtx.Err(); err != nil {
			verdict.OK = false
			verdict.Results = append(verdict.Results, StepResult{
				Name:   step.name,
				OK:     false,
				Output: fmt.Sprintf("gate cancelled: %v", err),
			})
			return verdict
		}

		start := time.Now()
		var result StepResult
		if ctxStep, ok := step.step.(ContextStep); ok {
			result = ctxStep.RunContext(stepCtx, repoPath)
		} else {
			result = step.step.Run(repoPath)
		}
		result.Name = step.name
		result.Duration = time.Since(start)

		verdict.Results = append(verdict.Results, result)
		if !result.OK {
			verdict.OK = false
			return verdict
		}
	}

	return verdict
}

// Blocks returns true, indicating this Gate is a real, blocking verifier.
// It implements the Blocker marker interface (task 078).
func (g *Gate) Blocks() bool {
	return true
}
