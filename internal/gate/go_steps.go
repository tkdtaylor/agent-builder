package gate

import (
	"bytes"
	"context"
	"fmt"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"syscall"
	"time"

	"github.com/tkdtaylor/agent-builder/internal/sandbox"
)

const (
	goBuildStepName  = "go build ./..."
	goVetStepName    = "go vet ./..."
	goTestStepName   = "go test ./..."
	goFmtStepName    = "gofmt -l ."
	goLintStepName   = "golangci-lint run"
	depScanStepName  = "dep-scan"
	codeScanStepName = "code-scanner"

	// depScanTool is the supply-chain scanner the gate invokes directly. We do
	// not use the `gods` go-wrapper here: with no package arguments it does not
	// scan and falls through to a bare `go`, which exits non-zero (ADR 034).
	depScanTool = "dep-scan"

	// MaxStepOutputBytes bounds the combined stdout/stderr retained per gate step
	// so runaway tool output cannot exhaust host memory.
	MaxStepOutputBytes = 1 << 20

	outputTruncationMarker = "\n... [output truncated]"
	processGroupWaitDelay  = 500 * time.Millisecond
)

var allowedToolchainEnvVars = []string{
	"PATH",
	"HOME",
	"TMPDIR",
	"GOPATH",
	"GOMODCACHE",
	"GOCACHE",
	"GOROOT",
	"GOFLAGS",
	"GOPROXY",
	"GOSUMDB",
	"GOLANGCI_LINT_CACHE",
}

// GoBuildStep runs go build across every package in a target worktree.
type GoBuildStep struct{}

func (GoBuildStep) Name() string {
	return goBuildStepName
}

func (s GoBuildStep) Run(repoPath string) StepResult {
	return s.RunContext(context.Background(), repoPath)
}

func (GoBuildStep) RunContext(ctx context.Context, repoPath string) StepResult {
	return runCommandStepContext(ctx, repoPath, "go", "build", "./...")
}

// GoVetStep runs go vet across every package in a target worktree.
type GoVetStep struct{}

func (GoVetStep) Name() string {
	return goVetStepName
}

func (s GoVetStep) Run(repoPath string) StepResult {
	return s.RunContext(context.Background(), repoPath)
}

func (GoVetStep) RunContext(ctx context.Context, repoPath string) StepResult {
	return runCommandStepContext(ctx, repoPath, "go", "vet", "./...")
}

// GoTestStep runs go test across every package in a target worktree.
type GoTestStep struct{}

func (GoTestStep) Name() string {
	return goTestStepName
}

func (s GoTestStep) Run(repoPath string) StepResult {
	return s.RunContext(context.Background(), repoPath)
}

func (GoTestStep) RunContext(ctx context.Context, repoPath string) StepResult {
	return runCommandStepContext(ctx, repoPath, "go", "test", "./...")
}

// GoFmtStep fails when gofmt reports any unformatted Go source files.
type GoFmtStep struct{}

func (GoFmtStep) Name() string {
	return goFmtStepName
}

func (s GoFmtStep) Run(repoPath string) StepResult {
	return s.RunContext(context.Background(), repoPath)
}

func (GoFmtStep) RunContext(ctx context.Context, repoPath string) StepResult {
	result := runCommandStepContext(ctx, repoPath, "gofmt", "-l", ".")
	if result.OK && strings.TrimSpace(result.Output) != "" {
		result.OK = false
	}

	return result
}

// GolangciLintStep runs golangci-lint in a target worktree.
type GolangciLintStep struct{}

func (GolangciLintStep) Name() string {
	return goLintStepName
}

func (s GolangciLintStep) Run(repoPath string) StepResult {
	return s.RunContext(context.Background(), repoPath)
}

func (GolangciLintStep) RunContext(ctx context.Context, repoPath string) StepResult {
	return runCommandStepContext(ctx, repoPath, "golangci-lint", "run")
}

// DepScanStep runs the Go dependency CVE scanner across all go.sum lockfiles in a target worktree.
type DepScanStep struct{}

func (DepScanStep) Name() string {
	return depScanStepName
}

func (s DepScanStep) Run(repoPath string) StepResult {
	return s.RunContext(context.Background(), repoPath)
}

func (DepScanStep) RunContext(ctx context.Context, repoPath string) StepResult {
	if ctx == nil {
		ctx = context.Background()
	}
	if strings.TrimSpace(repoPath) == "" {
		return StepResult{
			OK:     false,
			Output: ErrBlankRepoPath.Error(),
		}
	}
	info, err := os.Stat(repoPath)
	if err != nil {
		return StepResult{OK: false, Output: fmt.Sprintf("stat repo path: %v", err)}
	}
	if !info.IsDir() {
		return StepResult{OK: false, Output: fmt.Sprintf("repo path %q is not a directory", repoPath)}
	}

	var lockfiles []string
	var vendorParents []string

	walkErr := filepath.WalkDir(repoPath, func(path string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if path == repoPath {
			return nil
		}
		name := d.Name()
		if d.IsDir() && name == ".git" {
			return filepath.SkipDir
		}
		if name == "vendor" {
			if d.IsDir() {
				vendorParents = append(vendorParents, filepath.Dir(path))
				return filepath.SkipDir
			}
			if st, statErr := os.Stat(path); statErr == nil && st.IsDir() {
				vendorParents = append(vendorParents, filepath.Dir(path))
			}
			return nil
		}
		if !d.IsDir() && name == "go.sum" {
			rel, relErr := filepath.Rel(repoPath, path)
			if relErr != nil {
				return relErr
			}
			lockfiles = append(lockfiles, filepath.ToSlash(rel))
		}
		return nil
	})
	if walkErr != nil {
		return StepResult{OK: false, Output: fmt.Sprintf("walk worktree for go.sum: %v", walkErr)}
	}

	sort.Strings(vendorParents)
	for _, parentDir := range vendorParents {
		vendorPath := filepath.Join(parentDir, "vendor")
		relVendor, relErr := filepath.Rel(repoPath, vendorPath)
		if relErr != nil {
			relVendor = vendorPath
		}
		relVendor = filepath.ToSlash(relVendor)

		sumPath := filepath.Join(parentDir, "go.sum")
		sumBytes, readErr := os.ReadFile(sumPath)
		if readErr != nil {
			if os.IsNotExist(readErr) {
				return StepResult{
					OK:     false,
					Output: fmt.Sprintf("dep-scan: vendor directory %q exists without corresponding go.sum", relVendor),
				}
			}
			return StepResult{OK: false, Output: fmt.Sprintf("dep-scan: read %s: %v", sumPath, readErr)}
		}
		entries, dirErr := os.ReadDir(vendorPath)
		if dirErr != nil {
			return StepResult{OK: false, Output: fmt.Sprintf("dep-scan: read vendor directory %q: %v", relVendor, dirErr)}
		}
		if len(entries) > 0 && strings.TrimSpace(string(sumBytes)) == "" {
			return StepResult{
				OK:     false,
				Output: fmt.Sprintf("dep-scan: non-empty vendor directory %q has empty go.sum", relVendor),
			}
		}
	}

	// A worktree with no go.sum anywhere and no vendor directory has no
	// third-party Go dependencies, so pass without invoking dep-scan (ADR 034).
	if len(lockfiles) == 0 {
		return StepResult{
			OK:     true,
			Output: "no go.sum: module has no third-party dependencies; nothing to scan",
		}
	}

	sort.Strings(lockfiles)
	if len(lockfiles) == 1 {
		return runCommandStepContext(ctx, repoPath, depScanTool,
			"check", "--registry", "go", "--lockfile", lockfiles[0], "--lockfile-type", "go")
	}

	outputs := make([]string, 0, len(lockfiles))
	for _, lockfile := range lockfiles {
		if err := ctx.Err(); err != nil {
			outputs = append(outputs, fmt.Sprintf("dep-scan cancelled: %v", err))
			return StepResult{OK: false, Output: strings.Join(outputs, "\n")}
		}
		res := runCommandStepContext(ctx, repoPath, depScanTool,
			"check", "--registry", "go", "--lockfile", lockfile, "--lockfile-type", "go")
		if res.Output != "" {
			outputs = append(outputs, res.Output)
		}
		if !res.OK {
			return StepResult{
				OK:     false,
				Output: strings.Join(outputs, "\n"),
			}
		}
	}

	return StepResult{
		OK:     true,
		Output: strings.Join(outputs, "\n"),
	}
}

// CodeScannerStep runs the malware/backdoor scanner in a target worktree.
type CodeScannerStep struct{}

func (CodeScannerStep) Name() string {
	return codeScanStepName
}

func (s CodeScannerStep) Run(repoPath string) StepResult {
	return s.RunContext(context.Background(), repoPath)
}

func (CodeScannerStep) RunContext(ctx context.Context, repoPath string) StepResult {
	return runCommandStepContext(ctx, repoPath, "code-scanner")
}

func scrubbedToolchainEnv() []string {
	env := make([]string, 0, len(allowedToolchainEnvVars))
	for _, key := range allowedToolchainEnvVars {
		if val, ok := os.LookupEnv(key); ok {
			env = append(env, key+"="+val)
		}
	}
	return env
}

type boundedOutputBuffer struct {
	mu        sync.Mutex
	buf       bytes.Buffer
	limit     int
	truncated bool
}

func newBoundedOutputBuffer(limit int) *boundedOutputBuffer {
	return &boundedOutputBuffer{limit: limit}
}

func (b *boundedOutputBuffer) Write(p []byte) (int, error) {
	b.mu.Lock()
	defer b.mu.Unlock()

	totalLen := len(p)
	if b.limit <= 0 {
		b.truncated = b.truncated || totalLen > 0
		return totalLen, nil
	}
	remaining := b.limit - b.buf.Len()
	if remaining <= 0 {
		if totalLen > 0 {
			b.truncated = true
		}
		return totalLen, nil
	}
	if totalLen > remaining {
		_, _ = b.buf.Write(p[:remaining])
		b.truncated = true
		return totalLen, nil
	}
	_, _ = b.buf.Write(p)
	return totalLen, nil
}

func (b *boundedOutputBuffer) String() string {
	b.mu.Lock()
	defer b.mu.Unlock()

	raw := b.buf.String()
	if !b.truncated {
		return raw
	}
	if b.limit <= len(outputTruncationMarker) {
		return outputTruncationMarker[:b.limit]
	}
	keep := b.limit - len(outputTruncationMarker)
	if len(raw) > keep {
		raw = raw[:keep]
	}
	return raw + outputTruncationMarker
}

func runCommandStepContext(ctx context.Context, repoPath, tool string, args ...string) StepResult {
	if ctx == nil {
		ctx = context.Background()
	}
	if strings.TrimSpace(repoPath) == "" {
		return StepResult{
			OK:     false,
			Output: ErrBlankRepoPath.Error(),
		}
	}
	if err := ctx.Err(); err != nil {
		return StepResult{
			OK:     false,
			Output: fmt.Sprintf("step cancelled before start: %v", err),
		}
	}

	if runner := gateSandboxRunnerFromContext(ctx); runner != nil {
		return runSandboxedCommandStep(ctx, runner, repoPath, tool, args...)
	}

	toolPath, err := exec.LookPath(tool)
	if err != nil {
		return StepResult{
			OK:     false,
			Output: fmt.Sprintf("missing tool %q on PATH: %v", tool, err),
		}
	}

	cmd := exec.CommandContext(ctx, toolPath, args...)
	cmd.Dir = repoPath
	cmd.Env = scrubbedToolchainEnv()
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	cmd.Cancel = func() error {
		if cmd.Process == nil {
			return nil
		}
		return syscall.Kill(-cmd.Process.Pid, syscall.SIGKILL)
	}
	cmd.WaitDelay = processGroupWaitDelay

	output := newBoundedOutputBuffer(MaxStepOutputBytes)
	cmd.Stdout = output
	cmd.Stderr = output

	runErr := cmd.Run()
	if ctx.Err() != nil {
		if cmd.Process != nil {
			_ = syscall.Kill(-cmd.Process.Pid, syscall.SIGKILL)
		}
		if runErr == nil {
			runErr = ctx.Err()
		}
	}

	result := StepResult{
		OK:     runErr == nil,
		Output: output.String(),
	}
	if runErr != nil && result.Output == "" {
		result.Output = runErr.Error()
	}

	return result
}

func runSandboxedCommandStep(ctx context.Context, runner sandbox.Runner, repoPath, tool string, args ...string) StepResult {
	res, exitCode, err := sandbox.RunContext(ctx, runner, sandbox.Request{
		Command:  sandbox.ShellExecCommand(nil, sandbox.HostSecretEnvNames, tool, args...),
		Worktree: repoPath,
	})
	output := newBoundedOutputBuffer(MaxStepOutputBytes)
	if res.Stdout != "" {
		_, _ = output.Write([]byte(res.Stdout))
	}
	if res.Stderr != "" {
		if res.Stdout != "" && !strings.HasSuffix(res.Stdout, "\n") {
			_, _ = output.Write([]byte("\n"))
		}
		_, _ = output.Write([]byte(res.Stderr))
	}

	stepOut := output.String()
	if err != nil {
		if stepOut == "" {
			stepOut = err.Error()
		}
		return StepResult{
			OK:     false,
			Output: stepOut,
		}
	}
	if exitCode != 0 {
		if stepOut == "" {
			stepOut = fmt.Sprintf("command %q exited with code %d", tool, exitCode)
		}
		return StepResult{
			OK:     false,
			Output: stepOut,
		}
	}
	return StepResult{
		OK:     true,
		Output: stepOut,
	}
}
