package executor

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"testing"

	"github.com/tkdtaylor/agent-builder/internal/registry"
	"github.com/tkdtaylor/agent-builder/internal/supervisor"
)

type stubCompleter struct {
	out string
	err error
}

func (s *stubCompleter) Complete(ctx context.Context, entry registry.RegistryEntry, prompt string) (string, error) {
	if s.err != nil {
		return "", s.err
	}
	return s.out, nil
}

// TC-183-01: CompleterExecutor writes result.md and rejects empty output.
func TestTC183_01_CompleterExecutorWritesResultAndRejectsEmpty(t *testing.T) {
	entry := registry.RegistryEntry{
		ID:      "test-ollama",
		Harness: registry.HarnessOllamaNative,
		ModelID: "llama3",
	}

	t.Run("successful completion writes result.md and returns artifact reference", func(t *testing.T) {
		tempDir := t.TempDir()
		worktree := filepath.Join(tempDir, "worktree")

		comp := &stubCompleter{out: "audit report contents"}
		exec := NewCompleterExecutor(entry, comp, worktree)

		task := supervisor.Task{
			ID:   "t-001",
			Spec: "generate security audit",
		}

		res, err := exec.Run(context.Background(), task)
		if err != nil {
			t.Fatalf("Run() unexpected error: %v", err)
		}
		if !res.OK {
			t.Errorf("Run() res.OK = false, want true")
		}
		if res.Branch != "artifact/result.md" {
			t.Errorf("Run() res.Branch = %q, want %q", res.Branch, "artifact/result.md")
		}

		resultFile := filepath.Join(worktree, "result.md")
		data, err := os.ReadFile(resultFile)
		if err != nil {
			t.Fatalf("read result.md: %v", err)
		}
		if string(data) != "audit report contents" {
			t.Errorf("result.md content = %q, want %q", string(data), "audit report contents")
		}

		// Also verify Execute alias returns artifact string
		ref, err := exec.Execute(context.Background(), task)
		if err != nil {
			t.Fatalf("Execute() unexpected error: %v", err)
		}
		if ref != "artifact/result.md" {
			t.Errorf("Execute() ref = %q, want %q", ref, "artifact/result.md")
		}
	})

	t.Run("whitespace-only completion fails closed", func(t *testing.T) {
		tempDir := t.TempDir()
		comp := &stubCompleter{out: "   \n\t  "}
		exec := NewCompleterExecutor(entry, comp, tempDir)

		task := supervisor.Task{
			ID:   "t-002",
			Spec: "generate empty report",
		}

		_, err := exec.Run(context.Background(), task)
		if err == nil {
			t.Fatal("Run() expected error for whitespace completion, got nil")
		}
	})

	t.Run("completer error fails closed", func(t *testing.T) {
		tempDir := t.TempDir()
		comp := &stubCompleter{err: errors.New("inference backend down")}
		exec := NewCompleterExecutor(entry, comp, tempDir)

		task := supervisor.Task{
			ID:   "t-003",
			Spec: "failing spec",
		}

		_, err := exec.Run(context.Background(), task)
		if err == nil {
			t.Fatal("Run() expected error when completer returns error, got nil")
		}
	})

	t.Run("nil completer or blank worktree fails closed", func(t *testing.T) {
		execNilComp := NewCompleterExecutor(entry, nil, t.TempDir())
		task := supervisor.Task{ID: "t-004", Spec: "spec"}
		if _, err := execNilComp.Run(context.Background(), task); err == nil {
			t.Error("Run() expected error for nil completer, got nil")
		}

		comp := &stubCompleter{out: "ok"}
		execBlankWorktree := NewCompleterExecutor(entry, comp, "")
		if _, err := execBlankWorktree.Run(context.Background(), task); err == nil {
			t.Error("Run() expected error for blank worktree, got nil")
		}
	})
}
