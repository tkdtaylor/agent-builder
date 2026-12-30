package runtime

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/tkdtaylor/agent-builder/internal/executor/ollamaclient"
	agentloop "github.com/tkdtaylor/agent-builder/internal/loop"
	"github.com/tkdtaylor/agent-builder/internal/recipe"
	"github.com/tkdtaylor/agent-builder/internal/registry"
	"github.com/tkdtaylor/agent-builder/internal/router"
)

func withCatalog192(t *testing.T, entries ...registry.RegistryEntry) {
	t.Helper()
	prev := buildCatalog
	buildCatalog = func(_ Config) (*registry.Catalog, error) {
		cat := registry.NewCatalog()
		for _, e := range entries {
			cat.RegisterEntry(e)
		}
		return cat, nil
	}
	t.Cleanup(func() { buildCatalog = prev })
}

// TC-192-01 (runtime unit coverage): BaseConfigFromEnv permits repo-less
// control-plane startup while enforcing srt, credentials, RunTimeout, and
// MaxAttempts; built-in recipes register automatically when runtime is imported.
func TestTC192_01_BaseConfigFromEnvAndBuiltInRecipeRegistration(t *testing.T) {
	for _, name := range []string{"coding-agent", "docs-fix", "agent-builder-worker", "general-task"} {
		if _, err := recipe.SelectRecipe(name); err != nil {
			t.Fatalf("built-in recipe %q not registered via internal/runtime import: %v", name, err)
		}
	}

	env := map[string]string{
		EnvRunTimeout:                                         "30s",
		EnvMaxAttempts:                                        "2",
		"AGENT_BUILDER_REGISTRY_LOCAL_OLLAMA_ENABLED":         "true",
		"AGENT_BUILDER_REGISTRY_LOCAL_OLLAMA_HARNESS":         "ollama-native",
		"AGENT_BUILDER_REGISTRY_LOCAL_OLLAMA_ENDPOINT":        "http://127.0.0.1:11434",
		"AGENT_BUILDER_REGISTRY_LOCAL_OLLAMA_MODEL":           "qwen3:8b",
		"AGENT_BUILDER_REGISTRY_LOCAL_OLLAMA_CAPABILITY_TIER": "1",
		"AGENT_BUILDER_REGISTRY_LOCAL_OLLAMA_COST_WEIGHT":     "1",
	}

	cfg, err := BaseConfigFromEnv(func(k string) string { return env[k] })
	if err != nil {
		t.Fatalf("BaseConfigFromEnv failed without repo env vars: %v", err)
	}
	if cfg.TaskRoot != "" || cfg.Worktree != "" || cfg.PublishRemote != "" {
		t.Fatalf("BaseConfigFromEnv unexpected repo fields: TaskRoot=%q Worktree=%q PublishRemote=%q",
			cfg.TaskRoot, cfg.Worktree, cfg.PublishRemote)
	}
	if cfg.RunTimeout != 30*time.Second || cfg.MaxAttempts != 2 || !cfg.MaxAttemptsSet {
		t.Fatalf("BaseConfigFromEnv parsed bounds = {RunTimeout:%v MaxAttempts:%d Set:%v}",
			cfg.RunTimeout, cfg.MaxAttempts, cfg.MaxAttemptsSet)
	}

	// ConfigFromEnv with default coding-agent must still require TaskRoot/Worktree/PublishRemote.
	if _, err := ConfigFromEnv(func(k string) string { return env[k] }); err == nil {
		t.Fatal("ConfigFromEnv with default coding-agent must fail when TaskRoot is unset")
	}

	// ConfigFromEnv with AGENT_BUILDER_RECIPE=general-task succeeds without repo env vars.
	env[EnvRecipeName] = "general-task"
	genCfg, err := ConfigFromEnv(func(k string) string { return env[k] })
	if err != nil {
		t.Fatalf("ConfigFromEnv(general-task) failed without repo env vars: %v", err)
	}
	if genCfg.PublishRemote != "artifact://local" {
		t.Errorf("ConfigFromEnv(general-task) PublishRemote = %q, want %q", genCfg.PublishRemote, "artifact://local")
	}

	// BaseConfigFromEnv must still reject deprecated AGENT_BUILDER_SANDBOX_RUNTIME and negative MaxAttempts.
	env[EnvSandboxRuntime] = "srt"
	if _, err := BaseConfigFromEnv(func(k string) string { return env[k] }); err == nil {
		t.Fatal("BaseConfigFromEnv must reject deprecated AGENT_BUILDER_SANDBOX_RUNTIME")
	}
	delete(env, EnvSandboxRuntime)

	env[EnvMaxAttempts] = "-1"
	if _, err := BaseConfigFromEnv(func(k string) string { return env[k] }); !errors.Is(err, agentloop.ErrNegativeMaxAttempts) {
		t.Fatalf("BaseConfigFromEnv negative MaxAttempts err = %v, want ErrNegativeMaxAttempts", err)
	}
}

// TC-192-02: runtime.Run with RecipeName="general-task" and unset Worktree/OutputFile
// executes against a mock Ollama HTTP server without requiring Podman/exec-sandbox,
// removes the temporary worktree on cleanup, and surfaces the full verified artifact
// in stdout / PublishResult; when OutputFile IS set, writes it at mode 0600.
func TestTC192_02_GeneralTaskRunPreservesAndReportsOutput(t *testing.T) {
	t.Setenv(EnvOutputFile, "")

	const expectedVectors = "# Threat Vectors\n\n1. Credential stuffing against exposed endpoints\n2. Supply-chain dependency tampering\n3. SSRF metadata pivot"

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
		w.Header().Set("Content-Type", "application/json")
		resp := ollamaclient.ChatResponse{
			Message: ollamaclient.Message{
				Role:    "assistant",
				Content: expectedVectors,
			},
		}
		_ = json.NewEncoder(w).Encode(resp)
	}))
	t.Cleanup(ollamaSrv.Close)

	withCatalog192(t, registry.RegistryEntry{
		ID:             "local-ollama",
		Harness:        registry.HarnessOllamaNative,
		Endpoint:       ollamaSrv.URL,
		ModelID:        "qwen3:8b",
		CapabilityTier: 1,
		CostWeight:     1,
		Availability:   registry.Availability{Status: registry.AvailStatusAvailable},
	})

	t.Run("unset Worktree and OutputFile surfaces artifact in stdout and cleans up temp worktree", func(t *testing.T) {
		runRecordPath := filepath.Join(t.TempDir(), "run-record.ndjson")
		var stdout bytes.Buffer

		err := Run(context.Background(), Config{
			RecipeName:    "general-task",
			GoalSpec:      "list three threat vectors",
			Worktree:      "",
			OutputFile:    "",
			RunRecordPath: runRecordPath,
			RunTimeout:    10 * time.Second,
			MaxAttempts:   1,
		}, &stdout)
		if err != nil {
			t.Fatalf("Run() unexpected error: %v; stdout=%q", err, stdout.String())
		}

		outStr := stdout.String()
		if !strings.Contains(outStr, "run completed: task general-task-1") {
			t.Errorf("stdout %q missing completion summary", outStr)
		}
		if !strings.Contains(outStr, expectedVectors) {
			t.Errorf("stdout %q missing generated artifact content %q", outStr, expectedVectors)
		}

		recordBytes, err := os.ReadFile(runRecordPath)
		if err != nil {
			t.Fatalf("read run record: %v", err)
		}
		var recordedWorktree string
		for _, line := range strings.Split(strings.TrimSpace(string(recordBytes)), "\n") {
			var ev map[string]any
			if uerr := json.Unmarshal([]byte(line), &ev); uerr == nil && ev["type"] == "run_started" {
				recordedWorktree, _ = ev["worktree"].(string)
			}
		}
		if recordedWorktree == "" {
			t.Fatal("run_started event did not record allocated temporary worktree")
		}
		if _, statErr := os.Stat(recordedWorktree); !os.IsNotExist(statErr) {
			t.Errorf("temporary worktree %q still exists after Run() returned (stat err=%v)", recordedWorktree, statErr)
		}
	})

	t.Run("configured OutputFile persists exact completion output at mode 0600", func(t *testing.T) {
		outputFile := filepath.Join(t.TempDir(), "artifacts", "vectors.md")
		var stdout bytes.Buffer

		err := Run(context.Background(), Config{
			RecipeName:  "general-task",
			GoalSpec:    "list three threat vectors",
			Worktree:    "",
			OutputFile:  outputFile,
			RunTimeout:  10 * time.Second,
			MaxAttempts: 1,
		}, &stdout)
		if err != nil {
			t.Fatalf("Run() with OutputFile unexpected error: %v", err)
		}

		info, err := os.Stat(outputFile)
		if err != nil {
			t.Fatalf("stat OutputFile: %v", err)
		}
		if info.Mode().Perm() != 0o600 {
			t.Errorf("OutputFile mode = %o, want 0600", info.Mode().Perm())
		}
		data, err := os.ReadFile(outputFile)
		if err != nil {
			t.Fatalf("read OutputFile: %v", err)
		}
		if string(data) != expectedVectors {
			t.Errorf("OutputFile content = %q, want %q", string(data), expectedVectors)
		}
		if !strings.Contains(stdout.String(), outputFile) {
			t.Errorf("stdout %q missing OutputFile path %q", stdout.String(), outputFile)
		}
	})
}

// TC-192-03: Completer-mode routing and retry escalation skip non-completer
// entries (codex-cli, gemini-cli) to select completer-capable brains, and
// propagate PriorFailure across live retries.
func TestTC192_03_CompleterModeRoutingSkipsUnsupportedHarnesses(t *testing.T) {
	t.Run("initial selection skips cheaper codex-cli entry and routes to ollama-native", func(t *testing.T) {
		var mu sync.Mutex
		var seenModels []string

		ollamaSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			var req ollamaclient.ChatRequest
			if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
				http.Error(w, err.Error(), http.StatusBadRequest)
				return
			}
			mu.Lock()
			seenModels = append(seenModels, req.Model)
			mu.Unlock()

			w.Header().Set("Content-Type", "application/json")
			_ = json.NewEncoder(w).Encode(ollamaclient.ChatResponse{
				Message: ollamaclient.Message{
					Role:    "assistant",
					Content: "# Routed Report\n\nHandled by ollama-native.",
				},
			})
		}))
		t.Cleanup(ollamaSrv.Close)

		withCatalog192(t,
			registry.RegistryEntry{
				ID:             "codex-cheaper",
				Harness:        registry.HarnessCodexCLI,
				ModelID:        "gpt-5-codex",
				Endpoint:       "https://api.openai.com/v1",
				SecretRef:      "openai-key",
				CapabilityTier: 2,
				CostWeight:     1,
				Availability:   registry.Availability{Status: registry.AvailStatusAvailable},
			},
			registry.RegistryEntry{
				ID:             "local-ollama",
				Harness:        registry.HarnessOllamaNative,
				ModelID:        "qwen3:8b",
				Endpoint:       ollamaSrv.URL,
				CapabilityTier: 2,
				CostWeight:     2,
				Availability:   registry.Availability{Status: registry.AvailStatusAvailable},
			},
		)

		var stdout bytes.Buffer
		err := Run(context.Background(), Config{
			RecipeName:  "general-task",
			GoalSpec:    "summarize deployment risks",
			RunTimeout:  10 * time.Second,
			MaxAttempts: 1,
		}, &stdout)
		if err != nil {
			t.Fatalf("Run() failed instead of skipping codex-cli: %v", err)
		}

		mu.Lock()
		gotModels := append([]string(nil), seenModels...)
		mu.Unlock()
		if len(gotModels) != 1 || gotModels[0] != "qwen3:8b" {
			t.Fatalf("dispatched models = %v, want [\"qwen3:8b\"]", gotModels)
		}
		if !strings.Contains(stdout.String(), "Handled by ollama-native.") {
			t.Errorf("stdout %q missing ollama-native completion output", stdout.String())
		}
	})

	t.Run("retry escalation skips codex-cli and gemini-cli and injects PriorFailure on attempt 2", func(t *testing.T) {
		var mu sync.Mutex
		var requests []ollamaclient.ChatRequest

		ollamaSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			var req ollamaclient.ChatRequest
			if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
				http.Error(w, err.Error(), http.StatusBadRequest)
				return
			}
			mu.Lock()
			requests = append(requests, req)
			mu.Unlock()

			content := "   " // empty completion on tier-1 model triggers retry + escalation
			if req.Model == "qwen3:32b" {
				content = "# Escalated Summary\n\nRecovered on tier-3 completer brain."
			}
			w.Header().Set("Content-Type", "application/json")
			_ = json.NewEncoder(w).Encode(ollamaclient.ChatResponse{
				Message: ollamaclient.Message{
					Role:    "assistant",
					Content: content,
				},
			})
		}))
		t.Cleanup(ollamaSrv.Close)

		withCatalog192(t,
			registry.RegistryEntry{
				ID:             "ollama-tier1",
				Harness:        registry.HarnessOllamaNative,
				ModelID:        "qwen3:8b",
				Endpoint:       ollamaSrv.URL,
				CapabilityTier: 1,
				CostWeight:     1,
				Availability:   registry.Availability{Status: registry.AvailStatusAvailable},
			},
			registry.RegistryEntry{
				ID:             "codex-tier2",
				Harness:        registry.HarnessCodexCLI,
				ModelID:        "gpt-5-codex",
				Endpoint:       "https://api.openai.com/v1",
				CapabilityTier: 2,
				CostWeight:     2,
				Availability:   registry.Availability{Status: registry.AvailStatusAvailable},
			},
			registry.RegistryEntry{
				ID:             "gemini-tier3",
				Harness:        registry.HarnessGeminiCLI,
				ModelID:        "gemini-2.0-pro",
				Endpoint:       "https://gemini.google.com",
				CapabilityTier: 3,
				CostWeight:     3,
				Availability:   registry.Availability{Status: registry.AvailStatusAvailable},
			},
			registry.RegistryEntry{
				ID:             "ollama-tier3",
				Harness:        registry.HarnessOllamaNative,
				ModelID:        "qwen3:32b",
				Endpoint:       ollamaSrv.URL,
				CapabilityTier: 3,
				CostWeight:     5,
				Availability:   registry.Availability{Status: registry.AvailStatusAvailable},
			},
		)

		var stdout bytes.Buffer
		err := Run(context.Background(), Config{
			RecipeName:  "general-task",
			GoalSpec:    "draft postmortem checklist",
			RunTimeout:  10 * time.Second,
			MaxAttempts: 2,
		}, &stdout)
		if err != nil {
			t.Fatalf("Run() retry escalation failed: %v", err)
		}

		mu.Lock()
		gotReqs := append([]ollamaclient.ChatRequest(nil), requests...)
		mu.Unlock()
		if len(gotReqs) != 2 {
			t.Fatalf("ollama HTTP requests = %d, want 2", len(gotReqs))
		}
		if gotReqs[0].Model != "qwen3:8b" || gotReqs[1].Model != "qwen3:32b" {
			t.Fatalf("escalated models = [%q, %q], want [\"qwen3:8b\", \"qwen3:32b\"]", gotReqs[0].Model, gotReqs[1].Model)
		}
		if len(gotReqs[1].Messages) != 1 || !strings.Contains(gotReqs[1].Messages[0].Content, "Your previous attempt failed") {
			t.Errorf("attempt 2 prompt %q missing PriorFailure feedback", gotReqs[1].Messages[0].Content)
		}
	})

	t.Run("catalog with only non-completer entries fails fast with ErrNoEligibleExecutor", func(t *testing.T) {
		withCatalog192(t,
			registry.RegistryEntry{
				ID:             "codex-only",
				Harness:        registry.HarnessCodexCLI,
				CapabilityTier: 2,
				CostWeight:     1,
				Availability:   registry.Availability{Status: registry.AvailStatusAvailable},
			},
		)
		err := Run(context.Background(), Config{
			RecipeName:  "general-task",
			GoalSpec:    "draft checklist",
			RunTimeout:  5 * time.Second,
			MaxAttempts: 1,
		}, io.Discard)
		if !errors.Is(err, router.ErrNoEligibleExecutor) {
			t.Fatalf("Run() error = %v, want errors.Is(err, router.ErrNoEligibleExecutor)", err)
		}
	})
}

// TC-192-04 (L5 live Run coverage): runtime.Run with RecipeName="general-task",
// empty GoalSpec, and TaskRoot pointing at a markdown task directory sends the
// markdown task file contents (not its relative path) to the Ollama HTTP server.
func TestTC192_04_RuntimeRunTaskRootMarkdownSendsFileBodyToModel(t *testing.T) {
	t.Setenv(EnvGoalSpec, "")
	t.Setenv(EnvOutputFile, "")

	taskRoot := t.TempDir()
	if err := os.MkdirAll(filepath.Join(taskRoot, "docs", "plans"), 0o755); err != nil {
		t.Fatalf("mkdir plans: %v", err)
	}
	if err := os.MkdirAll(filepath.Join(taskRoot, "docs", "tasks", "backlog"), 0o755); err != nil {
		t.Fatalf("mkdir backlog: %v", err)
	}
	if err := os.WriteFile(filepath.Join(taskRoot, "docs", "plans", "roadmap.md"), []byte("# Roadmap\n"), 0o600); err != nil {
		t.Fatalf("write roadmap: %v", err)
	}
	taskMarkdown := "# Task 001: Audit Summary\n\n**Project:** security-ops\n**Status:** ready\n\nSummarize the Q4 audit findings in bullet form\n"
	if err := os.WriteFile(filepath.Join(taskRoot, "docs", "tasks", "backlog", "001-report.md"), []byte(taskMarkdown), 0o600); err != nil {
		t.Fatalf("write 001-report.md: %v", err)
	}

	var mu sync.Mutex
	var receivedPrompts []string
	ollamaSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var req ollamaclient.ChatRequest
		if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
			http.Error(w, err.Error(), http.StatusBadRequest)
			return
		}
		mu.Lock()
		if len(req.Messages) > 0 {
			receivedPrompts = append(receivedPrompts, req.Messages[0].Content)
		}
		mu.Unlock()
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(ollamaclient.ChatResponse{
			Message: ollamaclient.Message{
				Role:    "assistant",
				Content: "- Q4 audit clean\n- Zero critical findings\n",
			},
		})
	}))
	t.Cleanup(ollamaSrv.Close)

	withCatalog192(t, registry.RegistryEntry{
		ID:             "local-ollama",
		Harness:        registry.HarnessOllamaNative,
		Endpoint:       ollamaSrv.URL,
		ModelID:        "qwen3:8b",
		CapabilityTier: 1,
		CostWeight:     1,
		Availability:   registry.Availability{Status: registry.AvailStatusAvailable},
	})

	var stdout bytes.Buffer
	err := Run(context.Background(), Config{
		RecipeName:  "general-task",
		TaskRoot:    taskRoot,
		GoalSpec:    "",
		Worktree:    "",
		RunTimeout:  10 * time.Second,
		MaxAttempts: 1,
	}, &stdout)
	if err != nil {
		t.Fatalf("Run() with TaskRoot markdown failed: %v", err)
	}

	mu.Lock()
	gotPrompts := append([]string(nil), receivedPrompts...)
	mu.Unlock()
	if len(gotPrompts) != 1 {
		t.Fatalf("received prompts = %d, want 1", len(gotPrompts))
	}
	if !strings.Contains(gotPrompts[0], "Summarize the Q4 audit findings in bullet form") {
		t.Errorf("model received prompt %q without markdown body", gotPrompts[0])
	}
}
