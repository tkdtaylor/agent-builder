package executor

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"

	"github.com/tkdtaylor/agent-builder/internal/registry"
	"github.com/tkdtaylor/agent-builder/internal/supervisor"
)

// CompleterExecutor adapts a single-shot Completer to the supervisor.Executor seam.
// It sends the prompt to the model, writes the response to <worktree>/result.md,
// and returns a synthetic artifact reference.
type CompleterExecutor struct {
	entry     registry.RegistryEntry
	completer Completer
	worktree  string
}

// Compile-time check that CompleterExecutor satisfies supervisor.Executor.
var _ supervisor.Executor = (*CompleterExecutor)(nil)

// NewCompleterExecutor constructs a CompleterExecutor for entry, completer, and worktree.
func NewCompleterExecutor(entry registry.RegistryEntry, completer Completer, worktree string) *CompleterExecutor {
	return &CompleterExecutor{
		entry:     entry,
		completer: completer,
		worktree:  strings.TrimSpace(worktree),
	}
}

// Run implements supervisor.Executor. It executes the completer, writes the output
// artifact to <worktree>/result.md (0600), and returns supervisor.Result.
func (e *CompleterExecutor) Run(ctx context.Context, task supervisor.Task) (supervisor.Result, error) {
	if e == nil {
		return supervisor.Result{}, errors.New("completer executor: nil executor")
	}
	if e.completer == nil {
		return supervisor.Result{}, errors.New("completer executor: nil completer")
	}
	if strings.TrimSpace(e.worktree) == "" {
		return supervisor.Result{}, errors.New("completer executor: blank worktree")
	}

	prompt := task.Spec
	if prior := strings.TrimSpace(task.PriorFailure); prior != "" {
		prompt += fmt.Sprintf("\n\nYour previous attempt failed the verification gate.\n\n%s\n", prior)
	}

	out, err := e.completer.Complete(ctx, e.entry, prompt)
	if err != nil {
		return supervisor.Result{}, fmt.Errorf("completer executor: complete: %w", err)
	}
	if strings.TrimSpace(out) == "" {
		return supervisor.Result{}, errors.New("completer executor: empty completion output")
	}

	if err := os.MkdirAll(e.worktree, 0o700); err != nil {
		return supervisor.Result{}, fmt.Errorf("completer executor: create worktree: %w", err)
	}

	artifactPath := filepath.Join(e.worktree, "result.md")
	if err := os.WriteFile(artifactPath, []byte(out), 0o600); err != nil {
		return supervisor.Result{}, fmt.Errorf("completer executor: write artifact: %w", err)
	}

	return supervisor.Result{
		Branch: "artifact/result.md",
		OK:     true,
	}, nil
}

// Execute is an alias for Run returning the artifact reference string directly.
func (e *CompleterExecutor) Execute(ctx context.Context, task supervisor.Task) (string, error) {
	res, err := e.Run(ctx, task)
	if err != nil {
		return "", err
	}
	return res.Branch, nil
}
