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
	// CodexAPIKeyEnv is the environment variable the Codex CLI reads for auth.
	// Codex CLI uses OPENAI_API_KEY for authentication (OpenAI API key).
	CodexAPIKeyEnv = "OPENAI_API_KEY"
)

var (
	// ErrCodexSecretNotFound indicates the Codex API key could not be resolved.
	ErrCodexSecretNotFound = errors.New("executor: codex API key not found")
	// ErrCodexBlankWorktree indicates the worktree path is blank.
	ErrCodexBlankWorktree = errors.New("executor: blank codex worktree")
	// ErrCodexMissingBranch indicates the Codex CLI did not report a produced branch.
	ErrCodexMissingBranch = errors.New("executor: codex CLI did not report produced branch")
)

// commandCreator is a factory function for exec.Cmd. Tests override this to inject
// a stub subprocess without needing a real codex binary on PATH.
type commandCreator func(ctx context.Context, name string, args ...string) *exec.Cmd

// CodexCLI drives the Codex CLI subprocess for one target worktree.
// It implements supervisor.Executor.
//
// The auth token is resolved at dispatch time via secrets.SecretSource.NamedProviderToken
// using the SecretRef from the RegistryEntry. The resolved token is injected as
// OPENAI_API_KEY into the subprocess environment (never stored beyond the Run call).
//
// Unattended --approval-policy never-require is passed ONLY when executing inside
// a configured sandbox.Runner; direct host execution fails closed with
// ErrSandboxRunnerRequired unless an explicit unsandboxed test seam is enabled.
type CodexCLI struct {
	entry            registry.RegistryEntry
	secretSource     secrets.SecretSource
	worktree         string
	cmdFactory       commandCreator
	runner           sandbox.Runner
	allowUnsandboxed bool
}

// Compile-time assertion: CodexCLI satisfies supervisor.Executor.
var _ supervisor.Executor = (*CodexCLI)(nil)

// NewCodexCLI constructs a CodexCLI adapter from a RegistryEntry and a SecretSource.
// The worktree parameter is the path on disk where the Codex CLI will operate.
// Auth is resolved at Run time via entry.SecretRef -> secretSource.NamedProviderToken.
func NewCodexCLI(entry registry.RegistryEntry, secretSource secrets.SecretSource, worktree string) *CodexCLI {
	return &CodexCLI{
		entry:        entry,
		secretSource: secretSource,
		worktree:     strings.TrimSpace(worktree),
	}
}

// SetSandboxRunner configures a sandbox.Runner so Codex executes inside an
// isolated sandbox invocation rather than directly on the host (task 187).
func (c *CodexCLI) SetSandboxRunner(runner sandbox.Runner) {
	if c != nil {
		c.runner = runner
	}
}

// WithSandboxRunner attaches runner to c and returns c for fluent wiring.
func (c *CodexCLI) WithSandboxRunner(runner sandbox.Runner) *CodexCLI {
	c.SetSandboxRunner(runner)
	return c
}

// AllowUnsandboxed opts into the unsandboxed host test seam. When used without a
// sandbox.Runner, --approval-policy never-require is omitted and ambient host
// secrets are scrubbed from the subprocess environment.
func (c *CodexCLI) AllowUnsandboxed() *CodexCLI {
	if c != nil {
		c.allowUnsandboxed = true
	}
	return c
}

// Run invokes the Codex CLI subprocess and returns the branch it produces.
// It resolves the API key at call time via secretSource.NamedProviderToken.
func (c *CodexCLI) Run(ctx context.Context, task supervisor.Task) (supervisor.Result, error) {
	return c.run(ctx, task)
}

// run is the internal implementation that accepts an explicit context.
func (c *CodexCLI) run(ctx context.Context, task supervisor.Task) (supervisor.Result, error) {
	if ctx == nil {
		ctx = context.Background()
	}
	if strings.TrimSpace(c.worktree) == "" {
		return supervisor.Result{}, ErrCodexBlankWorktree
	}

	// Resolve the auth token at dispatch time - never cache it on the struct.
	apiKey, err := c.secretSource.NamedProviderToken(c.entry.SecretRef)
	if err != nil {
		return supervisor.Result{}, fmt.Errorf("%w: SecretRef=%q: %w", ErrCodexSecretNotFound, c.entry.SecretRef, err)
	}

	prompt := buildCodexPrompt(task, c.worktree)
	modelID := strings.TrimSpace(c.entry.ModelID)

	var stdoutStr string
	if c.runner != nil {
		var sandboxArgs []string
		if modelID != "" {
			sandboxArgs = append(sandboxArgs, "--model", modelID)
		}
		sandboxArgs = append(sandboxArgs, "--approval-policy", "never-require", prompt)

		var envPairs [][2]string
		if hasActiveVaultProxy(c.runner) {
			envPairs = append(envPairs, [2]string{CodexAPIKeyEnv, VaultProxyAuthPlaceholder})
		} else {
			envPairs = append(envPairs, [2]string{CodexAPIKeyEnv, apiKey})
		}
		if modelID != "" {
			envPairs = append(envPairs, [2]string{"CODEX_MODEL", modelID})
		}
		unsetKeys := append([]string(nil), sandbox.HostSecretEnvNames...)
		unsetKeys = append(unsetKeys, ClaudeCLIAuthEnv, ClaudeCLIOAuthEnv, GeminiAPIKeyEnv)

		res, exitCode, runErr := sandbox.RunContext(ctx, c.runner, sandbox.Request{
			Command:  sandbox.ShellExecCommand(envPairs, unsetKeys, "codex", sandboxArgs...),
			Worktree: c.worktree,
		})
		if runErr != nil || exitCode != 0 {
			return supervisor.Result{OK: false}, fmt.Errorf(
				"executor: codex CLI failed: %w: %s",
				formatSandboxFailure(runErr, exitCode),
				sanitizeCodexOutput(res.Stdout, res.Stderr, apiKey),
			)
		}
		stdoutStr = res.Stdout
	} else {
		if c.cmdFactory == nil && !c.allowUnsandboxed {
			return supervisor.Result{}, ErrSandboxRunnerRequired
		}
		fn := c.cmdFactory
		if fn == nil {
			fn = exec.CommandContext
		}
		// Unsandboxed execution NEVER passes --approval-policy never-require.
		var args []string
		if modelID != "" {
			args = append(args, "--model", modelID)
		}
		args = append(args, prompt)

		cmd := fn(ctx, "codex", args...)
		cmd.Dir = c.worktree
		base := cmd.Env
		if base == nil {
			base = os.Environ()
		}
		cmd.Env = codexEnv(base, modelID, apiKey)
		configureHostCmdProcessGroup(cmd)

		var stdout bytes.Buffer
		var stderr bytes.Buffer
		cmd.Stdout = &stdout
		cmd.Stderr = &stderr

		if err := cmd.Run(); err != nil {
			return supervisor.Result{OK: false}, fmt.Errorf(
				"executor: codex CLI failed: %w: %s",
				err,
				sanitizeCodexOutput(stdout.String(), stderr.String(), apiKey),
			)
		}
		stdoutStr = stdout.String()
	}

	branch := extractCodexBranch(stdoutStr)
	if branch == "" {
		return supervisor.Result{OK: false}, ErrCodexMissingBranch
	}

	return supervisor.Result{Branch: branch, OK: true}, nil
}

// buildCodexPrompt constructs the task prompt passed to the Codex CLI.
func buildCodexPrompt(task supervisor.Task, worktree string) string {
	prompt := fmt.Sprintf(`You are running inside agent-builder as the Codex CLI executor.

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

// codexEnv constructs the subprocess environment with the Codex API key injected
// and ambient host secrets scrubbed.
func codexEnv(base []string, modelID, apiKey string) []string {
	scrubbed := scrubHostSecretsFromEnv(base, ClaudeCLIAuthEnv, ClaudeCLIOAuthEnv, GeminiAPIKeyEnv)
	env := make([]string, 0, len(scrubbed)+2)
	for _, entry := range scrubbed {
		if strings.HasPrefix(entry, CodexAPIKeyEnv+"=") || strings.HasPrefix(entry, "CODEX_MODEL=") {
			continue
		}
		env = append(env, entry)
	}
	env = append(env, CodexAPIKeyEnv+"="+apiKey)
	if strings.TrimSpace(modelID) != "" {
		env = append(env, "CODEX_MODEL="+strings.TrimSpace(modelID))
	}
	return env
}

// extractCodexBranch parses the branch name from Codex CLI stdout.
// The Codex CLI is expected to write "BRANCH: <branch-name>" as the last output line.
func extractCodexBranch(stdout string) string {
	lines := strings.Split(strings.TrimSpace(stdout), "\n")
	for i := len(lines) - 1; i >= 0; i-- {
		line := strings.TrimSpace(lines[i])
		if strings.HasPrefix(line, "BRANCH:") {
			return strings.TrimSpace(strings.TrimPrefix(line, "BRANCH:"))
		}
	}
	return ""
}

// sanitizeCodexOutput trims and redacts the API key from combined subprocess output.
func sanitizeCodexOutput(stdout, stderr, apiKey string) string {
	output := strings.TrimSpace(strings.Join([]string{stdout, stderr}, "\n"))
	if output == "" {
		return "no output"
	}
	if apiKey != "" {
		output = strings.ReplaceAll(output, apiKey, "[REDACTED]")
	}
	return output
}
