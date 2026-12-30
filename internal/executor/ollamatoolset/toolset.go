// Package ollamatoolset provides a concrete tool dispatcher for the Ollama agentic loop.
// It implements path confinement to the worktree and enforces a command allowlist for run_command.
//
// Security (load-bearing):
//   - All path-accepting tools confine paths to the worktree:
//   - Reject absolute paths before path construction
//   - Reject symlinks (os.Lstat check before any FS operation)
//   - Confine via filepath.Join + realpath of parent + prefix check
//   - run_command enforces an explicit allowlist before any subprocess construction
//   - run_command rejects dangerous arguments (-C, -c for git; -C for go) to prevent
//     argument-level escape from CWD confinement
//   - run_command sets a minimal explicit environment to prevent secret leakage
//   - All path confinement checks must pass before any OS call is made
package ollamatoolset

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"syscall"
	"time"

	"github.com/tkdtaylor/agent-builder/internal/executor/ollamaclient"
	"github.com/tkdtaylor/agent-builder/internal/sandbox"
)

// ToolSet is the concrete tool dispatcher for the Ollama agentic loop.
type ToolSet struct {
	worktree    string
	worktreeAbs string
	runner      sandbox.Runner
}

// NewToolSet creates a new tool set for the given worktree directory.
// It returns an error if the worktree directory cannot be resolved.
func NewToolSet(worktree string) (*ToolSet, error) {
	abs, err := filepath.Abs(worktree)
	if err != nil {
		return nil, fmt.Errorf("failed to resolve worktree path: %w", err)
	}

	// Ensure the directory exists before canonicalizing symlinks.
	info, err := os.Stat(abs)
	if err != nil {
		return nil, fmt.Errorf("worktree directory does not exist: %w", err)
	}
	if !info.IsDir() {
		return nil, fmt.Errorf("worktree path is not a directory: %q", abs)
	}

	realAbs, err := filepath.EvalSymlinks(abs)
	if err != nil {
		return nil, fmt.Errorf("failed to resolve worktree symlinks: %w", err)
	}

	return &ToolSet{
		worktree:    worktree,
		worktreeAbs: filepath.Clean(realAbs),
	}, nil
}

// SetSandboxRunner attaches a sandbox.Runner so allowlisted run_command calls
// execute inside isolated sandbox invocations rather than directly on the host.
func (s *ToolSet) SetSandboxRunner(runner sandbox.Runner) {
	if s != nil {
		s.runner = runner
	}
}

// WithSandboxRunner attaches runner to s and returns s for fluent wiring.
func (s *ToolSet) WithSandboxRunner(runner sandbox.Runner) *ToolSet {
	s.SetSandboxRunner(runner)
	return s
}

// Dispatch routes a tool call by name to the correct handler.
// argsJSON is the raw JSON string from ToolCallFunction.Arguments.
// Returns a non-empty result string on success, or a non-nil error.
func (s *ToolSet) Dispatch(ctx context.Context, toolName string, argsJSON string) (string, error) {
	if ctx == nil {
		ctx = context.Background()
	}
	if err := ctx.Err(); err != nil {
		return "", err
	}
	switch toolName {
	case "write_file":
		return s.writeFile(argsJSON)
	case "read_file":
		return s.readFile(argsJSON)
	case "list_dir":
		return s.listDir(argsJSON)
	case "run_command":
		return s.runCommand(ctx, argsJSON)
	case "finish_branch":
		return s.finishBranch(argsJSON)
	default:
		return "", fmt.Errorf("unknown tool: %s", toolName)
	}
}

// writeFile writes content to a file at the given path (relative to the worktree).
// It creates parent directories as needed.
func (s *ToolSet) writeFile(argsJSON string) (string, error) {
	var args struct {
		Path    string `json:"path"`
		Content string `json:"content"`
	}

	if err := json.Unmarshal([]byte(argsJSON), &args); err != nil {
		return "", fmt.Errorf("failed to parse write_file arguments: %w", err)
	}

	// Path confinement check: must occur BEFORE any filesystem mutation (including MkdirAll).
	finalPath, err := s.checkPathConfinement(args.Path)
	if err != nil {
		return "", err
	}

	// Create parent directories only after every existing ancestor has been verified
	// symlink-free and confined to worktreeAbs.
	dir := filepath.Dir(finalPath)
	if err := os.MkdirAll(dir, 0755); err != nil {
		return "", fmt.Errorf("failed to create parent directories: %w", err)
	}

	// Verify the parent directory is still confined (post-MkdirAll re-check).
	realParent, err := filepath.EvalSymlinks(dir)
	if err != nil {
		return "", fmt.Errorf("failed to resolve parent directory: %w", err)
	}
	if !s.isPathConfined(filepath.Clean(realParent)) {
		return "", fmt.Errorf("parent directory escaped worktree confinement: %q not under %q", realParent, s.worktreeAbs)
	}

	// Write the file
	if err := os.WriteFile(finalPath, []byte(args.Content), 0644); err != nil {
		return "", fmt.Errorf("failed to write file: %w", err)
	}

	return fmt.Sprintf("wrote file %s", args.Path), nil
}

// readFile reads and returns the content of a file at the given path (relative to the worktree).
func (s *ToolSet) readFile(argsJSON string) (string, error) {
	var args struct {
		Path string `json:"path"`
	}

	if err := json.Unmarshal([]byte(argsJSON), &args); err != nil {
		return "", fmt.Errorf("failed to parse read_file arguments: %w", err)
	}

	// Path confinement check: must occur BEFORE any filesystem operation
	finalPath, err := s.checkPathConfinement(args.Path)
	if err != nil {
		return "", err
	}

	content, err := os.ReadFile(finalPath)
	if err != nil {
		return "", fmt.Errorf("failed to read file: %w", err)
	}

	return string(content), nil
}

// listDir lists the entries in a directory at the given path (relative to the worktree).
func (s *ToolSet) listDir(argsJSON string) (string, error) {
	var args struct {
		Path string `json:"path"`
	}

	if err := json.Unmarshal([]byte(argsJSON), &args); err != nil {
		return "", fmt.Errorf("failed to parse list_dir arguments: %w", err)
	}

	// Path confinement check: must occur BEFORE any filesystem operation
	finalPath, err := s.checkPathConfinement(args.Path)
	if err != nil {
		return "", err
	}

	entries, err := os.ReadDir(finalPath)
	if err != nil {
		return "", fmt.Errorf("failed to read directory: %w", err)
	}

	// Build a list of entry names
	names := make([]string, len(entries))
	for i, entry := range entries {
		names[i] = entry.Name()
	}

	// Return as a JSON array string for the model
	result, err := json.Marshal(names)
	if err != nil {
		return "", fmt.Errorf("failed to marshal directory listing: %w", err)
	}

	return string(result), nil
}

// runCommand executes an allowed command in the worktree.
// The command name must be in the allowlist before any subprocess construction.
// Dangerous arguments are rejected per-command to prevent escape via -C, -c, etc.
func (s *ToolSet) runCommand(ctx context.Context, argsJSON string) (string, error) {
	if ctx == nil {
		ctx = context.Background()
	}
	if err := ctx.Err(); err != nil {
		return "", err
	}

	var args struct {
		Command string   `json:"command"`
		Args    []string `json:"args"`
	}

	if err := json.Unmarshal([]byte(argsJSON), &args); err != nil {
		return "", fmt.Errorf("failed to parse run_command arguments: %w", err)
	}

	// CRITICAL: Allowlist check is the first statement after decoding arguments.
	// This must fire before any path resolution or subprocess/sandbox invocation.
	if !isAllowedCommand(args.Command) {
		return "", fmt.Errorf("command %q is not allowed (allowlist: git, go, gofmt, golangci-lint)", args.Command)
	}

	// SEC-104-02 / REQ-187-03: Reject dangerous subcommands and flags before execution.
	if err := s.checkCommandArgs(args.Command, args.Args); err != nil {
		return "", err
	}

	if s.runner != nil {
		envPairs := [][2]string{
			{"GIT_CONFIG_NOSYSTEM", "1"},
			{"GIT_CONFIG_GLOBAL", "/dev/null"},
		}
		res, exitCode, err := sandbox.RunContext(ctx, s.runner, sandbox.Request{
			Command:  sandbox.ShellExecCommand(envPairs, sandbox.HostSecretEnvNames, args.Command, args.Args...),
			Worktree: s.worktreeAbs,
		})
		combined := res.Stdout
		if res.Stderr != "" {
			if combined != "" && !strings.HasSuffix(combined, "\n") {
				combined += "\n"
			}
			combined += res.Stderr
		}
		if err != nil {
			return "", fmt.Errorf("command failed: %w; output: %s", err, combined)
		}
		if exitCode != 0 {
			return "", fmt.Errorf("command failed: exit status %d; output: %s", exitCode, combined)
		}
		return combined, nil
	}

	// SEC-104-03: Set minimal explicit environment and process-group teardown on host fallback.
	cmd := exec.CommandContext(ctx, args.Command, args.Args...)
	cmd.Dir = s.worktreeAbs
	cmd.Env = s.minimalEnv()
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	cmd.Cancel = func() error {
		if cmd.Process == nil {
			return nil
		}
		return syscall.Kill(-cmd.Process.Pid, syscall.SIGKILL)
	}
	cmd.WaitDelay = 200 * time.Millisecond

	output, err := cmd.CombinedOutput()
	if ctx.Err() != nil && cmd.Process != nil {
		_ = syscall.Kill(-cmd.Process.Pid, syscall.SIGKILL)
	}
	if err != nil {
		return "", fmt.Errorf("command failed: %w; output: %s", err, string(output))
	}

	return string(output), nil
}

// checkCommandArgs validates arguments and subcommands to prevent confinement escape
// or arbitrary code execution via allowlisted toolchain binaries (REQ-187-03).
func (s *ToolSet) checkCommandArgs(cmd string, args []string) error {
	switch cmd {
	case "go":
		if len(args) > 0 {
			switch args[0] {
			case "run", "generate", "tool", "install":
				return fmt.Errorf("subcommand %q is not allowed for go (arbitrary execution vector)", args[0])
			}
		}
		for _, arg := range args {
			if arg == "-C" || (strings.HasPrefix(arg, "-C") && !strings.HasPrefix(arg, "--")) || strings.HasPrefix(arg, "--C=") {
				return fmt.Errorf("argument %q is not allowed for go (escape vector)", arg)
			}
			if arg == "-exec" || arg == "--exec" ||
				strings.HasPrefix(arg, "-exec=") || strings.HasPrefix(arg, "--exec=") ||
				arg == "-toolexec" || arg == "--toolexec" ||
				strings.HasPrefix(arg, "-toolexec=") || strings.HasPrefix(arg, "--toolexec=") ||
				arg == "-overlay" || arg == "--overlay" ||
				strings.HasPrefix(arg, "-overlay=") || strings.HasPrefix(arg, "--overlay=") {
				return fmt.Errorf("argument %q is not allowed for go (arbitrary execution vector)", arg)
			}
		}
	case "git":
		for _, arg := range args {
			if (strings.HasPrefix(arg, "-C") && !strings.HasPrefix(arg, "--")) ||
				(strings.HasPrefix(arg, "-c") && !strings.HasPrefix(arg, "--")) ||
				arg == "--git-dir" || strings.HasPrefix(arg, "--git-dir=") ||
				arg == "--work-tree" || strings.HasPrefix(arg, "--work-tree=") ||
				strings.HasPrefix(arg, "--exec-path") ||
				arg == "--config-env" || strings.HasPrefix(arg, "--config-env=") {
				return fmt.Errorf("argument %q is not allowed for git (escape vector)", arg)
			}
		}
	case "golangci-lint":
		for _, arg := range args {
			if (strings.HasPrefix(arg, "-c") && !strings.HasPrefix(arg, "--")) ||
				arg == "--config" || strings.HasPrefix(arg, "--config=") {
				return fmt.Errorf("argument %q is not allowed for golangci-lint (escape vector)", arg)
			}
		}
	}
	return nil
}

// minimalEnv returns a minimal set of environment variables for subprocess execution.
// This prevents the subprocess from accessing orchestrator secrets or registry credentials.
func (s *ToolSet) minimalEnv() []string {
	// Start with essential paths
	env := []string{
		"PATH=" + os.Getenv("PATH"),
	}

	// Add HOME if set (needed by git/go)
	if home := os.Getenv("HOME"); home != "" {
		env = append(env, "HOME="+home)
	}

	// Add Go-specific variables if set (for go build/test)
	if gocache := os.Getenv("GOCACHE"); gocache != "" {
		env = append(env, "GOCACHE="+gocache)
	}
	if gopath := os.Getenv("GOPATH"); gopath != "" {
		env = append(env, "GOPATH="+gopath)
	}

	// Add hardened git config to prevent hook execution and secret leakage
	env = append(env,
		"GIT_CONFIG_NOSYSTEM=1",       // Don't read system-wide git config
		"GIT_CONFIG_GLOBAL=/dev/null", // Don't read user git config
	)

	return env
}

// finishBranch writes the branch name to the reserved branch file.
func (s *ToolSet) finishBranch(argsJSON string) (string, error) {
	var args struct {
		Branch string `json:"branch"`
	}

	if err := json.Unmarshal([]byte(argsJSON), &args); err != nil {
		return "", fmt.Errorf("failed to parse finish_branch arguments: %w", err)
	}

	branch := strings.TrimSpace(args.Branch)
	if branch == "" {
		return "", fmt.Errorf("branch name must not be empty or whitespace-only")
	}

	branchFile := filepath.Join(s.worktreeAbs, ".agent-branch")
	if err := os.WriteFile(branchFile, []byte(branch), 0644); err != nil {
		return "", fmt.Errorf("failed to write branch file: %w", err)
	}

	return fmt.Sprintf("recorded branch: %s", branch), nil
}

// checkPathConfinement verifies that the given path (relative to the worktree)
// does not escape the worktree. It rejects symlinks at the target path or any
// intermediate component and evaluates symlinks on the deepest existing ancestor
// before any MkdirAll or file read/write runs (SEC-104-01, REQ-187-03).
func (s *ToolSet) checkPathConfinement(path string) (string, error) {
	// Reject absolute paths outright (they cannot be relative to the worktree).
	if filepath.IsAbs(path) {
		return "", fmt.Errorf("path %q is outside the worktree (confined to %q): absolute paths are not allowed", path, s.worktreeAbs)
	}

	// Construct the cleaned absolute path by joining with the canonicalized worktree root.
	abs := filepath.Clean(filepath.Join(s.worktreeAbs, path))
	if !s.isPathConfined(abs) {
		return "", fmt.Errorf("path %q is outside the worktree (confined to %q)", path, s.worktreeAbs)
	}
	if abs == s.worktreeAbs {
		return abs, nil
	}

	rel, err := filepath.Rel(s.worktreeAbs, abs)
	if err != nil || rel == ".." || strings.HasPrefix(rel, ".."+string(filepath.Separator)) {
		return "", fmt.Errorf("path %q is outside the worktree (confined to %q)", path, s.worktreeAbs)
	}

	// Walk every existing path component from worktreeAbs down to abs and reject any symlink.
	cur := s.worktreeAbs
	for _, part := range strings.Split(rel, string(filepath.Separator)) {
		cur = filepath.Join(cur, part)
		info, lerr := os.Lstat(cur)
		if lerr != nil {
			if os.IsNotExist(lerr) {
				break
			}
			return "", fmt.Errorf("failed to inspect path %q: %w", path, lerr)
		}
		if (info.Mode() & os.ModeSymlink) != 0 {
			return "", fmt.Errorf("path %q is or traverses a symlink (not allowed; would escape confinement)", path)
		}
	}

	// Resolve EvalSymlinks on the deepest existing ancestor directory before MkdirAll.
	ancestor := filepath.Dir(abs)
	for {
		info, lerr := os.Lstat(ancestor)
		if lerr == nil {
			if (info.Mode() & os.ModeSymlink) != 0 {
				return "", fmt.Errorf("parent directory %q is a symlink (not allowed; would escape confinement)", ancestor)
			}
			realAncestor, evalErr := filepath.EvalSymlinks(ancestor)
			if evalErr != nil {
				return "", fmt.Errorf("failed to resolve ancestor directory %q: %w", ancestor, evalErr)
			}
			realAncestor = filepath.Clean(realAncestor)
			if !s.isPathConfined(realAncestor) {
				return "", fmt.Errorf("path %q is outside the worktree (confined to %q)", path, s.worktreeAbs)
			}
			break
		}
		if !os.IsNotExist(lerr) {
			return "", fmt.Errorf("failed to inspect ancestor directory %q: %w", ancestor, lerr)
		}
		parent := filepath.Dir(ancestor)
		if parent == ancestor {
			return "", fmt.Errorf("path %q is outside the worktree (confined to %q)", path, s.worktreeAbs)
		}
		ancestor = parent
	}

	return abs, nil
}

// isPathConfined checks if a resolved absolute path is under the worktree.
func (s *ToolSet) isPathConfined(resolvedPath string) bool {
	expectedPrefix := s.worktreeAbs + string(filepath.Separator)
	return strings.HasPrefix(resolvedPath, expectedPrefix) || resolvedPath == s.worktreeAbs
}

// isAllowedCommand checks if the command is in the allowlist.
func isAllowedCommand(cmd string) bool {
	allowed := AllowedCommands()
	_, ok := allowed[cmd]
	return ok
}

// AllowedCommands returns the set of commands permitted by run_command.
// Exported for the allowlist enumeration test.
func AllowedCommands() map[string]struct{} {
	return map[string]struct{}{
		"git":           {},
		"go":            {},
		"gofmt":         {},
		"golangci-lint": {},
	}
}

// ToolSchemas returns the JSON Schema descriptors for all five tools.
func (s *ToolSet) ToolSchemas() []ollamaclient.Tool {
	return []ollamaclient.Tool{
		{
			Type: "function",
			Function: ollamaclient.ToolFunction{
				Name:        "write_file",
				Description: "Write content to a file at the given path (relative to the worktree). Creates parent directories as needed.",
				Parameters: map[string]interface{}{
					"type": "object",
					"properties": map[string]interface{}{
						"path": map[string]interface{}{
							"type":        "string",
							"description": "File path relative to the worktree",
						},
						"content": map[string]interface{}{
							"type":        "string",
							"description": "Content to write to the file",
						},
					},
					"required": []string{"path", "content"},
				},
			},
		},
		{
			Type: "function",
			Function: ollamaclient.ToolFunction{
				Name:        "read_file",
				Description: "Read and return the content of a file at the given path (relative to the worktree).",
				Parameters: map[string]interface{}{
					"type": "object",
					"properties": map[string]interface{}{
						"path": map[string]interface{}{
							"type":        "string",
							"description": "File path relative to the worktree",
						},
					},
					"required": []string{"path"},
				},
			},
		},
		{
			Type: "function",
			Function: ollamaclient.ToolFunction{
				Name:        "list_dir",
				Description: "List the entries in a directory at the given path (relative to the worktree).",
				Parameters: map[string]interface{}{
					"type": "object",
					"properties": map[string]interface{}{
						"path": map[string]interface{}{
							"type":        "string",
							"description": "Directory path relative to the worktree",
						},
					},
					"required": []string{"path"},
				},
			},
		},
		{
			Type: "function",
			Function: ollamaclient.ToolFunction{
				Name:        "run_command",
				Description: "Run an allowed command in the worktree (allowed: git, go, gofmt, golangci-lint).",
				Parameters: map[string]interface{}{
					"type": "object",
					"properties": map[string]interface{}{
						"command": map[string]interface{}{
							"type":        "string",
							"description": "The command to run (must be in the allowlist)",
						},
						"args": map[string]interface{}{
							"type":        "array",
							"items":       map[string]interface{}{"type": "string"},
							"description": "Arguments to pass to the command",
						},
					},
					"required": []string{"command"},
				},
			},
		},
		{
			Type: "function",
			Function: ollamaclient.ToolFunction{
				Name:        "finish_branch",
				Description: "Record the produced branch name for extraction by the loop.",
				Parameters: map[string]interface{}{
					"type": "object",
					"properties": map[string]interface{}{
						"branch": map[string]interface{}{
							"type":        "string",
							"description": "The branch name to record",
						},
					},
					"required": []string{"branch"},
				},
			},
		},
	}
}

// ExtractBranch reads the reserved branch file from the worktree.
// Returns ("", false) if the file does not exist or contains only whitespace.
func (s *ToolSet) ExtractBranch() (string, bool) {
	branchFile := filepath.Join(s.worktreeAbs, ".agent-branch")
	content, err := os.ReadFile(branchFile)
	if err != nil {
		return "", false
	}
	branch := strings.TrimSpace(string(content))
	if branch == "" {
		return "", false
	}
	return branch, true
}
