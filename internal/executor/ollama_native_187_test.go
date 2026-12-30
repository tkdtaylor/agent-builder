package executor

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/tkdtaylor/agent-builder/internal/executor/ollamaclient"
	"github.com/tkdtaylor/agent-builder/internal/executor/ollamatoolset"
	"github.com/tkdtaylor/agent-builder/internal/supervisor"
)

// TC-187-05: OllamaNative removes .agent-branch before committing worktree
// changes so the produced branch history contains only model edits (foo.go)
// and never .agent-branch, and rejects whitespace-only branch names.
func TestTC187_05_OllamaNativeRemovesAgentBranchBeforeCommitAndRejectsWhitespaceBranch(t *testing.T) {
	t.Run("removes_agent_branch_before_commit", func(t *testing.T) {
		worktree := t.TempDir()
		initGitRepo(t, worktree)

		toolset, err := ollamatoolset.NewToolSet(worktree)
		if err != nil {
			t.Fatalf("NewToolSet: %v", err)
		}

		chatter := &stubChatter{
			responses: []ollamaclient.ChatResponse{
				{
					Message: ollamaclient.Message{
						Role: "assistant",
						ToolCalls: []ollamaclient.ToolCall{
							{
								Function: ollamaclient.ToolCallFunction{
									Name:      "write_file",
									Arguments: json.RawMessage(`{"path":"foo.go","content":"package main\n"}`),
								},
							},
							{
								Function: ollamaclient.ToolCallFunction{
									Name:      "finish_branch",
									Arguments: json.RawMessage(`{"branch":"task/187-clean"}`),
								},
							},
						},
					},
				},
				{
					Message: ollamaclient.Message{
						Role:    "assistant",
						Content: "Completed task 187.",
					},
				},
			},
		}

		execImpl, err := newOllamaNativeWithChatter(OllamaNativeConfig{
			Endpoint: "http://localhost:11434",
			Model:    "qwen3:8b",
			Worktree: worktree,
		}, chatter, toolset)
		if err != nil {
			t.Fatalf("newOllamaNativeWithChatter: %v", err)
		}

		res, err := execImpl.Run(context.Background(), supervisor.Task{
			ID:   "187",
			Repo: "agent-builder",
			Spec: "docs/tasks/backlog/187-sandboxed-per-command-execution.md",
		})
		if err != nil {
			t.Fatalf("TC-187-05: OllamaNative.Run returned unexpected error: %v", err)
		}
		if !res.OK || res.Branch != "task/187-clean" {
			t.Fatalf("TC-187-05: Result = %+v, want {Branch:task/187-clean OK:true}", res)
		}

		if _, statErr := os.Stat(filepath.Join(worktree, ".agent-branch")); !errors.Is(statErr, os.ErrNotExist) {
			t.Fatalf("TC-187-05: .agent-branch remained on disk after OllamaNative.Run (stat err=%v)", statErr)
		}

		cmd := exec.Command("git", "show", "--name-only", "--pretty=format:", "HEAD")
		cmd.Dir = worktree
		out, err := cmd.CombinedOutput()
		if err != nil {
			t.Fatalf("git show HEAD: %v: %s", err, string(out))
		}
		names := strings.Fields(string(out))
		foundFoo := false
		for _, n := range names {
			if n == ".agent-branch" {
				t.Fatalf("TC-187-05: .agent-branch was committed onto HEAD: %v", names)
			}
			if n == "foo.go" {
				foundFoo = true
			}
		}
		if !foundFoo {
			t.Fatalf("TC-187-05: foo.go missing from HEAD commit files: %v", names)
		}
	})

	t.Run("rejects_whitespace_only_branch", func(t *testing.T) {
		worktree := t.TempDir()
		initGitRepo(t, worktree)

		toolset, err := ollamatoolset.NewToolSet(worktree)
		if err != nil {
			t.Fatalf("NewToolSet: %v", err)
		}

		chatter := &stubChatter{
			responses: []ollamaclient.ChatResponse{
				{
					Message: ollamaclient.Message{
						Role: "assistant",
						ToolCalls: []ollamaclient.ToolCall{
							{
								Function: ollamaclient.ToolCallFunction{
									Name:      "write_file",
									Arguments: json.RawMessage(`{"path":"foo.go","content":"package main\n"}`),
								},
							},
							{
								Function: ollamaclient.ToolCallFunction{
									Name:      "finish_branch",
									Arguments: json.RawMessage(`{"branch":"   \t\n  "}`),
								},
							},
						},
					},
				},
				{
					Message: ollamaclient.Message{
						Role:    "assistant",
						Content: "Done.",
					},
				},
			},
		}

		execImpl, err := newOllamaNativeWithChatter(OllamaNativeConfig{
			Endpoint: "http://localhost:11434",
			Model:    "qwen3:8b",
			Worktree: worktree,
		}, chatter, toolset)
		if err != nil {
			t.Fatalf("newOllamaNativeWithChatter: %v", err)
		}

		res, err := execImpl.Run(context.Background(), supervisor.Task{
			ID:   "187",
			Repo: "agent-builder",
			Spec: "spec",
		})
		if err != nil {
			t.Fatalf("TC-187-05: unexpected error on whitespace branch: %v", err)
		}
		if res.OK || res.Branch != "" {
			t.Fatalf("TC-187-05: expected incomplete result on whitespace branch, got %+v", res)
		}
		if _, statErr := os.Stat(filepath.Join(worktree, ".agent-branch")); !errors.Is(statErr, os.ErrNotExist) {
			t.Fatalf("TC-187-05: whitespace finish_branch left .agent-branch on disk (stat err=%v)", statErr)
		}
	})
}
