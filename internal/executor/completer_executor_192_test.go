package executor

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/tkdtaylor/agent-builder/internal/registry"
	"github.com/tkdtaylor/agent-builder/internal/supervisor"
)

type recordingCompleter192 struct {
	prompts []string
	out     string
}

func (r *recordingCompleter192) Complete(_ context.Context, _ registry.RegistryEntry, prompt string) (string, error) {
	r.prompts = append(r.prompts, prompt)
	return r.out, nil
}

// TC-192-04: CompleterExecutor.Run injects task.PriorFailure feedback on retry
// attempts while leaving first-attempt prompts untouched, and SupportsCompleter
// classifies completer-capable harnesses accurately.
func TestTC192_04_CompleterExecutorInjectsPriorFailureOnRetry(t *testing.T) {
	entry := registry.RegistryEntry{
		ID:      "local-ollama",
		Harness: registry.HarnessOllamaNative,
		ModelID: "qwen3:8b",
	}

	t.Run("first attempt with empty PriorFailure sends bare spec", func(t *testing.T) {
		worktree := filepath.Join(t.TempDir(), "wt")
		rec := &recordingCompleter192{out: "# Summary\n\nClean first pass."}
		exec := NewCompleterExecutor(entry, rec, worktree)

		res, err := exec.Run(context.Background(), supervisor.Task{
			ID:           "g1",
			Spec:         "write summary",
			PriorFailure: "",
		})
		if err != nil {
			t.Fatalf("Run() unexpected error: %v", err)
		}
		if !res.OK || res.Branch != "artifact/result.md" {
			t.Fatalf("Run() result = %+v, want {Branch:\"artifact/result.md\", OK:true}", res)
		}
		if len(rec.prompts) != 1 {
			t.Fatalf("recorded prompts = %d, want 1", len(rec.prompts))
		}
		if rec.prompts[0] != "write summary" {
			t.Errorf("attempt 1 prompt = %q, want exact %q", rec.prompts[0], "write summary")
		}
	})

	t.Run("retry attempt with non-empty PriorFailure injects failure feedback", func(t *testing.T) {
		worktree := filepath.Join(t.TempDir(), "wt-retry")
		rec := &recordingCompleter192{out: "# Summary\n\n## Findings\nAll sections present."}
		exec := NewCompleterExecutor(entry, rec, worktree)

		prior := "gate step output-artifact failed: missing section"
		res, err := exec.Run(context.Background(), supervisor.Task{
			ID:           "g1",
			Spec:         "write summary",
			PriorFailure: prior,
		})
		if err != nil {
			t.Fatalf("Run() unexpected error: %v", err)
		}
		if !res.OK {
			t.Fatalf("Run() res.OK = false, want true")
		}
		if len(rec.prompts) != 1 {
			t.Fatalf("recorded prompts = %d, want 1", len(rec.prompts))
		}
		gotPrompt := rec.prompts[0]
		if !strings.Contains(gotPrompt, "write summary") {
			t.Errorf("retry prompt %q missing original task.Spec", gotPrompt)
		}
		if !strings.Contains(gotPrompt, "Your previous attempt failed the verification gate.") {
			t.Errorf("retry prompt %q missing gate-failure framing header", gotPrompt)
		}
		if !strings.Contains(gotPrompt, prior) {
			t.Errorf("retry prompt %q missing PriorFailure detail %q", gotPrompt, prior)
		}

		artifactPath := filepath.Join(worktree, "result.md")
		info, statErr := os.Stat(artifactPath)
		if statErr != nil {
			t.Fatalf("stat result.md: %v", statErr)
		}
		if info.Mode().Perm() != 0o600 {
			t.Errorf("result.md mode = %o, want 0600", info.Mode().Perm())
		}
	})

	t.Run("SupportsCompleter matches CompleterForEntry capability", func(t *testing.T) {
		cases := []struct {
			harness registry.HarnessDriver
			want    bool
		}{
			{harness: registry.HarnessOllamaNative, want: true},
			{harness: registry.HarnessClaudeCLI, want: true},
			{harness: registry.HarnessAntigravityCLI, want: true},
			{harness: registry.HarnessCodexCLI, want: false},
			{harness: registry.HarnessGeminiCLI, want: false},
			{harness: registry.HarnessDriver("unknown-driver"), want: false},
		}
		for _, tc := range cases {
			if got := SupportsCompleter(tc.harness); got != tc.want {
				t.Errorf("SupportsCompleter(%q) = %v, want %v", tc.harness, got, tc.want)
			}
		}
	})
}
