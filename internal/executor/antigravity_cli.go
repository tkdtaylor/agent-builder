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
	"syscall"
	"time"

	"github.com/tkdtaylor/agent-builder/internal/registry"
	"github.com/tkdtaylor/agent-builder/internal/sandbox"
	"github.com/tkdtaylor/agent-builder/internal/secrets"
	"github.com/tkdtaylor/agent-builder/internal/supervisor"
)

var (
	// ErrAntigravityBlankWorktree indicates the worktree path is blank.
	ErrAntigravityBlankWorktree = errors.New("executor: blank antigravity worktree")
	// ErrAntigravityNoChanges indicates the worktree has no changes to commit.
	ErrAntigravityNoChanges = errors.New("executor: agy produced no changes to commit")
)

// antigravityCommandCreator is a factory function for exec.Cmd. Tests override this to inject
// a stub subprocess without needing a real agy binary on PATH.
type antigravityCommandCreator func(ctx context.Context, name string, args ...string) *exec.Cmd

// AntigravityCLI drives the Antigravity (`agy`) CLI subprocess for one target worktree.
// It implements supervisor.Executor.
//
// Antigravity uses subscription/OAuth authentication via its own keyring (~/.antigravity),
// similar to task 132 (Gemini subscription mode). No API key is injected; the resolver
// is not consulted. The SecretRef must be empty ("") for subscription entries.
//
// Isolation is provided by the outer sandbox.Runner perimeter; --dangerously-skip-permissions
// is passed ONLY when executing inside a configured sandbox.Runner. Direct host execution
// without a sandbox.Runner fails closed with ErrSandboxRunnerRequired (and any explicit
// unsandboxed test seam omits --dangerously-skip-permissions and scrubs host secrets).
type AntigravityCLI struct {
	entry            registry.RegistryEntry
	worktree         string
	cmdFactory       antigravityCommandCreator
	runner           sandbox.Runner
	allowUnsandboxed bool
}

// Compile-time assertion: AntigravityCLI satisfies supervisor.Executor.
var _ supervisor.Executor = (*AntigravityCLI)(nil)

// NewAntigravityCLI constructs an AntigravityCLI adapter from a RegistryEntry and a worktree.
// The entry must have SecretRef == "" (subscription mode); no secrets are resolved at Run time.
func NewAntigravityCLI(entry registry.RegistryEntry, _ secrets.SecretSource, worktree string) *AntigravityCLI {
	return &AntigravityCLI{
		entry:    entry,
		worktree: strings.TrimSpace(worktree),
	}
}

// SetSandboxRunner configures a sandbox.Runner so Antigravity executes inside an
// isolated sandbox invocation rather than directly on the host (task 187).
func (a *AntigravityCLI) SetSandboxRunner(runner sandbox.Runner) {
	if a != nil {
		a.runner = runner
	}
}

// WithSandboxRunner attaches runner to a and returns a for fluent wiring.
func (a *AntigravityCLI) WithSandboxRunner(runner sandbox.Runner) *AntigravityCLI {
	a.SetSandboxRunner(runner)
	return a
}

// AllowUnsandboxed opts into the unsandboxed host test seam. When used without a
// sandbox.Runner, --dangerously-skip-permissions is omitted and ambient host
// secrets are scrubbed from the subprocess environment.
func (a *AntigravityCLI) AllowUnsandboxed() *AntigravityCLI {
	if a != nil {
		a.allowUnsandboxed = true
	}
	return a
}

// Run invokes the Antigravity CLI subprocess and returns the branch it produces.
// Subscription mode: no API key resolution; inherits env and keyring from ~/.antigravity.
func (a *AntigravityCLI) Run(ctx context.Context, task supervisor.Task) (supervisor.Result, error) {
	return a.run(ctx, task)
}

// run is the internal implementation that accepts an explicit context.
func (a *AntigravityCLI) run(ctx context.Context, task supervisor.Task) (supervisor.Result, error) {
	if ctx == nil {
		ctx = context.Background()
	}
	if strings.TrimSpace(a.worktree) == "" {
		return supervisor.Result{}, ErrAntigravityBlankWorktree
	}

	prompt := buildAntigravityPrompt(task, a.worktree)
	modelID := strings.TrimSpace(a.entry.ModelID)

	args := []string{"--print", prompt}
	if modelID != "" {
		args = append(args, "--model", modelID)
	}
	args = append(args, "--add-dir", a.worktree)

	var stdoutStr string
	if a.runner != nil {
		// --dangerously-skip-permissions is safe ONLY inside the outer sandbox perimeter.
		sandboxArgs := append(append([]string(nil), args...), "--dangerously-skip-permissions")
		unsetKeys := append([]string(nil), sandbox.HostSecretEnvNames...)
		unsetKeys = append(unsetKeys, ClaudeCLIAuthEnv, ClaudeCLIOAuthEnv, CodexAPIKeyEnv, GeminiAPIKeyEnv)
		res, exitCode, runErr := sandbox.RunContext(ctx, a.runner, sandbox.Request{
			Command:  sandbox.ShellExecCommand(nil, unsetKeys, "agy", sandboxArgs...),
			Worktree: a.worktree,
		})
		if runErr != nil || exitCode != 0 {
			return supervisor.Result{OK: false}, fmt.Errorf(
				"executor: antigravity CLI failed: %w: %s",
				formatSandboxFailure(runErr, exitCode),
				sanitizeAntigravityOutput(res.Stdout, res.Stderr),
			)
		}
		stdoutStr = res.Stdout
	} else {
		if a.cmdFactory == nil && !a.allowUnsandboxed {
			return supervisor.Result{}, ErrSandboxRunnerRequired
		}
		fn := a.cmdFactory
		if fn == nil {
			fn = exec.CommandContext
		}
		// Unsandboxed execution NEVER passes --dangerously-skip-permissions.
		cmd := fn(ctx, "agy", args...)
		cmd.Dir = a.worktree

		base := cmd.Env
		if base == nil {
			base = os.Environ()
		}
		cmd.Env = scrubHostSecretsFromEnv(base, ClaudeCLIAuthEnv, ClaudeCLIOAuthEnv, CodexAPIKeyEnv, GeminiAPIKeyEnv)
		configureHostCmdProcessGroup(cmd)

		var stdout bytes.Buffer
		var stderr bytes.Buffer
		cmd.Stdout = &stdout
		cmd.Stderr = &stderr

		if err := cmd.Run(); err != nil {
			return supervisor.Result{OK: false}, fmt.Errorf(
				"executor: antigravity CLI failed: %w: %s",
				err,
				sanitizeAntigravityOutput(stdout.String(), stderr.String()),
			)
		}
		stdoutStr = stdout.String()
	}

	// Resolve the branch name: prefer agy's BRANCH: line, else fall back to task/<id>.
	branch := extractAntigravityBranch(stdoutStr)
	if branch == "" {
		branch = "task/" + task.ID
	}

	// Check if there are any changes to commit. Git add -A succeeds even on no changes,
	// so we verify by attempting to commit and detecting the "nothing to commit" error.
	if err := a.commitWorktree(ctx, branch, task.ID); err != nil {
		if errors.Is(err, errWorktreeNoChanges) {
			return supervisor.Result{OK: false}, ErrAntigravityNoChanges
		}
		return supervisor.Result{OK: false}, err
	}

	return supervisor.Result{Branch: branch, OK: true}, nil
}

// buildAntigravityPrompt constructs the task prompt passed to the Antigravity CLI.
func buildAntigravityPrompt(task supervisor.Task, worktree string) string {
	prompt := fmt.Sprintf(`You are running inside agent-builder as the Antigravity CLI executor.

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

// extractAntigravityBranch parses the branch name from Antigravity CLI stdout.
// The agy CLI is expected to write "BRANCH: <branch-name>" as the last output line.
func extractAntigravityBranch(stdout string) string {
	lines := strings.Split(strings.TrimSpace(stdout), "\n")
	for i := len(lines) - 1; i >= 0; i-- {
		line := strings.TrimSpace(lines[i])
		if strings.HasPrefix(line, "BRANCH:") {
			return strings.TrimSpace(strings.TrimPrefix(line, "BRANCH:"))
		}
	}
	return ""
}

// sanitizeAntigravityOutput trims and returns the combined subprocess output.
// Subscription mode has no API key to redact (agy uses ~/.antigravity keyring),
// so sanitization is a safe no-op.
func sanitizeAntigravityOutput(stdout, stderr string) string {
	output := strings.TrimSpace(strings.Join([]string{stdout, stderr}, "\n"))
	if output == "" {
		return "no output"
	}
	return output
}

// errWorktreeNoChanges is a sentinel error indicating that the worktree had no
// changes to commit (git reported "nothing to commit").
var errWorktreeNoChanges = errors.New("executor: worktree has no changes to commit")

// commitWorktree creates (or resets) the produced branch at the worktree's current
// state and commits all changes onto it. The executor owns this step to ensure the
// published branch deterministically contains agy's edits. Identity is set per-command
// so the commit succeeds even on a repo without a configured user.
func (a *AntigravityCLI) commitWorktree(ctx context.Context, branch, taskID string) error {
	worktree := a.worktree
	env := scrubbedGitEnv()
	runGit := func(args ...string) ([]byte, error) {
		cmd := exec.CommandContext(ctx, "git", args...)
		cmd.Dir = worktree
		cmd.Env = env
		cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
		cmd.Cancel = func() error {
			if cmd.Process == nil {
				return nil
			}
			return syscall.Kill(-cmd.Process.Pid, syscall.SIGKILL)
		}
		cmd.WaitDelay = 200 * time.Millisecond
		out, err := cmd.CombinedOutput()
		if ctx.Err() != nil && cmd.Process != nil {
			_ = syscall.Kill(-cmd.Process.Pid, syscall.SIGKILL)
		}
		return out, err
	}

	if out, err := runGit("add", "-A"); err != nil {
		return fmt.Errorf("commit worktree (git add): %w: %s", err, strings.TrimSpace(string(out)))
	}

	out, err := runGit("status", "--porcelain")
	if err != nil {
		return fmt.Errorf("commit worktree (git status): %w: %s", err, strings.TrimSpace(string(out)))
	}
	if strings.TrimSpace(string(out)) == "" {
		return errWorktreeNoChanges
	}

	steps := [][]string{
		{"checkout", "-B", branch},
		{
			"-c", "user.name=agent-builder",
			"-c", "user.email=agent-builder@local",
			"commit", "-m", fmt.Sprintf("agent-builder: complete task %s", taskID),
		},
	}
	for _, args := range steps {
		out, err := runGit(args...)
		if err != nil {
			return fmt.Errorf("commit worktree (git %s): %w: %s", strings.Join(args, " "), err, strings.TrimSpace(string(out)))
		}
	}
	return nil
}
