// Package execsandbox adapts the shipped exec-sandbox block binary to the
// repo-owned exec-sandbox run() seam (sandbox.Runner interface).
package execsandbox

import (
	"bytes"
	"context"
	"encoding/json"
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

var (
	ErrMissingBinary   = errors.New("execsandbox: binary not configured or not found")
	ErrInvalidWorktree = errors.New("execsandbox: invalid worktree")
)

// Runner invokes the exec-sandbox block binary behind the sandbox.Runner interface.
type Runner struct {
	binPath string
}

var _ sandbox.ContextRunner = (*Runner)(nil)

// New constructs an exec-sandbox-backed Runner with the given binary path.
// It does not validate the path until Run() is called; that way misconfiguration
// fails at first use, not at construction.
func New(binPath string) *Runner {
	return &Runner{
		binPath: strings.TrimSpace(binPath),
	}
}

// Run executes req.Command through the exec-sandbox block binary.
// It marshals the Request/Limits into the block's JSON RunRequest contract,
// execs the binary, writes the JSON to stdin, reads the result from stdout,
// and parses it back into Result plus exit code and SandboxStatus.
func (r *Runner) Run(req sandbox.Request) (sandbox.Result, int, error) {
	return r.RunContext(context.Background(), req)
}

// RunContext executes req.Command through the exec-sandbox block binary while
// observing ctx cancellation in addition to req.Limits.WallClockTimeout.
func (r *Runner) RunContext(ctx context.Context, req sandbox.Request) (sandbox.Result, int, error) {
	if ctx == nil {
		ctx = context.Background()
	}
	if err := ctx.Err(); err != nil {
		return sandbox.Result{}, -1, err
	}
	if err := sandbox.ValidateRequest(req); err != nil {
		return sandbox.Result{}, 0, err
	}

	// Fail fast if binary is not configured.
	if r.binPath == "" {
		return sandbox.Result{}, 0, fmt.Errorf("%w: AGENT_BUILDER_EXEC_SANDBOX_BIN is not set", ErrMissingBinary)
	}

	// Validate that the binary exists and is executable.
	absPath, err := filepath.Abs(r.binPath)
	if err != nil {
		return sandbox.Result{}, 0, fmt.Errorf("%w: cannot resolve binary path %q: %v", ErrMissingBinary, r.binPath, err)
	}
	info, err := os.Stat(absPath)
	if err != nil {
		return sandbox.Result{}, 0, fmt.Errorf("%w: binary %q does not exist or is not readable: %v", ErrMissingBinary, absPath, err)
	}
	if info.IsDir() {
		return sandbox.Result{}, 0, fmt.Errorf("%w: %q is a directory, not an executable", ErrMissingBinary, absPath)
	}
	if (info.Mode() & 0o111) == 0 {
		return sandbox.Result{}, 0, fmt.Errorf("%w: %q is not executable", ErrMissingBinary, absPath)
	}

	// Validate worktree if non-empty (must be an absolute existing directory).
	worktree := ""
	if strings.TrimSpace(req.Worktree) != "" {
		validatedWorktree, err := validateWorktree(req.Worktree)
		if err != nil {
			return sandbox.Result{}, 0, err
		}
		worktree = validatedWorktree
	}

	// Validate egress allowlist early (fail loud before building the request).
	var cleanedAllowlist []string
	var originMap map[string][2]string
	var egressParseErr error
	if len(req.Limits.EgressAllowlist) > 0 {
		cleanedAllowlist, originMap, egressParseErr = parseEgressAllowlist(req.Limits.EgressAllowlist)
	}

	// Build the RunRequest JSON.
	runReq, err := buildRunRequest(req, worktree, cleanedAllowlist, originMap, egressParseErr)
	if err != nil {
		return sandbox.Result{}, 0, err
	}

	// Marshal it to JSON.
	reqJSON, err := json.Marshal(runReq)
	if err != nil {
		return sandbox.Result{}, 0, fmt.Errorf("execsandbox: marshal request JSON: %w", err)
	}

	stdoutBytes, stderrStr, exitCode, err := defaultInvoker(ctx, absPath, reqJSON, req.Limits.WallClockTimeout)
	if err != nil {
		return sandbox.Result{}, exitCode, err
	}

	// Non-zero exit is a loud error (not a result with that exit code).
	if exitCode != 0 {
		return sandbox.Result{}, exitCode, fmt.Errorf("execsandbox: binary exited %d; stderr: %s", exitCode, strings.TrimSpace(stderrStr))
	}

	// Parse the JSON result from stdout.
	resultJSON := stdoutBytes
	if len(resultJSON) == 0 {
		return sandbox.Result{}, 0, fmt.Errorf("execsandbox: binary exited 0 but produced no output")
	}

	var blockResult blockResult
	if err := json.Unmarshal(resultJSON, &blockResult); err != nil {
		return sandbox.Result{}, 0, fmt.Errorf("execsandbox: parse result JSON: invalid JSON from binary: %w", err)
	}

	// Check for error in the result JSON.
	if blockResult.Error != "" {
		return sandbox.Result{}, 0, fmt.Errorf("execsandbox: block returned error: %s", blockResult.Error)
	}

	// Surface the sandbox_status and build the Result.
	result := sandbox.Result{
		Stdout:    blockResult.Stdout,
		Stderr:    blockResult.Stderr,
		Duration:  time.Duration(blockResult.SandboxStatus.DurationMs) * time.Millisecond,
		SandboxID: blockResult.SandboxStatus.SandboxID,
		Tier:      blockResult.SandboxStatus.Tier,
		Status:    blockResult.SandboxStatus.Status,
		Degraded:  extractDegraded(blockResult.SandboxStatus.Limits),
	}

	return result, blockResult.ExitCode, nil
}

func hostTimeoutSlack(timeout time.Duration) time.Duration {
	if timeout <= 0 {
		return 0
	}
	slack := timeout / 2
	if slack < 100*time.Millisecond {
		slack = 100 * time.Millisecond
	}
	if slack > 2*time.Second {
		slack = 2 * time.Second
	}
	return slack
}

func defaultInvoker(parentCtx context.Context, absPath string, reqJSON []byte, wallClockTimeout time.Duration) ([]byte, string, int, error) {
	if parentCtx == nil {
		parentCtx = context.Background()
	}
	ctx := parentCtx
	cancel := func() {}
	if wallClockTimeout > 0 {
		ctx, cancel = context.WithTimeout(parentCtx, wallClockTimeout+hostTimeoutSlack(wallClockTimeout))
	}
	defer cancel()

	cmd := exec.CommandContext(ctx, absPath, "run")
	cmd.Stdin = bytes.NewReader(reqJSON)
	cmd.SysProcAttr = &syscall.SysProcAttr{
		Setpgid: true,
	}

	grace := 200 * time.Millisecond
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

	var stdout, stderr bytes.Buffer
	cmd.Stdout = &stdout
	cmd.Stderr = &stderr

	err := cmd.Run()
	if ctx.Err() != nil && cmd.Process != nil {
		_ = syscall.Kill(-cmd.Process.Pid, syscall.SIGKILL)
	}
	close(runDone)

	if parentErr := parentCtx.Err(); parentErr != nil {
		return nil, stderr.String(), -1, fmt.Errorf("execsandbox: cancelled: %w", parentErr)
	}
	if ctxErr := ctx.Err(); ctxErr != nil {
		return nil, stderr.String(), -1, fmt.Errorf("execsandbox: wall-clock timeout (%s) exceeded: %w", wallClockTimeout, ctxErr)
	}
	if err == nil {
		return stdout.Bytes(), stderr.String(), 0, nil
	}

	var exitErr *exec.ExitError
	if errors.As(err, &exitErr) {
		return stdout.Bytes(), stderr.String(), exitErr.ExitCode(), nil
	}
	return nil, stderr.String(), 0, fmt.Errorf("execsandbox: invoke %q: %w", absPath, err)
}

func ceilMemoryMB(memoryBytes int64) int {
	if memoryBytes <= 0 {
		return 0
	}
	const mib = int64(1024 * 1024)
	mb := memoryBytes / mib
	if memoryBytes%mib != 0 {
		mb++
	}
	return int(mb)
}

func ceilTimeoutSec(d time.Duration) int {
	if d <= 0 {
		return 0
	}
	sec := d / time.Second
	if d%time.Second != 0 {
		sec++
	}
	return int(sec)
}

// validateWorktree validates that the worktree is an absolute existing directory.
// It returns the absolute path if valid, or an error if the path is invalid/nonexistent/not-a-dir.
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

// discoverGoroot finds the Go toolchain root via `go env GOROOT`, falling back to
// AGENT_BUILDER_EXEC_SANDBOX_GOROOT env var if set.
func discoverGoroot() (string, error) {
	if envPath := os.Getenv("AGENT_BUILDER_EXEC_SANDBOX_GOROOT"); envPath != "" {
		return envPath, nil
	}
	// Query go env GOROOT
	cmd := exec.Command("go", "env", "GOROOT")
	out, err := cmd.CombinedOutput()
	if err != nil {
		return "", fmt.Errorf("discoverGoroot: %w", err)
	}
	goroot := strings.TrimSpace(string(out))
	if goroot == "" {
		return "", errors.New("discoverGoroot: go env GOROOT returned empty")
	}
	return goroot, nil
}

// discoverGateTools finds the gate-tools directory via AGENT_BUILDER_GATE_TOOLS env var,
// falling back to containment/execution-box/gate-tools relative to the repo root when it exists.
func discoverGateTools(repoRoot string) (string, error) {
	if envPath := os.Getenv("AGENT_BUILDER_GATE_TOOLS"); envPath != "" {
		// Verify it exists
		if info, err := os.Stat(envPath); err == nil && info.IsDir() {
			return envPath, nil
		}
		// If env var is set but path doesn't exist, don't silently fall back
		return "", fmt.Errorf("AGENT_BUILDER_GATE_TOOLS set to %q but path does not exist or is not readable", envPath)
	}
	// Default path: containment/execution-box/gate-tools (mounted only if present on disk).
	defaultPath := filepath.Join(repoRoot, "containment", "execution-box", "gate-tools")
	info, err := os.Stat(defaultPath)
	if err != nil {
		return "", err
	}
	if !info.IsDir() {
		return "", fmt.Errorf("default gate-tools path %q is not a directory", defaultPath)
	}
	return defaultPath, nil
}

// parseEgressAllowlist validates allowlist entries, ignores '#' comments and blank
// entries, and builds both the normalized host:port slice and wiring origin_map
// without dropping additional ports on multi-port hosts.
func parseEgressAllowlist(allowlist []string) ([]string, map[string][2]string, error) {
	cleaned := make([]string, 0, len(allowlist))
	seen := make(map[string]bool, len(allowlist))
	result := make(map[string][2]string)
	for _, entry := range allowlist {
		if strings.ContainsAny(entry, "\n\r") {
			return nil, nil, fmt.Errorf("invalid egress allowlist entry: %q (newline not allowed)", entry)
		}
		raw := entry
		if idx := strings.IndexByte(raw, '#'); idx >= 0 {
			raw = raw[:idx]
		}
		raw = strings.TrimSpace(raw)
		if raw == "" {
			continue
		}
		parts := strings.Split(raw, ":")
		if len(parts) != 2 {
			return nil, nil, fmt.Errorf("invalid egress allowlist entry: %q (expected host:port)", entry)
		}
		host := strings.TrimSpace(parts[0])
		port := strings.TrimSpace(parts[1])
		if host == "" || port == "" || strings.ContainsAny(host, " \t/") {
			return nil, nil, fmt.Errorf("invalid egress allowlist entry: %q (expected host:port)", entry)
		}
		portNum, err := strconv.Atoi(port)
		if err != nil || portNum < 1 || portNum > 65535 {
			return nil, nil, fmt.Errorf("invalid egress allowlist entry: %q (invalid port %q)", entry, port)
		}
		normalized := host + ":" + port
		if !seen[normalized] {
			seen[normalized] = true
			cleaned = append(cleaned, normalized)
		}
		if existing, exists := result[host]; !exists {
			result[host] = [2]string{host, port}
		} else if existing[1] != port {
			result[normalized] = [2]string{host, port}
		}
	}
	return cleaned, result, nil
}

// findRepoRoot searches for the agent-builder repo root by looking for containment/execution-box.
// It starts from the current working directory and walks up the tree.
func findRepoRoot() (string, error) {
	cwd, err := os.Getwd()
	if err != nil {
		return "", err
	}

	// Try up to 10 levels up the directory tree
	path := cwd
	for i := 0; i < 10; i++ {
		marker := filepath.Join(path, "containment", "execution-box")
		if info, err := os.Stat(marker); err == nil && info.IsDir() {
			return path, nil
		}
		// Also check for CLAUDE.md as another marker of the repo root
		if info, err := os.Stat(filepath.Join(path, "CLAUDE.md")); err == nil && !info.IsDir() {
			// Verify it's the agent-builder repo by checking for containment subdir nearby
			if info, err := os.Stat(filepath.Join(path, "containment")); err == nil && info.IsDir() {
				return path, nil
			}
		}

		parent := filepath.Dir(path)
		if parent == path {
			break // Reached filesystem root
		}
		path = parent
	}

	return "", errors.New("could not find agent-builder repo root (no containment/execution-box marker)")
}

// buildRunRequest constructs the JSON RunRequest from the typed Request.
// The worktree parameter is the validated absolute path; "" means no mount.
func buildRunRequest(req sandbox.Request, worktree string, cleanedAllowlist []string, originMap map[string][2]string, egressParseErr error) (runRequest, error) {
	// Fail loud if egress allowlist parsing failed.
	if egressParseErr != nil {
		return runRequest{}, egressParseErr
	}

	// Render the command as a shell script string.
	payload := renderCommand(req.Command)

	// Determine the tier.
	tier := req.Tier
	if tier == "" {
		tier = "bubblewrap"
	}

	// Build the profile.
	profile := profileData{
		Limits: limitsData{
			CPUCount:   req.Limits.CPUCount,
			MemoryMB:   ceilMemoryMB(req.Limits.MemoryBytes),
			Pids:       req.Limits.PidsLimit,
			DiskMB:     0, // Not yet on the typed seam (ADR 035).
			TimeoutSec: ceilTimeoutSec(req.Limits.WallClockTimeout),
		},
	}

	// Discover toolchain and gate-tools. FileRead mounts the whole directory
	// read-only; PATH points at the dir that actually holds the executables:
	// for GOROOT that is GOROOT/bin (where `go`/`gofmt` live), not GOROOT itself.
	var fileReadPaths []string
	var pathDirs []string
	if goroot, err := discoverGoroot(); err == nil {
		fileReadPaths = append(fileReadPaths, goroot)
		pathDirs = append(pathDirs, filepath.Join(goroot, "bin"))
	}
	if repoRoot, err := findRepoRoot(); err == nil {
		if gateTools, err := discoverGateTools(repoRoot); err == nil {
			fileReadPaths = append(fileReadPaths, gateTools)
			pathDirs = append(pathDirs, gateTools) // scanners live directly in the gate-tools dir
		}
	}

	// Build environment (PATH) for the payload.
	env := make(map[string]string)
	if len(pathDirs) > 0 {
		pathDirs = append(pathDirs, "/usr/local/sbin", "/usr/local/bin", "/usr/sbin", "/usr/bin", "/sbin", "/bin")
		env["PATH"] = strings.Join(pathDirs, ":")
	}

	// Build capabilities.
	var capabilities []capabilityData

	// Add FileRead capability if we have paths to mount
	if len(fileReadPaths) > 0 {
		capabilities = append(capabilities, capabilityData{
			Type:  "FileRead",
			Paths: fileReadPaths,
		})
	}

	// Add NetConnect capability for egress allowlist
	if len(cleanedAllowlist) > 0 {
		capabilities = append(capabilities, capabilityData{
			Type:      "NetConnect",
			Allowlist: cleanedAllowlist,
		})
	}

	profile.Capabilities = capabilities

	// Build the wiring. Vault fields come from Request.Wiring; the zero-value
	// RunWiring produces the ADR 035 empty wiring unchanged (no regression).
	resolvedOriginMap := map[string][2]string{}
	if len(originMap) > 0 {
		resolvedOriginMap = originMap
	}
	wiring := wiringData{
		VaultSocket:   req.Wiring.VaultSocket,
		AuditSocket:   "",
		OriginMap:     resolvedOriginMap,
		RequestID:     generateRequestID(),
		InjectionMode: req.Wiring.InjectionMode,
	}

	// Secret refs are the opaque vault handles carried by Request.Wiring. The
	// raw token values are never present here, only handles (ADR 036). Always
	// emit a non-nil slice so the regression contract (empty, not null) holds.
	secretRefs := []string{}
	if len(req.Wiring.SecretRefs) > 0 {
		secretRefs = append(secretRefs, req.Wiring.SecretRefs...)
	}

	return runRequest{
		Run: runData{
			Payload:    payload,
			Profile:    profile,
			Tier:       tier,
			SecretRefs: secretRefs,
			Workdir:    worktree,
			Env:        env,
		},
		Wiring: wiring,
	}, nil
}

// extractDegraded extracts the degraded resource list from the limits object.
// The limits object is unmarshaled as interface{} and may contain a "degraded" field.
func extractDegraded(limitsObj any) []string {
	if limitsObj == nil {
		return nil
	}
	limitsMap, ok := limitsObj.(map[string]interface{})
	if !ok {
		return nil
	}
	degradedRaw, ok := limitsMap["degraded"]
	if !ok {
		return nil
	}
	degradedSlice, ok := degradedRaw.([]interface{})
	if !ok {
		return nil
	}
	result := make([]string, 0, len(degradedSlice))
	for _, item := range degradedSlice {
		if str, ok := item.(string); ok {
			result = append(result, str)
		}
	}
	return result
}

// renderCommand converts a command slice into a shell script string for the
// block's payload (which runs as `/usr/bin/sh /payload.sh`).
//
// agent-builder commands target a /bin/sh entrypoint (ADR 032): they are
// arguments to sh, most commonly `-c <script>`. Because the block already wraps
// the payload in sh, a bare `sh -c <script>` without positional parameters
// becomes `<script>` directly. When positional arguments follow `-c <script>`,
// renderCommand invokes the shell with single-quoted arguments so `$0` and `$@`
// are preserved verbatim.
func renderCommand(cmd []string) string {
	if len(cmd) == 0 {
		return ""
	}
	rest := cmd
	shellBin := "sh"
	// Skip an optional leading shell token (sh, /bin/sh, /usr/bin/sh, bash).
	if base := filepath.Base(rest[0]); base == "sh" || base == "bash" {
		shellBin = rest[0]
		rest = rest[1:]
	}
	// `sh -c <script>` with no positional parameters -> emit the script body directly.
	if len(rest) == 2 && rest[0] == "-c" {
		return rest[1]
	}
	// `sh -c <script> arg0 [args...]` -> preserve positional parameters ($0, $1, ...).
	if len(rest) > 2 && rest[0] == "-c" {
		parts := make([]string, 0, len(rest)+1)
		parts = append(parts, shellQuote(shellBin), shellQuote("-c"), shellQuote(rest[1]))
		for _, arg := range rest[2:] {
			parts = append(parts, shellQuote(arg))
		}
		return strings.Join(parts, " ")
	}
	// Fallback: treat as a direct command line, single-quoting each arg.
	parts := make([]string, len(cmd))
	for i, arg := range cmd {
		parts[i] = shellQuote(arg)
	}
	return strings.Join(parts, " ")
}

// shellQuote unconditionally wraps s in single quotes and escapes internal
// single quotes as '\'' so shell metacharacters are never interpreted.
func shellQuote(s string) string {
	return "'" + strings.ReplaceAll(s, "'", "'\\''") + "'"
}

// generateRequestID generates a unique request ID (UUID-like).
func generateRequestID() string {
	b := make([]byte, 8)
	n, err := os.Open("/dev/urandom")
	if err == nil {
		defer func() { _ = n.Close() }()
		_, _ = n.Read(b)
		return fmt.Sprintf("req-%x", b[:4])
	}
	// Fallback: use a simple counter-based ID (for tests).
	return fmt.Sprintf("req-%d", time.Now().UnixNano())
}

// --- JSON structures for the block contract ---

type runRequest struct {
	Run    runData    `json:"run"`
	Wiring wiringData `json:"wiring"`
}

type runData struct {
	Payload    string            `json:"payload"`
	Profile    profileData       `json:"profile"`
	Tier       string            `json:"tier"`
	SecretRefs []string          `json:"secret_refs"`
	Workdir    string            `json:"workdir"`
	Env        map[string]string `json:"env,omitempty"`
}

type profileData struct {
	Capabilities []capabilityData `json:"capabilities,omitempty"`
	Limits       limitsData       `json:"limits"`
}

type capabilityData struct {
	Type      string   `json:"type"`
	Allowlist []string `json:"allowlist,omitempty"`
	Paths     []string `json:"paths,omitempty"`
}

type limitsData struct {
	CPUCount   int `json:"cpu_count"`
	MemoryMB   int `json:"memory_mb"`
	Pids       int `json:"pids"`
	DiskMB     int `json:"disk_mb"`
	TimeoutSec int `json:"timeout_sec"`
}

type wiringData struct {
	VaultSocket   string               `json:"vault_socket"`
	AuditSocket   string               `json:"audit_socket"`
	OriginMap     map[string][2]string `json:"origin_map"`
	RequestID     string               `json:"request_id"`
	InjectionMode string               `json:"injection_mode"`
}

type blockResult struct {
	Stdout        string `json:"stdout"`
	Stderr        string `json:"stderr"`
	ExitCode      int    `json:"exit_code"`
	Error         string `json:"error"`
	SandboxStatus struct {
		SandboxID       string `json:"sandbox_id"`
		Tier            string `json:"tier"`
		DurationMs      int64  `json:"duration_ms"`
		SecretsInjected []any  `json:"secrets_injected"`
		Status          string `json:"status"`
		Limits          any    `json:"limits"`
	} `json:"sandbox_status"`
}
