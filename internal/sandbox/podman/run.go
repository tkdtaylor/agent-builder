// Package podman adapts the containment/execution-box/run.sh launcher to the
// repo-owned exec-sandbox run() seam.
package podman

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"time"

	"github.com/tkdtaylor/agent-builder/internal/sandbox"
)

const (
	launcherPath = "containment/execution-box/run.sh"
)

var (
	ErrInvalidWorktree = errors.New("podman: invalid worktree")
)

// Runner invokes the execution-box launcher behind the sandbox.Runner interface.
type Runner struct {
	launcherPath string
}

var _ sandbox.Runner = (*Runner)(nil)

// New constructs a podman-backed Runner with the standard launcher path.
func New() *Runner {
	return &Runner{
		launcherPath: resolveLauncherPath(launcherPath),
	}
}

// NewWithLauncher constructs a podman-backed Runner with a custom launcher path.
// Relative paths are resolved against the process working directory so running
// with cmd.Dir set to an external target worktree never fails with ENOENT.
func NewWithLauncher(path string) *Runner {
	return &Runner{
		launcherPath: resolveLauncherPath(path),
	}
}

func resolveLauncherPath(path string) string {
	trimmed := strings.TrimSpace(path)
	if trimmed == "" || filepath.IsAbs(trimmed) {
		return trimmed
	}
	if abs, err := filepath.Abs(trimmed); err == nil {
		if strings.ContainsRune(trimmed, filepath.Separator) {
			if _, statErr := os.Stat(abs); statErr == nil {
				return abs
			}
			if filepath.Clean(trimmed) == filepath.Clean(launcherPath) {
				if repoLauncher := findRepoLauncher(trimmed); repoLauncher != "" {
					return repoLauncher
				}
			}
			return abs
		}
		if _, statErr := os.Stat(abs); statErr == nil {
			return abs
		}
		if lp, lpErr := exec.LookPath(trimmed); lpErr == nil {
			if lpAbs, absErr := filepath.Abs(lp); absErr == nil {
				return lpAbs
			}
			return lp
		}
		return abs
	}
	return trimmed
}

func findRepoLauncher(rel string) string {
	cwd, err := os.Getwd()
	if err != nil {
		return ""
	}
	dir := cwd
	for i := 0; i < 10; i++ {
		candidate := filepath.Join(dir, rel)
		if info, statErr := os.Stat(candidate); statErr == nil && !info.IsDir() {
			return candidate
		}
		parent := filepath.Dir(dir)
		if parent == dir {
			break
		}
		dir = parent
	}
	return ""
}

// Run executes req.Command through the execution-box launcher.
func (r *Runner) Run(req sandbox.Request) (sandbox.Result, int, error) {
	return r.RunContext(context.Background(), req)
}

// RunContext executes req.Command through the execution-box launcher while
// observing parentCtx cancellation in addition to req.Limits.WallClockTimeout.
func (r *Runner) RunContext(parentCtx context.Context, req sandbox.Request) (sandbox.Result, int, error) {
	if parentCtx == nil {
		parentCtx = context.Background()
	}
	if err := parentCtx.Err(); err != nil {
		return sandbox.Result{}, -1, err
	}
	if err := sandbox.ValidateRequest(req); err != nil {
		return sandbox.Result{}, 0, err
	}

	worktree, err := validateWorktree(req.Worktree)
	if err != nil {
		return sandbox.Result{}, 0, err
	}

	// Always write an explicit temporary egress allowlist file so an empty
	// EgressAllowlist enforces total egress deny rather than falling back to
	// run.sh's default allowlist file.
	allowlistPath, err := createEgressAllowlist(req.Limits.EgressAllowlist)
	if err != nil {
		return sandbox.Result{}, 0, err
	}
	defer func() {
		_ = os.Remove(allowlistPath)
	}()

	// Build the launcher invocation.
	args := []string{
		"--worktree", worktree,
		"--egress-allowlist", allowlistPath,
	}

	// Add resource limit environment variables.
	env := os.Environ()
	if req.Limits.CPUCount > 0 {
		env = append(env, fmt.Sprintf("EXEC_BOX_CPUS=%d", req.Limits.CPUCount))
	}
	if req.Limits.MemoryBytes > 0 {
		// Convert bytes to human-readable format for Podman.
		env = append(env, fmt.Sprintf("EXEC_BOX_MEMORY=%s", bytesToMemoryString(req.Limits.MemoryBytes)))
	}
	if req.Limits.PidsLimit > 0 {
		env = append(env, fmt.Sprintf("EXEC_BOX_PIDS_LIMIT=%d", req.Limits.PidsLimit))
	}

	// Add command separator and the command itself.
	args = append(args, "--")
	args = append(args, req.Command...)

	ctx := parentCtx
	cancel := func() {}
	if req.Limits.WallClockTimeout > 0 {
		ctx, cancel = context.WithTimeout(parentCtx, req.Limits.WallClockTimeout)
	}
	defer cancel()

	launcher := resolveLauncherPath(r.launcherPath)
	cmd := exec.CommandContext(ctx, launcher, args...)
	cmd.Dir = worktree
	cmd.Env = env

	// Place the launcher in its own process group so signals reach both the
	// launcher shell and its child processes.
	cmd.SysProcAttr = &syscall.SysProcAttr{
		Setpgid: true,
	}

	// Send SIGTERM to the launcher process group on timeout without reading
	// cmd.ProcessState (which races cmd.Wait), then escalate to SIGKILL only
	// if the launcher's EXIT trap hangs past the grace window.
	grace := 2 * time.Second
	if req.Limits.WallClockTimeout > 0 && req.Limits.WallClockTimeout < 2*time.Second {
		grace = 500 * time.Millisecond
	}
	runDone := make(chan struct{})
	cmd.WaitDelay = grace
	cmd.Cancel = func() error {
		if cmd.Process == nil {
			return nil
		}
		pid := cmd.Process.Pid
		go func() {
			timer := time.NewTimer(grace)
			defer timer.Stop()
			select {
			case <-runDone:
			case <-timer.C:
				_ = syscall.Kill(-pid, syscall.SIGKILL)
			}
		}()
		killErr := syscall.Kill(-pid, syscall.SIGTERM)
		if errors.Is(killErr, syscall.ESRCH) {
			return os.ErrProcessDone
		}
		return killErr
	}

	var stdout bytes.Buffer
	var stderr bytes.Buffer
	cmd.Stdout = &stdout
	cmd.Stderr = &stderr

	start := time.Now()
	err = cmd.Run()
	if ctx.Err() != nil && cmd.Process != nil {
		_ = syscall.Kill(-cmd.Process.Pid, syscall.SIGKILL)
	}
	close(runDone)
	duration := time.Since(start)

	result := sandbox.Result{
		Stdout:   stdout.String(),
		Stderr:   stderr.String(),
		Duration: duration,
	}

	if ctxErr := ctx.Err(); ctxErr != nil {
		return result, -1, ctxErr
	}
	if err == nil {
		return result, 0, nil
	}

	var exitErr *exec.ExitError
	if errors.As(err, &exitErr) {
		return result, exitErr.ExitCode(), nil
	}
	return result, 0, fmt.Errorf("podman: invoke %s: %w", launcher, err)
}

func validateWorktree(worktree string) (string, error) {
	if strings.TrimSpace(worktree) == "" {
		return "", ErrInvalidWorktree
	}
	abs, err := filepath.Abs(worktree)
	if err != nil {
		return "", fmt.Errorf("%w: %v", ErrInvalidWorktree, err)
	}
	info, err := os.Stat(abs)
	if err != nil {
		return "", fmt.Errorf("%w: %v", ErrInvalidWorktree, err)
	}
	if !info.IsDir() {
		return "", fmt.Errorf("%w: not a directory: %s", ErrInvalidWorktree, abs)
	}
	return abs, nil
}

// createEgressAllowlist creates a temporary file containing the egress allowlist entries.
// Each non-empty entry is formatted as "host:port # justification comment".
// When entries is empty, an empty file is written so run.sh enforces total deny.
// Entries containing '\n' or '\r' are rejected to prevent line injection.
func createEgressAllowlist(entries []string) (string, error) {
	for _, entry := range entries {
		if strings.ContainsAny(entry, "\n\r") {
			return "", fmt.Errorf("podman: invalid egress allowlist entry containing newline: %q", entry)
		}
	}

	tempFile, err := os.CreateTemp("", "agent-builder-egress-*.allowlist")
	if err != nil {
		return "", fmt.Errorf("podman: create allowlist temp file: %w", err)
	}
	defer func() {
		_ = tempFile.Close()
	}()

	for _, entry := range entries {
		trimmed := strings.TrimSpace(entry)
		if trimmed == "" {
			continue
		}
		line := trimmed
		if !strings.Contains(line, "#") {
			line = line + " # agent-builder egress allowlist entry"
		}
		if _, err := tempFile.WriteString(line + "\n"); err != nil {
			_ = os.Remove(tempFile.Name())
			return "", fmt.Errorf("podman: write allowlist entry: %w", err)
		}
	}

	return tempFile.Name(), nil
}

// bytesToMemoryString converts bytes to a human-readable memory string for Podman.
func bytesToMemoryString(bytes int64) string {
	if bytes == 0 {
		return "0"
	}

	units := []struct {
		name  string
		bytes int64
	}{
		{"g", 1024 * 1024 * 1024},
		{"m", 1024 * 1024},
		{"k", 1024},
	}

	for _, unit := range units {
		if bytes%unit.bytes == 0 {
			return strconv.FormatInt(bytes/unit.bytes, 10) + unit.name
		}
	}

	return strconv.FormatInt(bytes, 10)
}
