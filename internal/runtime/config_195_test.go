package runtime

import (
	"bytes"
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	agentloop "github.com/tkdtaylor/agent-builder/internal/loop"
	"github.com/tkdtaylor/agent-builder/internal/supervisor"
)

// TC-195-05: ConfigFromEnv permits non-Claude cloud registries and disk OAuth
// credentials via the injected getenv lookup.
func TestTC195_05_ConfigFromEnvPermitsNonClaudeRegistryAndDiskOAuth(t *testing.T) {
	t.Run("codex-only cloud registry with OPENAI secret and no Anthropic credentials succeeds", func(t *testing.T) {
		env := map[string]string{
			EnvTaskRoot:                                    "/tmp/tasks",
			EnvWorktree:                                    "/tmp/work",
			EnvExecBoxLauncher:                             "containment/execution-box/run.sh",
			EnvRunTimeout:                                  "5m",
			EnvMaxAttempts:                                 "2",
			EnvPublishRemote:                               "origin",
			"AGENT_BUILDER_REGISTRY_CODEX_ENABLED":         "true",
			"AGENT_BUILDER_REGISTRY_CODEX_HARNESS":         "codex-cli",
			"AGENT_BUILDER_REGISTRY_CODEX_ENDPOINT":        "https://api.openai.com/v1",
			"AGENT_BUILDER_REGISTRY_CODEX_SECRET_REF":      "openai-key",
			"AGENT_BUILDER_REGISTRY_CODEX_MODEL":           "gpt-5-codex",
			"AGENT_BUILDER_REGISTRY_CODEX_CAPABILITY_TIER": "2",
			"AGENT_BUILDER_REGISTRY_CODEX_COST_WEIGHT":     "5",
			"AGENT_BUILDER_SECRET_OPENAI_KEY":              "sk-test",
			"ANTHROPIC_API_KEY":                            "",
			"CLAUDE_CODE_OAUTH_TOKEN":                      "",
		}

		cfg, err := ConfigFromEnv(func(key string) string {
			return env[key]
		})
		if err != nil {
			t.Fatalf("TC-195-05(a): ConfigFromEnv failed for codex-only registry: %v", err)
		}
		if cfg.ClaudeToken != "" || cfg.ClaudeOAuthToken != "" {
			t.Fatalf("TC-195-05(a): expected empty Claude tokens, got auth=%q oauth=%q", cfg.ClaudeToken, cfg.ClaudeOAuthToken)
		}

		// Fail-closed mutation check: without AGENT_BUILDER_SECRET_OPENAI_KEY, ConfigFromEnv must reject.
		delete(env, "AGENT_BUILDER_SECRET_OPENAI_KEY")
		if _, err := ConfigFromEnv(func(key string) string { return env[key] }); err == nil {
			t.Fatal("TC-195-05(a): expected error when codex SECRET_REF token is missing")
		}
	})

	t.Run("disk OAuth credentials in HOME/.claude/.credentials.json satisfy ConfigFromEnv", func(t *testing.T) {
		tmpHome := t.TempDir()
		claudeDir := filepath.Join(tmpHome, ".claude")
		if err := os.MkdirAll(claudeDir, 0o700); err != nil {
			t.Fatalf("mkdir .claude: %v", err)
		}
		credPath := filepath.Join(claudeDir, ".credentials.json")
		credJSON := `{"claudeAiOauth":{"accessToken":"disk-oauth-token-195","refreshToken":"refresh-never-read"}}`
		if err := os.WriteFile(credPath, []byte(credJSON), 0o600); err != nil {
			t.Fatalf("write credentials.json: %v", err)
		}

		env := map[string]string{
			"HOME":             tmpHome,
			EnvTaskRoot:        "/tmp/tasks",
			EnvWorktree:        "/tmp/work",
			EnvExecBoxLauncher: "containment/execution-box/run.sh",
			EnvRunTimeout:      "5m",
			EnvMaxAttempts:     "1",
			EnvPublishRemote:   "origin",
		}

		cfg, err := ConfigFromEnv(func(key string) string {
			return env[key]
		})
		if err != nil {
			t.Fatalf("TC-195-05(b): ConfigFromEnv failed with disk OAuth credentials: %v", err)
		}
		if cfg.ClaudeOAuthToken != "disk-oauth-token-195" {
			t.Fatalf("TC-195-05(b): ClaudeOAuthToken = %q, want %q", cfg.ClaudeOAuthToken, "disk-oauth-token-195")
		}
		if cfg.ClaudeToken != "" {
			t.Fatalf("TC-195-05(b): ClaudeToken = %q, want empty", cfg.ClaudeToken)
		}
	})
}

type spyExecutor195 struct {
	calls int
}

func (s *spyExecutor195) Run(_ context.Context, _ supervisor.Task) (supervisor.Result, error) {
	s.calls++
	return supervisor.Result{Branch: "task/should-never-run", OK: true}, nil
}

// TC-195-06: runtime.Run honors AGENT_BUILDER_MAX_ATTEMPTS=0 per behavior B-011
// (0 executor attempts, task file marked needs-human, escalated error returned).
func TestTC195_06_RuntimeRunHonorsZeroMaxAttempts(t *testing.T) {
	root := t.TempDir()
	taskRoot := filepath.Join(root, "tasks")
	worktree := filepath.Join(root, "worktree")
	if err := os.MkdirAll(filepath.Join(taskRoot, "docs/plans"), 0o755); err != nil {
		t.Fatalf("mkdir plans: %v", err)
	}
	if err := os.MkdirAll(filepath.Join(taskRoot, "docs/tasks/backlog"), 0o755); err != nil {
		t.Fatalf("mkdir backlog: %v", err)
	}
	if err := os.MkdirAll(worktree, 0o755); err != nil {
		t.Fatalf("mkdir worktree: %v", err)
	}

	roadmapPath := filepath.Join(taskRoot, "docs/plans/roadmap.md")
	if err := os.WriteFile(roadmapPath, []byte("# Roadmap\n"), 0o600); err != nil {
		t.Fatalf("write roadmap: %v", err)
	}
	taskFile := filepath.Join(taskRoot, "docs/tasks/backlog/001-zero-attempts.md")
	initialTask := "# Task 001: zero max attempts fixture\n\n**Project:** agent-builder\n**Created:** 2026-12-30\n**Status:** ready\n\n## Goal\nTest B-011 MaxAttempts == 0.\n"
	if err := os.WriteFile(taskFile, []byte(initialTask), 0o600); err != nil {
		t.Fatalf("write task file: %v", err)
	}

	launcherPath := filepath.Join(root, "fake-launcher.sh")
	if err := os.WriteFile(launcherPath, []byte("#!/bin/sh\nexit 0\n"), 0o755); err != nil {
		t.Fatalf("write fake launcher: %v", err)
	}

	env := map[string]string{
		EnvTaskRoot:         taskRoot,
		EnvWorktree:         worktree,
		EnvExecBoxLauncher:  launcherPath,
		EnvRunTimeout:       "5s",
		EnvMaxAttempts:      "0",
		EnvPublishRemote:    "origin",
		"ANTHROPIC_API_KEY": "sk-test-195",
	}

	cfg, err := ConfigFromEnv(func(key string) string {
		return env[key]
	})
	if err != nil {
		t.Fatalf("TC-195-06 ConfigFromEnv failed: %v", err)
	}
	if cfg.MaxAttempts != 0 || !cfg.MaxAttemptsSet {
		t.Fatalf("TC-195-06 cfg.MaxAttempts=%d MaxAttemptsSet=%v, want 0 and true", cfg.MaxAttempts, cfg.MaxAttemptsSet)
	}

	spy := &spyExecutor195{}
	cfg.Executor = spy

	var stdout bytes.Buffer
	runErr := Run(context.Background(), cfg, &stdout)
	if runErr == nil {
		t.Fatal("TC-195-06 expected escalated error from runtime.Run when MaxAttempts == 0, got nil")
	}
	if !strings.Contains(runErr.Error(), "escalated after 0 attempts") {
		t.Fatalf("TC-195-06 runtime.Run error = %q, want 'escalated after 0 attempts'", runErr.Error())
	}
	if spy.calls != 0 {
		t.Fatalf("TC-195-06 spy executor calls = %d, want 0", spy.calls)
	}

	updatedTaskBytes, err := os.ReadFile(taskFile)
	if err != nil {
		t.Fatalf("read updated task file: %v", err)
	}
	if !strings.Contains(string(updatedTaskBytes), "**Status:** needs-human") {
		t.Fatalf("TC-195-06 task status was not updated to needs-human:\n%s", string(updatedTaskBytes))
	}
}

// TC-195-07: Negative AGENT_BUILDER_MAX_ATTEMPTS is rejected fail-fast rather
// than coerced to 1.
func TestTC195_07_NegativeMaxAttemptsRejected(t *testing.T) {
	env := map[string]string{
		EnvTaskRoot:         "/tmp/tasks",
		EnvWorktree:         "/tmp/work",
		EnvExecBoxLauncher:  "containment/execution-box/run.sh",
		EnvRunTimeout:       "5s",
		EnvMaxAttempts:      "-1",
		EnvPublishRemote:    "origin",
		"ANTHROPIC_API_KEY": "sk-test-195",
	}

	_, err := ConfigFromEnv(func(key string) string {
		return env[key]
	})
	if !errors.Is(err, agentloop.ErrNegativeMaxAttempts) {
		t.Fatalf("TC-195-07 expected ErrNegativeMaxAttempts, got %v", err)
	}
}
