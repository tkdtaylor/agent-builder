package generaltask

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/tkdtaylor/agent-builder/internal/executor"
	"github.com/tkdtaylor/agent-builder/internal/recipe"
	"github.com/tkdtaylor/agent-builder/internal/registry"
	"github.com/tkdtaylor/agent-builder/internal/supervisor"
)

type recordingTaskCompleter192 struct {
	prompts []string
}

func (r *recordingTaskCompleter192) Complete(_ context.Context, _ registry.RegistryEntry, prompt string) (string, error) {
	r.prompts = append(r.prompts, prompt)
	return "- Finding 1\n- Finding 2\n- Finding 3\n", nil
}

// TC-192-04: TaskRoot markdown fallback loads the markdown file body into the
// prompt passed to Completer.Complete rather than merely the relative path, and
// ArtifactResultSink.Publish preserves artifact content in PublishResult and
// atomically writes OutputFile at mode 0600.
func TestTC192_04_TaskRootMarkdownLoadsPromptBodyAndSinkPreservesArtifact(t *testing.T) {
	t.Run("TaskRoot markdown task passes full file body to Completer", func(t *testing.T) {
		t.Setenv("AGENT_BUILDER_GOAL_SPEC", "")
		t.Setenv("AGENT_BUILDER_OUTPUT_FILE", "")

		taskRoot := t.TempDir()
		plansDir := filepath.Join(taskRoot, "docs", "plans")
		backlogDir := filepath.Join(taskRoot, "docs", "tasks", "backlog")
		if err := os.MkdirAll(plansDir, 0o755); err != nil {
			t.Fatalf("mkdir plans: %v", err)
		}
		if err := os.MkdirAll(backlogDir, 0o755); err != nil {
			t.Fatalf("mkdir backlog: %v", err)
		}

		if err := os.WriteFile(filepath.Join(plansDir, "roadmap.md"), []byte("# Roadmap\n"), 0o600); err != nil {
			t.Fatalf("write roadmap.md: %v", err)
		}

		taskBody := "# Task 001: Q4 Audit Summary\n\n**Project:** security-ops\n**Status:** ready\n\nSummarize the Q4 audit findings in bullet form\n"
		if err := os.WriteFile(filepath.Join(backlogDir, "001-report.md"), []byte(taskBody), 0o600); err != nil {
			t.Fatalf("write 001-report.md: %v", err)
		}

		recRecipe, err := recipe.SelectRecipe("general-task")
		if err != nil {
			t.Fatalf("SelectRecipe(\"general-task\"): %v", err)
		}

		worktree := t.TempDir()
		cfg := recipe.FactoryConfig{
			TaskRootVal: taskRoot,
			WorktreeVal: worktree,
		}
		src, err := recRecipe.GoalSourceFactory(cfg)
		if err != nil {
			t.Fatalf("GoalSourceFactory: %v", err)
		}

		task, ok, err := src.Next()
		if err != nil || !ok {
			t.Fatalf("src.Next(): ok=%v err=%v", ok, err)
		}
		if task.ID != "001" {
			t.Errorf("task.ID = %q, want %q", task.ID, "001")
		}
		if task.Spec == "docs/tasks/backlog/001-report.md" {
			t.Fatalf("task.Spec remained a relative file path %q instead of loading markdown contents", task.Spec)
		}

		recComp := &recordingTaskCompleter192{}
		entry := registry.RegistryEntry{
			ID:      "local-ollama",
			Harness: registry.HarnessOllamaNative,
			ModelID: "qwen3:8b",
		}
		compExec := executor.NewCompleterExecutor(entry, recComp, worktree)
		if _, err := compExec.Run(context.Background(), task); err != nil {
			t.Fatalf("CompleterExecutor.Run: %v", err)
		}

		if len(recComp.prompts) != 1 {
			t.Fatalf("recorded prompts = %d, want 1", len(recComp.prompts))
		}
		if !strings.Contains(recComp.prompts[0], "Summarize the Q4 audit findings in bullet form") {
			t.Errorf("Completer prompt %q missing markdown body text", recComp.prompts[0])
		}
	})

	t.Run("ArtifactResultSink preserves artifact in PublishResult and writes OutputFile atomically at 0600", func(t *testing.T) {
		t.Setenv("AGENT_BUILDER_OUTPUT_FILE", "")

		worktree := t.TempDir()
		expected := "# Threat Vectors\n\n1. Vector A\n2. Vector B\n3. Vector C\n"
		if err := os.WriteFile(filepath.Join(worktree, "result.md"), []byte(expected), 0o600); err != nil {
			t.Fatalf("write result.md: %v", err)
		}

		// Case 1: OutputFile unset - verified content preserved in PublishResult.PRID.
		unsetSink := &ArtifactResultSink{Worktree: worktree}
		resUnset, err := unsetSink.Publish(context.Background(), supervisor.PublishRequest{
			Task:     supervisor.Task{ID: "t-unset"},
			Worktree: worktree,
			Branch:   "artifact/result.md",
		})
		if err != nil {
			t.Fatalf("Publish (OutputFile unset): %v", err)
		}
		if resUnset.PRID != expected {
			t.Errorf("PublishResult.PRID (unset OutputFile) = %q, want %q", resUnset.PRID, expected)
		}

		// Case 2: OutputFile set (overwriting a pre-existing 0644 file) - tightened to 0600.
		outDir := t.TempDir()
		outFile := filepath.Join(outDir, "persisted", "result.md")
		if err := os.MkdirAll(filepath.Dir(outFile), 0o755); err != nil {
			t.Fatalf("mkdir outFile parent: %v", err)
		}
		if err := os.WriteFile(outFile, []byte("stale"), 0o644); err != nil {
			t.Fatalf("seed loose outFile: %v", err)
		}

		setSink := &ArtifactResultSink{
			Worktree:   worktree,
			OutputFile: outFile,
		}
		resSet, err := setSink.Publish(context.Background(), supervisor.PublishRequest{
			Task:     supervisor.Task{ID: "t-set"},
			Worktree: worktree,
			Branch:   "artifact/result.md",
		})
		if err != nil {
			t.Fatalf("Publish (OutputFile set): %v", err)
		}
		if resSet.PRURL != outFile {
			t.Errorf("PublishResult.PRURL = %q, want %q", resSet.PRURL, outFile)
		}
		if resSet.PRID != expected {
			t.Errorf("PublishResult.PRID = %q, want %q", resSet.PRID, expected)
		}

		info, err := os.Stat(outFile)
		if err != nil {
			t.Fatalf("stat outFile: %v", err)
		}
		if info.Mode().Perm() != 0o600 {
			t.Errorf("outFile mode = %o, want 0600", info.Mode().Perm())
		}
		gotBytes, err := os.ReadFile(outFile)
		if err != nil {
			t.Fatalf("read outFile: %v", err)
		}
		if string(gotBytes) != expected {
			t.Errorf("outFile content = %q, want %q", string(gotBytes), expected)
		}
	})
}
