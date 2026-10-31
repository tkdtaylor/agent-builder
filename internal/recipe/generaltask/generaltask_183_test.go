package generaltask

import (
	"context"
	"os"
	"path/filepath"
	"testing"

	"github.com/tkdtaylor/agent-builder/internal/recipe"
	"github.com/tkdtaylor/agent-builder/internal/supervisor"
)

// TC-183-02: OutputArtifactGate and ArtifactResultSink behavior.
func TestTC183_02_OutputArtifactGateAndArtifactResultSink(t *testing.T) {
	t.Run("OutputArtifactGate Check and Verify on empty and populated directory", func(t *testing.T) {
		tempDir := t.TempDir()
		gate := &OutputArtifactGate{
			Worktree:     tempDir,
			ArtifactName: "result.md",
		}

		if !gate.Blocks() {
			t.Errorf("gate.Blocks() = false, want true")
		}

		// (a) Empty directory: result.md is missing
		check1 := gate.Check(context.Background())
		if check1.Passed {
			t.Errorf("gate.Check() on empty dir returned Passed = true, want false")
		}
		if check1.OK {
			t.Errorf("gate.Check() on empty dir returned OK = true, want false")
		}

		verdict1 := gate.Verify(tempDir)
		if verdict1.OK {
			t.Errorf("gate.Verify() on empty dir returned OK = true, want false")
		}

		// (b) Write whitespace-only file: still fails
		resultPath := filepath.Join(tempDir, "result.md")
		if err := os.WriteFile(resultPath, []byte("   \n\t  "), 0o600); err != nil {
			t.Fatalf("write whitespace result.md: %v", err)
		}
		checkEmpty := gate.Check(context.Background())
		if checkEmpty.Passed {
			t.Errorf("gate.Check() on empty content returned Passed = true, want false")
		}

		// (c) Write valid content: passes
		validContent := "# Audit Report\n\nAll checks passed."
		if err := os.WriteFile(resultPath, []byte(validContent), 0o600); err != nil {
			t.Fatalf("write valid result.md: %v", err)
		}

		check2 := gate.Check(context.Background())
		if !check2.Passed {
			t.Errorf("gate.Check() on valid content returned Passed = false, want true: %s", check2.Detail)
		}
		if !check2.OK {
			t.Errorf("gate.Check() on valid content returned OK = false, want true")
		}

		verdict2 := gate.Verify(tempDir)
		if !verdict2.OK {
			t.Errorf("gate.Verify() on valid content returned OK = false, want true")
		}
	})

	t.Run("ArtifactResultSink writes to OutputFile without git or gh", func(t *testing.T) {
		tempDir := t.TempDir()
		worktree := filepath.Join(tempDir, "worktree")
		if err := os.MkdirAll(worktree, 0o700); err != nil {
			t.Fatalf("mkdir worktree: %v", err)
		}

		content := "Generated report summary payload"
		if err := os.WriteFile(filepath.Join(worktree, "result.md"), []byte(content), 0o600); err != nil {
			t.Fatalf("write result.md: %v", err)
		}

		outputFile := filepath.Join(tempDir, "nested", "out", "summary.md")
		sink := &ArtifactResultSink{
			Worktree:   worktree,
			OutputFile: outputFile,
		}

		req := supervisor.PublishRequest{
			Task:     supervisor.Task{ID: "t-1"},
			Worktree: worktree,
			Branch:   "artifact/result.md",
		}

		res, err := sink.Publish(context.Background(), req)
		if err != nil {
			t.Fatalf("Publish() unexpected error: %v", err)
		}
		if res.Branch != "artifact/result.md" {
			t.Errorf("res.Branch = %q, want %q", res.Branch, "artifact/result.md")
		}

		data, err := os.ReadFile(outputFile)
		if err != nil {
			t.Fatalf("read output file: %v", err)
		}
		if string(data) != content {
			t.Errorf("output file content = %q, want %q", string(data), content)
		}
	})

	t.Run("general-task recipe registration and factories", func(t *testing.T) {
		rec, err := recipe.SelectRecipe("general-task")
		if err != nil {
			t.Fatalf("SelectRecipe(\"general-task\"): %v", err)
		}
		if rec.Name != "general-task" {
			t.Errorf("rec.Name = %q, want \"general-task\"", rec.Name)
		}
		if rec.BlockWiring["executor_mode"] != "completer" {
			t.Errorf("BlockWiring[\"executor_mode\"] = %v, want \"completer\"", rec.BlockWiring["executor_mode"])
		}

		// Test GoalSourceFactory with GoalSpec
		cfg := recipe.FactoryConfig{
			GoalSpecVal: "draft security summary",
		}
		src, err := rec.GoalSourceFactory(cfg)
		if err != nil {
			t.Fatalf("GoalSourceFactory: %v", err)
		}
		task, ok, err := src.Next()
		if err != nil || !ok {
			t.Fatalf("src.Next(): ok=%v err=%v", ok, err)
		}
		if task.Spec != "draft security summary" {
			t.Errorf("task.Spec = %q, want \"draft security summary\"", task.Spec)
		}

		// Subsequent call returns false
		_, ok, _ = src.Next()
		if ok {
			t.Error("src.Next() second call ok = true, want false")
		}
	})
}
