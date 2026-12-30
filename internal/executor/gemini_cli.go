// Package executor contains concrete implementations of the supervisor.Executor seam.
package executor

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"strings"

	"github.com/tkdtaylor/agent-builder/internal/registry"
	"github.com/tkdtaylor/agent-builder/internal/sandbox"
	"github.com/tkdtaylor/agent-builder/internal/secrets"
	"github.com/tkdtaylor/agent-builder/internal/supervisor"
)

const (
	// GeminiAPIKeyEnv is the environment variable the Gemini CLI reads for auth.
	// The Google Gemini CLI uses GEMINI_API_KEY for authentication.
	GeminiAPIKeyEnv = "GEMINI_API_KEY"
)

var (
	// ErrGeminiSecretNotFound indicates the Gemini API key could not be resolved.
	ErrGeminiSecretNotFound = errors.New("executor: gemini API key not found")
	// ErrGeminiBlankWorktree indicates the worktree path is blank.
	ErrGeminiBlankWorktree = errors.New("executor: blank gemini worktree")
	// ErrGeminiMissingBranch indicates the Gemini CLI did not report a produced branch.
	ErrGeminiMissingBranch = errors.New("executor: gemini CLI did not report produced branch")
)

// geminiCommandCreator is a factory function for exec.Cmd. Tests override this to inject
// a stub subprocess without needing a real gemini binary on PATH.
type geminiCommandCreator func(ctx context.Context, name string, args ...string) *exec.Cmd

// GeminiCLI drives the Gemini CLI subprocess for one target worktree.
// It implements supervisor.Executor.
//
// The auth token is resolved at dispatch time via secrets.SecretSource.NamedProviderToken
// using the SecretRef from the RegistryEntry. The resolved token is injected as
// GEMINI_API_KEY into the subprocess environment (never stored beyond the Run call).
type GeminiCLI struct {
	entry        registry.RegistryEntry
	secretSource secrets.SecretSource
	worktree     string
	cmdFactory   geminiCommandCreator
	runner       sandbox.Runner
}

// Compile-time assertion: GeminiCLI satisfies supervisor.Executor.
var _ supervisor.Executor = (*GeminiCLI)(nil)

// NewGeminiCLI constructs a GeminiCLI adapter from a RegistryEntry and a SecretSource.
// The worktree parameter is the path on disk where the Gemini CLI will operate.
// Auth is resolved at Run time via entry.SecretRef -> secretSource.NamedProviderToken.
func NewGeminiCLI(entry registry.RegistryEntry, secretSource secrets.SecretSource, worktree string) *GeminiCLI {
	return &GeminiCLI{
		entry:        entry,
		secretSource: secretSource,
		worktree:     strings.TrimSpace(worktree),
		cmdFactory:   exec.CommandContext,
	}
}

// SetSandboxRunner configures a sandbox.Runner so Gemini executes inside an
// isolated sandbox invocation rather than directly on the host (task 187).
func (g *GeminiCLI) SetSandboxRunner(runner sandbox.Runner) {
	if g != nil {
		g.runner = runner
	}
}

// WithSandboxRunner attaches runner to g and returns g for fluent wiring.
func (g *GeminiCLI) WithSandboxRunner(runner sandbox.Runner) *GeminiCLI {
	g.SetSandboxRunner(runner)
	return g
}

// Run invokes the Gemini CLI subprocess and returns the branch it produces.
// It resolves the API key at call time via secretSource.NamedProviderToken.
func (g *GeminiCLI) Run(ctx context.Context, task supervisor.Task) (supervisor.Result, error) {
	return g.run(ctx, task)
}

// run is the internal implementation that accepts an explicit context.
func (g *GeminiCLI) run(ctx context.Context, task supervisor.Task) (supervisor.Result, error) {
	if ctx == nil {
		ctx = context.Background()
	}
	if strings.TrimSpace(g.worktree) == "" {
		return supervisor.Result{}, ErrGeminiBlankWorktree
	}

	var apiKey string
	// Branch on SecretRef early: empty means subscription/OAuth mode; non-empty means API-key mode.
	// For API-key mode, resolve the auth token BEFORE creating the subprocess command.
	if g.entry.SecretRef != "" {
		// API-key mode: resolve the auth token at dispatch time - never cache it on the struct.
		var err error
		apiKey, err = g.secretSource.NamedProviderToken(g.entry.SecretRef)
		if err != nil {
			return supervisor.Result{}, fmt.Errorf("%w: SecretRef=%q: %w", ErrGeminiSecretNotFound, g.entry.SecretRef, err)
		}
	}

	prompt := buildGeminiPrompt(task, g.worktree)
	modelID := strings.TrimSpace(g.entry.ModelID)

	var args []string
	if modelID != "" {
		args = append(args, "--model", modelID)
	}
	args = append(args, prompt)

	var stdoutStr string
	if g.runner != nil {
		var envPairs [][2]string
		if g.entry.SecretRef != "" {
			if hasActiveVaultProxy(g.runner) {
				envPairs = append(envPairs, [2]string{GeminiAPIKeyEnv, VaultProxyAuthPlaceholder})
			} else {
				envPairs = append(envPairs, [2]string{GeminiAPIKeyEnv, apiKey})
			}
		}
		if modelID != "" {
			envPairs = append(envPairs, [2]string{"GEMINI_MODEL", modelID})
		}
		unsetKeys := append([]string(nil), sandbox.HostSecretEnvNames...)
		unsetKeys = append(unsetKeys, ClaudeCLIAuthEnv, ClaudeCLIOAuthEnv, CodexAPIKeyEnv)
		if g.entry.SecretRef == "" {
			unsetKeys = append(unsetKeys, GeminiAPIKeyEnv)
		}
		res, exitCode, runErr := sandbox.RunContext(ctx, g.runner, sandbox.Request{
			Command:  sandbox.ShellExecCommand(envPairs, unsetKeys, "gemini", args...),
			Worktree: g.worktree,
		})
		if runErr != nil || exitCode != 0 {
			return supervisor.Result{OK: false}, fmt.Errorf(
				"executor: gemini CLI failed: %w: %s",
				formatSandboxFailure(runErr, exitCode),
				sanitizeGeminiOutput(res.Stdout, res.Stderr, apiKey),
			)
		}
		stdoutStr = res.Stdout
	} else {
		cmd := g.cmdFactory(ctx, "gemini", args...)
		cmd.Dir = g.worktree

		base := cmd.Env
		if base == nil {
			base = os.Environ()
		}

		if g.entry.SecretRef == "" {
			cmd.Env = geminiSubscriptionEnv(base, modelID)
		} else {
			cmd.Env = geminiEnv(base, modelID, apiKey)
		}
		configureHostCmdProcessGroup(cmd)

		var stdout bytes.Buffer
		var stderr bytes.Buffer
		cmd.Stdout = &stdout
		cmd.Stderr = &stderr

		if err := cmd.Run(); err != nil {
			return supervisor.Result{OK: false}, fmt.Errorf(
				"executor: gemini CLI failed: %w: %s",
				err,
				sanitizeGeminiOutput(stdout.String(), stderr.String(), apiKey),
			)
		}
		stdoutStr = stdout.String()
	}

	branch := extractGeminiBranch(stdoutStr)
	if branch == "" {
		return supervisor.Result{OK: false}, ErrGeminiMissingBranch
	}

	return supervisor.Result{Branch: branch, OK: true}, nil
}

// buildGeminiPrompt constructs the task prompt passed to the Gemini CLI.
func buildGeminiPrompt(task supervisor.Task, worktree string) string {
	prompt := fmt.Sprintf(`You are running inside agent-builder as the Gemini CLI executor.

Task ID: %s
Repo: %s
Task spec: %s
Worktree: %s

Read the task spec, implement the requested change in this worktree, run the relevant verification, and leave the produced git branch checked out.
When finished, write the produced branch name as the last line of your output in the format:
BRANCH: <branch-name>
`, task.ID, task.Repo, task.Spec, worktree)

	if task.PriorFailure != "" {
		prompt += fmt.Sprintf("\nYour previous attempt failed the verification gate.\n\n%s\n", task.PriorFailure)
	}

	return prompt
}

// geminiEnv constructs the subprocess environment with the Gemini API key injected
// and ambient host secrets scrubbed.
func geminiEnv(base []string, modelID, apiKey string) []string {
	scrubbed := scrubHostSecretsFromEnv(base, ClaudeCLIAuthEnv, ClaudeCLIOAuthEnv, CodexAPIKeyEnv)
	env := make([]string, 0, len(scrubbed)+2)
	for _, entry := range scrubbed {
		if strings.HasPrefix(entry, GeminiAPIKeyEnv+"=") || strings.HasPrefix(entry, "GEMINI_MODEL=") {
			continue
		}
		env = append(env, entry)
	}
	env = append(env, GeminiAPIKeyEnv+"="+apiKey)
	if strings.TrimSpace(modelID) != "" {
		env = append(env, "GEMINI_MODEL="+strings.TrimSpace(modelID))
	}
	return env
}

// geminiSubscriptionEnv constructs the subprocess environment for subscription/OAuth mode.
func geminiSubscriptionEnv(base []string, modelID string) []string {
	scrubbed := scrubHostSecretsFromEnv(base, ClaudeCLIAuthEnv, ClaudeCLIOAuthEnv, CodexAPIKeyEnv)
	env := make([]string, 0, len(scrubbed)+1)
	for _, entry := range scrubbed {
		if strings.HasPrefix(entry, GeminiAPIKeyEnv+"=") || strings.HasPrefix(entry, "GEMINI_MODEL=") {
			continue
		}
		env = append(env, entry)
	}
	if strings.TrimSpace(modelID) != "" {
		env = append(env, "GEMINI_MODEL="+strings.TrimSpace(modelID))
	}
	return env
}

// extractGeminiBranch parses the branch name from Gemini CLI stdout.
// The Gemini CLI is expected to write "BRANCH: <branch-name>" as the last output line.
func extractGeminiBranch(stdout string) string {
	lines := strings.Split(strings.TrimSpace(stdout), "\n")
	for i := len(lines) - 1; i >= 0; i-- {
		line := strings.TrimSpace(lines[i])
		if strings.HasPrefix(line, "BRANCH:") {
			return strings.TrimSpace(strings.TrimPrefix(line, "BRANCH:"))
		}
	}
	return ""
}

// sanitizeGeminiOutput trims and redacts the API key from combined subprocess output.
func sanitizeGeminiOutput(stdout, stderr, apiKey string) string {
	output := strings.TrimSpace(strings.Join([]string{stdout, stderr}, "\n"))
	if output == "" {
		return "no output"
	}
	if apiKey != "" {
		output = strings.ReplaceAll(output, apiKey, "[REDACTED]")
	}
	return output
}
