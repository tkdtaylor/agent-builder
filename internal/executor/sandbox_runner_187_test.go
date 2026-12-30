package executor

import (
	"context"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/tkdtaylor/agent-builder/internal/registry"
	"github.com/tkdtaylor/agent-builder/internal/supervisor"
)

// TC-187-02: Unsandboxed AntigravityCLI and CodexCLI refuse direct host
// execution by default, and when an explicit unsandboxed test seam is enabled
// they omit permission-bypass flags (--dangerously-skip-permissions and
// --approval-policy never-require), scrub ambient host secrets, and omit
// "--model", "" when ModelID is blank.
func TestTC187_02_UnsandboxedAntigravityAndCodexFailClosedOmitBypassFlagsAndScrubEnv(t *testing.T) {
	t.Setenv("AGENT_BUILDER_TELEGRAM_BOT_TOKEN", "secret-tg")
	t.Setenv("GITHUB_TOKEN", "secret-gh")
	t.Setenv("AGENT_BUILDER_GITHUB_TOKEN", "secret-ab-gh")

	task := supervisor.Task{
		ID:   "187",
		Repo: "agent-builder",
		Spec: "docs/tasks/backlog/187-sandboxed-per-command-execution.md",
	}

	t.Run("default_without_runner_fails_closed", func(t *testing.T) {
		agyWorktree := t.TempDir()
		initGitRepo(t, agyWorktree)
		agyEntry := registry.RegistryEntry{
			ID:        "agy-sub",
			Harness:   registry.HarnessAntigravityCLI,
			ModelID:   "gemini-2.5-pro",
			SecretRef: "",
		}
		agyCLI := NewAntigravityCLI(agyEntry, &fakeAntigravitySecretSource{}, agyWorktree)
		if _, err := agyCLI.Run(context.Background(), task); !errors.Is(err, ErrSandboxRunnerRequired) {
			t.Fatalf("TC-187-02 AntigravityCLI.Run without runner err = %v, want ErrSandboxRunnerRequired", err)
		}

		codexWorktree := t.TempDir()
		codexEntry := registry.RegistryEntry{
			ID:        "codex-cloud",
			Harness:   registry.HarnessCodexCLI,
			ModelID:   "gpt-4o",
			SecretRef: "codex-key",
		}
		codexSrc := &fakeCodexSecretSource{namedTokens: map[string]string{"codex-key": "sk-codex-187"}}
		codexCLI := NewCodexCLI(codexEntry, codexSrc, codexWorktree)
		if _, err := codexCLI.Run(context.Background(), task); !errors.Is(err, ErrSandboxRunnerRequired) {
			t.Fatalf("TC-187-02 CodexCLI.Run without runner err = %v, want ErrSandboxRunnerRequired", err)
		}
	})

	t.Run("unsandboxed_seam_omits_bypass_flags_blank_model_and_scrubs_secrets", func(t *testing.T) {
		// AntigravityCLI with blank ModelID and explicit AllowUnsandboxed seam.
		agyWorktree := t.TempDir()
		initGitRepo(t, agyWorktree)
		agyEntry := registry.RegistryEntry{
			ID:        "agy-blank-model",
			Harness:   registry.HarnessAntigravityCLI,
			ModelID:   "",
			SecretRef: "",
		}
		var capturedAgyArgs []string
		var capturedAgyCmd *exec.Cmd
		agyCLI := NewAntigravityCLI(agyEntry, &fakeAntigravitySecretSource{}, agyWorktree).AllowUnsandboxed()
		agyCLI.cmdFactory = func(ctx context.Context, name string, args ...string) *exec.Cmd {
			capturedAgyArgs = append([]string(nil), args...)
			_ = os.WriteFile(filepath.Join(agyWorktree, "edit.txt"), []byte("ok\n"), 0o644)
			cmd := exec.CommandContext(ctx, os.Args[0])
			cmd.Env = append(os.Environ(),
				"CODEX_HELPER_STDOUT=BRANCH: task/187-agy\n",
				"CODEX_HELPER_EXIT=0",
				"GO_WANT_HELPER_PROCESS=1",
			)
			capturedAgyCmd = cmd
			return cmd
		}

		res, err := agyCLI.Run(context.Background(), task)
		if err != nil || !res.OK {
			t.Fatalf("TC-187-02 AntigravityCLI unsandboxed seam Run() = (%+v, %v), want OK", res, err)
		}
		for _, a := range capturedAgyArgs {
			if a == "--dangerously-skip-permissions" {
				t.Fatalf("TC-187-02 unsandboxed AntigravityCLI passed --dangerously-skip-permissions: %v", capturedAgyArgs)
			}
			if a == "--model" {
				t.Fatalf("TC-187-02 AntigravityCLI with blank ModelID passed --model: %v", capturedAgyArgs)
			}
		}
		assertEnvScrubbed187(t, "AntigravityCLI", capturedAgyCmd.Env)

		// CodexCLI with blank ModelID and explicit AllowUnsandboxed seam.
		codexWorktree := t.TempDir()
		codexEntry := registry.RegistryEntry{
			ID:        "codex-blank-model",
			Harness:   registry.HarnessCodexCLI,
			ModelID:   "",
			SecretRef: "codex-key",
		}
		codexSrc := &fakeCodexSecretSource{namedTokens: map[string]string{"codex-key": "sk-codex-187"}}
		var capturedCodexArgs []string
		var capturedCodexCmd *exec.Cmd
		codexCLI := NewCodexCLI(codexEntry, codexSrc, codexWorktree).AllowUnsandboxed()
		codexCLI.cmdFactory = func(ctx context.Context, name string, args ...string) *exec.Cmd {
			capturedCodexArgs = append([]string(nil), args...)
			cmd := exec.CommandContext(ctx, os.Args[0])
			cmd.Env = append(os.Environ(),
				"CODEX_HELPER_STDOUT=BRANCH: task/187-codex\n",
				"CODEX_HELPER_EXIT=0",
				"GO_WANT_HELPER_PROCESS=1",
			)
			capturedCodexCmd = cmd
			return cmd
		}

		codexRes, err := codexCLI.Run(context.Background(), task)
		if err != nil || !codexRes.OK {
			t.Fatalf("TC-187-02 CodexCLI unsandboxed seam Run() = (%+v, %v), want OK", codexRes, err)
		}
		for _, a := range capturedCodexArgs {
			if a == "--approval-policy" || a == "never-require" {
				t.Fatalf("TC-187-02 unsandboxed CodexCLI passed approval bypass flag: %v", capturedCodexArgs)
			}
			if a == "--model" {
				t.Fatalf("TC-187-02 CodexCLI with blank ModelID passed --model: %v", capturedCodexArgs)
			}
		}
		assertEnvScrubbed187(t, "CodexCLI", capturedCodexCmd.Env)
	})
}

func assertEnvScrubbed187(t *testing.T, label string, env []string) {
	t.Helper()
	for _, entry := range env {
		if strings.HasPrefix(entry, "AGENT_BUILDER_TELEGRAM_BOT_TOKEN=") ||
			strings.HasPrefix(entry, "GITHUB_TOKEN=") ||
			strings.HasPrefix(entry, "AGENT_BUILDER_GITHUB_TOKEN=") {
			t.Fatalf("TC-187-02 %s leaked ambient host secret in env: %q", label, entry)
		}
	}
}
