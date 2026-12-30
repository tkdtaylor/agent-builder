package cli

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"

	"github.com/tkdtaylor/agent-builder/internal/executor/ollamaclient"
	"github.com/tkdtaylor/agent-builder/internal/policy"
	"github.com/tkdtaylor/agent-builder/internal/recipe"
	runtimewiring "github.com/tkdtaylor/agent-builder/internal/runtime"
)

// TC-192-01: Repo-less orchestrate (and daemon) startup and general-task
// execution succeed without coding env vars (AGENT_BUILDER_TASK_ROOT,
// AGENT_BUILDER_WORKTREE, AGENT_BUILDER_PUBLISH_REMOTE), deliver the generated
// artifact over Reporter before temp worktree cleanup, and fail coding-agent
// sub-goals cleanly at worker dispatch without crashing the control plane.
func TestTC192_01_RepoLessOrchestrateAndDaemonGeneralTaskEndToEnd(t *testing.T) {
	const postmortemArtifact = "# Incident Postmortem Template\n\n## Summary\n## Root Cause\n## Action Items"

	var mu sync.Mutex
	var prompts []string
	ollamaSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/api/chat" {
			http.NotFound(w, r)
			return
		}
		var req ollamaclient.ChatRequest
		if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
			http.Error(w, err.Error(), http.StatusBadRequest)
			return
		}
		mu.Lock()
		if len(req.Messages) > 0 {
			prompts = append(prompts, req.Messages[0].Content)
		}
		mu.Unlock()

		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(ollamaclient.ChatResponse{
			Message: ollamaclient.Message{
				Role:    "assistant",
				Content: postmortemArtifact,
			},
		})
	}))
	t.Cleanup(ollamaSrv.Close)

	configureRepoLessEnv := func(t *testing.T) {
		t.Helper()
		writeSigningKeyFile(t)

		// Explicitly leave coding-only repository env vars unset.
		t.Setenv(runtimewiring.EnvTaskRoot, "")
		t.Setenv(runtimewiring.EnvWorktree, "")
		t.Setenv(runtimewiring.EnvPublishRemote, "")
		t.Setenv(runtimewiring.EnvOutputFile, "")
		t.Setenv(runtimewiring.EnvExecSandboxBin, "")
		t.Setenv(runtimewiring.EnvExecBoxLauncher, "")
		t.Setenv("ANTHROPIC_API_KEY", "")
		t.Setenv("CLAUDE_CODE_OAUTH_TOKEN", "")

		t.Setenv(runtimewiring.EnvRunTimeout, "30s")
		t.Setenv(runtimewiring.EnvMaxAttempts, "1")
		t.Setenv(EnvGoalMaxAttempts, "1")
		t.Setenv(EnvRequireApproval, "false")
		t.Setenv(EnvIntake, "auto")

		t.Setenv("AGENT_BUILDER_REGISTRY_LOCAL_OLLAMA_ENABLED", "true")
		t.Setenv("AGENT_BUILDER_REGISTRY_LOCAL_OLLAMA_HARNESS", "ollama-native")
		t.Setenv("AGENT_BUILDER_REGISTRY_LOCAL_OLLAMA_ENDPOINT", ollamaSrv.URL)
		t.Setenv("AGENT_BUILDER_REGISTRY_LOCAL_OLLAMA_MODEL", "qwen3:8b")
		t.Setenv("AGENT_BUILDER_REGISTRY_LOCAL_OLLAMA_CAPABILITY_TIER", "1")
		t.Setenv("AGENT_BUILDER_REGISTRY_LOCAL_OLLAMA_COST_WEIGHT", "1")
	}

	t.Run("repo_less_orchestrate_delivers_general_task_artifact_and_fails_coding_subgoal_cleanly", func(t *testing.T) {
		configureRepoLessEnv(t)

		stdin := strings.NewReader(strings.Join([]string{
			"general-task: draft incident postmortem template",
			"coding-agent: fix bug",
		}, "\n") + "\n")

		var stdout, stderr syncBuffer
		ctx, cancel := context.WithCancel(context.Background())
		defer cancel()

		oc, cleanup, err := assembleOrchestrate(Config{
			Stdin:  stdin,
			Stdout: &stdout,
			Stderr: &stderr,
		}, assembleOverrides{
			ctx:          ctx,
			policyClient: &perActionPolicy{spawnPlan: policy.DecisionAllow, spawnWorker: map[string]policy.Decision{}},
		})
		if err != nil {
			t.Fatalf("assembleOrchestrate failed without coding env vars: %v (stderr=%s)", err, stderr.String())
		}
		defer cleanup()

		if err := runControlLoop(ctx, oc); err != nil {
			t.Fatalf("runControlLoop returned error: %v (stderr=%s)", err, stderr.String())
		}

		mu.Lock()
		gotPrompts := append([]string(nil), prompts...)
		mu.Unlock()
		if len(gotPrompts) != 1 || !strings.Contains(gotPrompts[0], "draft incident postmortem template") {
			t.Fatalf("recorded Ollama prompts = %v, want 1 prompt containing 'draft incident postmortem template'", gotPrompts)
		}

		reported := stdout.String()
		if !strings.Contains(reported, postmortemArtifact) {
			t.Errorf("Reporter output missing produced general-task artifact %q;\nreported:\n%s", postmortemArtifact, reported)
		}
		if !strings.Contains(reported, "[OK] general-task") {
			t.Errorf("Reporter output missing '[OK] general-task';\nreported:\n%s", reported)
		}
		if !strings.Contains(reported, "[FAIL] coding-agent") {
			t.Errorf("Reporter output missing '[FAIL] coding-agent';\nreported:\n%s", reported)
		}
		if !strings.Contains(reported, runtimewiring.EnvWorktree) || !strings.Contains(reported, runtimewiring.EnvTaskRoot) {
			t.Errorf("coding-agent dispatch failure report must name missing %s / %s;\nreported:\n%s",
				runtimewiring.EnvWorktree, runtimewiring.EnvTaskRoot, reported)
		}
	})

	t.Run("repo_less_daemon_starts_and_delivers_general_task_artifact", func(t *testing.T) {
		configureRepoLessEnv(t)

		lockPath := filepath.Join(t.TempDir(), "daemon-192.lock")
		t.Setenv(EnvDaemonLock, lockPath)

		var stdout, stderr syncBuffer
		ctx, cancel := context.WithCancel(context.Background())
		defer cancel()

		code := runDaemonWith(
			Config{
				Stdin:  strings.NewReader("general-task: draft incident postmortem template\n"),
				Stdout: &stdout,
				Stderr: &stderr,
			},
			nil,
			ctx,
			assembleOverrides{
				ctx:          ctx,
				policyClient: &perActionPolicy{spawnPlan: policy.DecisionAllow, spawnWorker: map[string]policy.Decision{}},
			},
		)
		if code != ExitOK {
			t.Fatalf("runDaemonWith exit = %d, want ExitOK (%d); stderr=%s", code, ExitOK, stderr.String())
		}
		if !strings.Contains(stdout.String(), postmortemArtifact) {
			t.Errorf("daemon stdout missing produced general-task artifact;\nstdout:\n%s", stdout.String())
		}
		if _, err := os.Stat(lockPath); !os.IsNotExist(err) {
			t.Errorf("daemon lock file %q was not removed after graceful exit (err=%v)", lockPath, err)
		}
	})
}

// TC-192-05: Built-in recipes are registered consistently and selectable across
// runtime and CLI control-plane entrypoints.
func TestTC192_05_BuiltInRecipesRegisteredConsistently(t *testing.T) {
	for _, name := range []string{"coding-agent", "docs-fix", "agent-builder-worker", "general-task"} {
		rec, err := recipe.SelectRecipe(name)
		if err != nil {
			t.Fatalf("SelectRecipe(%q) failed: %v", name, err)
		}
		if rec.Name != name {
			t.Errorf("SelectRecipe(%q).Name = %q, want %q", name, rec.Name, name)
		}
	}
}
