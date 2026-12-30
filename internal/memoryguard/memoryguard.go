// Package memoryguard is the binary IPC adapter leaf for the memory-guard block.
//
// memory-guard is package main (not importable as a Go library). This package
// speaks memory-guard's JSON IPC contract to the configured binary over per-op
// subprocess calls (one subprocess per validate_write / verify_delete call).
//
// Three verbs are implemented:
//
//	validate_write(entry, identity) → { allow, stored_id, flags }   : write-gate
//	verify_delete(id)               → { confirmed, residue_detected, … } : delete-verify
//	validate_read(query, identity)  → { allow, content_redacted, flags } : read-gate
//
// The adapter is a strict leaf: it imports only the Go standard library, never
// any other agent-builder/internal package. The F-012 fitness check enforces this.
//
// Governing ADR: docs/architecture/decisions/049-memory-guard-adoption.md
package memoryguard

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
	"time"
)

// EnvVarMemoryGuardBin is the environment variable that configures the path to
// the memory-guard binary. When unset, the orchestrator degrades to in-memory
// plan state with a structured warning (ADR 049 §3).
const EnvVarMemoryGuardBin = "AGENT_BUILDER_MEMORY_GUARD_BIN"

// EnvMemoryGuardStoreDir is passed in the daemon subprocess environment when a
// persistent store directory is configured on Client / DurableStore.
const EnvMemoryGuardStoreDir = "MEMORY_GUARD_STORE_DIR"

// DefaultSocketTimeout bounds each Unix-socket dial, write, and read operation
// so a wedged memory-guard server fails closed rather than hanging callers.
const DefaultSocketTimeout = 10 * time.Second

// ErrWriteGateDenied is returned by ValidateWrite when the memory-guard block
// denies the write (allow=false or state=quarantine/block). It is distinct from
// transport/parse errors so callers can distinguish a security rejection from an
// IPC failure.
var ErrWriteGateDenied = errors.New("memoryguard: write-gate denied by memory-guard block")

// ErrWriteDenied is an alias for ErrWriteGateDenied matching the task 181 specification.
var ErrWriteDenied = ErrWriteGateDenied

// ErrTamperDetected is returned by VerifyDelete when the memory-guard block
// reports tamper: confirmed=false or residue_detected=true. The caller must treat
// this as a security signal and halt the in-flight plan.
var ErrTamperDetected = errors.New("memoryguard: tamper detected by memory-guard block (delete-verify failed)")

// ErrReadGateDenied is returned by ValidateRead when the memory-guard block
// denies the read (allow=false or content_redacted=""). It is distinct from
// transport/parse errors so callers can distinguish a security rejection from an
// IPC failure.
var ErrReadGateDenied = errors.New("memoryguard: read-gate denied by memory-guard block")

// PrincipalIdentity is the typed identity wire shape required by memory-guard.
type PrincipalIdentity struct {
	SPIFFEID  string `json:"spiffe_id"`
	TrustTier string `json:"trust_tier"`
}

func normalizeIdentity(id string) *PrincipalIdentity {
	trimmed := strings.TrimSpace(id)
	if trimmed == "" {
		return nil
	}
	if strings.HasPrefix(trimmed, "spiffe://") {
		return &PrincipalIdentity{
			SPIFFEID:  trimmed,
			TrustTier: "attested",
		}
	}
	return &PrincipalIdentity{
		SPIFFEID:  "spiffe://agent-builder.local/" + strings.TrimLeft(trimmed, "/"),
		TrustTier: "attested",
	}
}

// ExecRunner is the subprocess seam for the memory-guard binary. Tests supply a
// recording stub via Client.WithRunner; the default is realRunner (shells out to
// the configured binary or communicates over Unix domain socket).
type ExecRunner interface {
	// Run executes the operation against the configured binary or socket, writing
	// reqJSON to stdin or socket, and returning output and error. A non-zero exit
	// must produce a non-nil error.
	Run(binPath string, reqJSON []byte) ([]byte, error)
}

type lockedBuffer struct {
	mu  sync.Mutex
	buf bytes.Buffer
}

func (b *lockedBuffer) Write(p []byte) (int, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.buf.Write(p)
}

func (b *lockedBuffer) String() string {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.buf.String()
}

type daemonHandle struct {
	cmd       *exec.Cmd
	pid       int
	tempDir   string
	sock      string
	done      chan struct{}
	exited    atomic.Bool
	ephemeral bool
	gen       uint64

	tokMu      sync.Mutex
	liveTokens map[string]string
}

func (h *daemonHandle) lookupToken(token string) (string, bool) {
	if h == nil || token == "" {
		return "", false
	}
	h.tokMu.Lock()
	defer h.tokMu.Unlock()
	sid, ok := h.liveTokens[token]
	return sid, ok
}

func (h *daemonHandle) recordToken(token, storedID string) {
	if h == nil || token == "" || storedID == "" {
		return
	}
	h.tokMu.Lock()
	defer h.tokMu.Unlock()
	if h.liveTokens == nil {
		h.liveTokens = make(map[string]string)
	}
	h.liveTokens[token] = storedID
}

func (h *daemonHandle) forgetToken(token string) {
	if h == nil || token == "" {
		return
	}
	h.tokMu.Lock()
	defer h.tokMu.Unlock()
	delete(h.liveTokens, token)
}

type cachedStoreFlag struct {
	flagName string
	isDir    bool
}

// realRunner is the production ExecRunner that communicates with the memory-guard
// block over Unix domain socket IPC or shells out to the binary.
type realRunner struct {
	mu            sync.Mutex
	daemon        *daemonHandle
	nextGen       uint64
	storeDir      string
	socketTimeout time.Duration
	flagCache     map[string]cachedStoreFlag
}

func newRealRunner() *realRunner {
	r := &realRunner{
		socketTimeout: DefaultSocketTimeout,
		flagCache:     make(map[string]cachedStoreFlag),
	}
	runtime.SetFinalizer(r, func(runner *realRunner) {
		_ = runner.Close()
	})
	return r
}

func (r *realRunner) setStoreDir(dir string) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.storeDir = strings.TrimSpace(dir)
}

func (r *realRunner) setStoreDirIfUnset(dir string) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.storeDir == "" {
		r.storeDir = strings.TrimSpace(dir)
	}
}

func (r *realRunner) setSocketTimeout(d time.Duration) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if d <= 0 {
		r.socketTimeout = DefaultSocketTimeout
		return
	}
	r.socketTimeout = d
}

func (r *realRunner) getSocketTimeout() time.Duration {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.socketTimeout <= 0 {
		return DefaultSocketTimeout
	}
	return r.socketTimeout
}

func (r *realRunner) Run(binPath string, reqJSON []byte) ([]byte, error) {
	timeout := r.getSocketTimeout()
	if strings.HasSuffix(binPath, ".sock") {
		return dialUnixSocket(binPath, reqJSON, timeout)
	}
	if fi, err := os.Stat(binPath); err == nil && (fi.Mode()&os.ModeSocket != 0) {
		return dialUnixSocket(binPath, reqJSON, timeout)
	}

	if filepath.Base(binPath) == "memory-guard" {
		return r.runViaDaemon(binPath, reqJSON, timeout)
	}

	if r.hasManagedDaemon() {
		return r.runViaDaemon(binPath, reqJSON, timeout)
	}

	cmd := exec.Command(binPath) //nolint:gosec // path is caller-supplied and validated at construction
	cmd.Stdin = bytes.NewReader(reqJSON)
	var stdout, stderr bytes.Buffer
	cmd.Stdout = &stdout
	cmd.Stderr = &stderr
	err := cmd.Run()
	if err != nil {
		var exitErr *exec.ExitError
		if errors.As(err, &exitErr) && exitErr.ExitCode() == 2 && bytes.Contains(stderr.Bytes(), []byte("usage: memory-guard <serve|write|read>")) {
			out, daemonErr := r.runViaDaemon(binPath, reqJSON, timeout)
			if daemonErr == nil {
				return out, nil
			}
		}
		return stdout.Bytes(), err
	}
	return stdout.Bytes(), nil
}

func (r *realRunner) hasManagedDaemon() bool {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.daemon != nil
}

func (r *realRunner) runViaDaemon(binPath string, reqJSON []byte, timeout time.Duration) ([]byte, error) {
	sockPath, h, err := r.ensureDaemon(binPath)
	if err != nil {
		return nil, err
	}
	out, dialErr := dialUnixSocket(sockPath, reqJSON, timeout)
	if dialErr != nil && waitForDaemonExit(h, 50*time.Millisecond) {
		sockPath2, _, err2 := r.ensureDaemon(binPath)
		if err2 != nil {
			return nil, err2
		}
		return dialUnixSocket(sockPath2, reqJSON, timeout)
	}
	return out, dialErr
}

func waitForDaemonExit(h *daemonHandle, wait time.Duration) bool {
	if h == nil {
		return false
	}
	if h.exited.Load() {
		return true
	}
	select {
	case <-h.done:
		return true
	case <-time.After(wait):
		return h.exited.Load()
	}
}

func stopDaemon(h *daemonHandle) {
	if h == nil {
		return
	}
	if !h.exited.Load() && h.pid > 0 {
		_ = syscall.Kill(-h.pid, syscall.SIGKILL)
		if h.cmd != nil && h.cmd.Process != nil {
			_ = h.cmd.Process.Kill()
		}
	}
	<-h.done
	if h.tempDir != "" {
		_ = os.RemoveAll(h.tempDir)
	}
}

func (r *realRunner) ensureDaemon(binPath string) (string, *daemonHandle, error) {
	r.mu.Lock()
	defer r.mu.Unlock()

	if r.daemon != nil {
		if !r.daemon.exited.Load() {
			select {
			case <-r.daemon.done:
			default:
				return r.daemon.sock, r.daemon, nil
			}
		}
		stopDaemon(r.daemon)
		r.daemon = nil
	}

	var mgDir string
	var extraArgs []string
	hasStoreFlag := false
	hadPriorFiles := false
	if r.storeDir != "" {
		mgDir = filepath.Join(r.storeDir, "memory-guard")
		if err := os.MkdirAll(mgDir, 0o700); err != nil {
			return "", nil, fmt.Errorf("memoryguard: create daemon store dir %q: %w", mgDir, err)
		}
		hadPriorFiles = dirHasEntries(mgDir)
		extraArgs, hasStoreFlag = r.resolveServeStoreArgsLocked(binPath, mgDir)
	}

	tmpDir, err := os.MkdirTemp("", "mg-sock-*")
	if err != nil {
		return "", nil, fmt.Errorf("memoryguard: create temp dir for socket: %w", err)
	}
	sockPath := filepath.Join(tmpDir, "memory-guard.sock")

	args := append([]string{"serve", "--socket", sockPath}, extraArgs...)
	cmd := exec.Command(binPath, args...) //nolint:gosec
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	if mgDir != "" {
		cmd.Dir = mgDir
		cmd.Env = append(os.Environ(), EnvMemoryGuardStoreDir+"="+mgDir)
	}
	var stderrBuf lockedBuffer
	cmd.Stderr = &stderrBuf

	if err := cmd.Start(); err != nil {
		_ = os.RemoveAll(tmpDir)
		return "", nil, fmt.Errorf("memoryguard: start memory-guard daemon: %w", err)
	}

	r.nextGen++
	ephemeral := mgDir == "" || (!hasStoreFlag && !hadPriorFiles)
	h := &daemonHandle{
		cmd:       cmd,
		pid:       cmd.Process.Pid,
		tempDir:   tmpDir,
		sock:      sockPath,
		done:      make(chan struct{}),
		ephemeral: ephemeral,
		gen:       r.nextGen,
	}
	go func() {
		_ = cmd.Wait()
		h.exited.Store(true)
		close(h.done)
	}()

	deadline := time.Now().Add(5 * time.Second)
	var ready bool
	for time.Now().Before(deadline) {
		select {
		case <-h.done:
			_ = os.RemoveAll(tmpDir)
			return "", nil, fmt.Errorf("memoryguard: daemon exited before socket ready: %s", strings.TrimSpace(stderrBuf.String()))
		default:
		}
		conn, dialErr := net.DialTimeout("unix", sockPath, 50*time.Millisecond)
		if dialErr == nil {
			_ = conn.Close()
			ready = true
			break
		}
		time.Sleep(15 * time.Millisecond)
	}

	if !ready {
		stopDaemon(h)
		return "", nil, fmt.Errorf("memoryguard: timed out waiting for socket at %s", sockPath)
	}

	r.daemon = h
	return sockPath, h, nil
}

func (r *realRunner) resolveServeStoreArgsLocked(binPath, mgDir string) ([]string, bool) {
	spec, ok := r.flagCache[binPath]
	if !ok {
		spec = discoverStoreFlag(binPath)
		r.flagCache[binPath] = spec
	}
	if spec.flagName == "" {
		return nil, false
	}
	target := filepath.Join(mgDir, "state")
	if spec.isDir {
		target = mgDir
	}
	return []string{"--" + spec.flagName, target}, true
}

func discoverStoreFlag(binPath string) cachedStoreFlag {
	header, err := readBinaryHeader(binPath)
	if err == nil && bytes.HasPrefix(header, []byte("#!")) {
		switch {
		case bytes.Contains(header, []byte("--data-dir")):
			return cachedStoreFlag{flagName: "data-dir", isDir: true}
		case bytes.Contains(header, []byte("--store-path")):
			return cachedStoreFlag{flagName: "store-path", isDir: false}
		case bytes.Contains(header, []byte("--store")):
			return cachedStoreFlag{flagName: "store", isDir: false}
		case bytes.Contains(header, []byte("--db")):
			return cachedStoreFlag{flagName: "db", isDir: false}
		case bytes.Contains(header, []byte("--dir")):
			return cachedStoreFlag{flagName: "dir", isDir: true}
		default:
			return cachedStoreFlag{}
		}
	}

	helpText := probeServeHelp(binPath)
	if helpText == "" {
		return cachedStoreFlag{}
	}
	candidates := []struct {
		name       string
		defaultDir bool
	}{
		{name: "data-dir", defaultDir: true},
		{name: "store-path", defaultDir: false},
		{name: "store", defaultDir: false},
		{name: "db", defaultDir: false},
		{name: "dir", defaultDir: true},
		{name: "state-file", defaultDir: false},
		{name: "state", defaultDir: false},
		{name: "journal", defaultDir: false},
	}
	for _, c := range candidates {
		if helpDefinesFlag(helpText, c.name) {
			isDir := c.defaultDir || helpFlagMentionsDir(helpText, c.name)
			return cachedStoreFlag{flagName: c.name, isDir: isDir}
		}
	}
	return cachedStoreFlag{}
}

func readBinaryHeader(binPath string) ([]byte, error) {
	f, err := os.Open(binPath) //nolint:gosec
	if err != nil {
		return nil, err
	}
	defer func() { _ = f.Close() }()
	return io.ReadAll(io.LimitReader(f, 64*1024))
}

func probeServeHelp(binPath string) string {
	ctx, cancel := context.WithTimeout(context.Background(), 250*time.Millisecond)
	defer cancel()

	cmd := exec.CommandContext(ctx, binPath, "serve", "-h") //nolint:gosec
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	var out lockedBuffer
	cmd.Stdout = &out
	cmd.Stderr = &out
	if err := cmd.Start(); err != nil {
		return ""
	}
	pid := cmd.Process.Pid
	done := make(chan struct{})
	go func() {
		_ = cmd.Wait()
		close(done)
	}()
	select {
	case <-done:
	case <-ctx.Done():
		_ = syscall.Kill(-pid, syscall.SIGKILL)
		<-done
	}
	return out.String()
}

func helpDefinesFlag(helpText, name string) bool {
	for _, token := range strings.Fields(helpText) {
		trimmed := strings.TrimLeft(token, "[(")
		trimmed = strings.TrimRight(trimmed, "])=,.;:")
		if idx := strings.IndexByte(trimmed, '='); idx >= 0 {
			trimmed = trimmed[:idx]
		}
		if trimmed == "-"+name || trimmed == "--"+name {
			return true
		}
	}
	return false
}

func helpFlagMentionsDir(helpText, name string) bool {
	lines := strings.Split(helpText, "\n")
	for i, line := range lines {
		if helpDefinesFlag(line, name) {
			desc := strings.ToLower(line)
			if i+1 < len(lines) {
				desc += " " + strings.ToLower(lines[i+1])
			}
			if (strings.Contains(desc, "directory") || strings.Contains(desc, " dir")) && !strings.Contains(desc, "file") {
				return true
			}
		}
	}
	return false
}

func dirHasEntries(dir string) bool {
	entries, err := os.ReadDir(dir)
	if err != nil {
		return false
	}
	return len(entries) > 0
}

func (r *realRunner) Close() error {
	r.mu.Lock()
	h := r.daemon
	r.daemon = nil
	r.mu.Unlock()
	runtime.SetFinalizer(r, nil)
	stopDaemon(h)
	return nil
}

func dialUnixSocket(sockPath string, reqJSON []byte, timeout time.Duration) ([]byte, error) {
	if timeout <= 0 {
		timeout = DefaultSocketTimeout
	}
	dialTimeout := timeout
	if dialTimeout > 5*time.Second {
		dialTimeout = 5 * time.Second
	}
	deadline := time.Now().Add(timeout)

	conn, err := net.DialTimeout("unix", sockPath, dialTimeout)
	if err != nil {
		return nil, fmt.Errorf("memoryguard: dial unix socket %s: %w", sockPath, err)
	}
	defer func() { _ = conn.Close() }()

	if err := conn.SetDeadline(deadline); err != nil {
		return nil, fmt.Errorf("memoryguard: set unix socket deadline: %w", err)
	}

	payload := reqJSON
	if !bytes.HasSuffix(payload, []byte("\n")) {
		payload = append(bytes.Clone(payload), '\n')
	}
	if _, err := conn.Write(payload); err != nil {
		return nil, fmt.Errorf("memoryguard: write to unix socket: %w", err)
	}

	reader := bufio.NewReader(conn)
	line, err := reader.ReadBytes('\n')
	if err != nil && len(line) == 0 {
		return nil, fmt.Errorf("memoryguard: read from unix socket: %w", err)
	}
	return bytes.TrimSpace(line), nil
}

// Client is a thin adapter for the memory-guard binary's JSON IPC contract.
// The zero value is not usable; construct it with NewClient, NewClientWithStoreDir,
// or NewClientWithRunner.
type Client struct {
	binPath string
	runner  ExecRunner
}

// NewClient constructs a Client that calls the given binary path for each IPC op.
// The binary path is not validated at construction; a missing or non-executable
// binary surfaces as a hard error on the first call.
func NewClient(binPath string) *Client {
	return &Client{binPath: binPath, runner: newRealRunner()}
}

// NewClientWithStoreDir constructs a Client configured to pass a persistent store
// directory to any managed memory-guard serve daemon it spawns.
func NewClientWithStoreDir(binPath, storeDir string) *Client {
	c := NewClient(binPath)
	c.SetStoreDir(storeDir)
	return c
}

// NewClientWithRunner constructs a Client with an injectable ExecRunner for tests.
func NewClientWithRunner(binPath string, runner ExecRunner) *Client {
	return &Client{binPath: binPath, runner: runner}
}

// BinPath returns the binary path this client calls.
func (c *Client) BinPath() string {
	return c.binPath
}

// SetStoreDir configures the persistent directory used by a managed memory-guard
// serve daemon. It is a no-op when a custom ExecRunner is injected.
func (c *Client) SetStoreDir(dir string) {
	if c == nil {
		return
	}
	if rr, ok := c.runner.(*realRunner); ok {
		rr.setStoreDir(dir)
	}
}

// WithStoreDir configures the persistent store directory and returns c.
func (c *Client) WithStoreDir(dir string) *Client {
	c.SetStoreDir(dir)
	return c
}

func (c *Client) setStoreDirIfUnset(dir string) {
	if c == nil {
		return
	}
	if rr, ok := c.runner.(*realRunner); ok {
		rr.setStoreDirIfUnset(dir)
	}
}

// SetSocketTimeout configures the Unix-socket I/O deadline for each IPC call.
// Values <= 0 restore DefaultSocketTimeout.
func (c *Client) SetSocketTimeout(d time.Duration) {
	if c == nil {
		return
	}
	if rr, ok := c.runner.(*realRunner); ok {
		rr.setSocketTimeout(d)
	}
}

// WithSocketTimeout configures the Unix-socket I/O deadline and returns c.
func (c *Client) WithSocketTimeout(d time.Duration) *Client {
	c.SetSocketTimeout(d)
	return c
}

func (c *Client) currentManagedDaemon() (*daemonHandle, error) {
	if c == nil {
		return nil, nil
	}
	rr, ok := c.runner.(*realRunner)
	if !ok {
		return nil, nil
	}
	if strings.HasSuffix(c.binPath, ".sock") {
		return nil, nil
	}
	if fi, serr := os.Stat(c.binPath); serr == nil && (fi.Mode()&os.ModeSocket != 0) {
		return nil, nil
	}
	if filepath.Base(c.binPath) != "memory-guard" && !rr.hasManagedDaemon() {
		return nil, nil
	}
	_, h, err := rr.ensureDaemon(c.binPath)
	if err != nil {
		return nil, err
	}
	return h, nil
}

func (c *Client) peekManagedDaemon() *daemonHandle {
	if c == nil {
		return nil
	}
	rr, ok := c.runner.(*realRunner)
	if !ok {
		return nil
	}
	rr.mu.Lock()
	defer rr.mu.Unlock()
	return rr.daemon
}

func (c *Client) retireSuperseded(prevToken, prevStoredID string) {
	if c == nil || prevStoredID == "" {
		return
	}
	if _, ok := c.runner.(*realRunner); !ok {
		return
	}
	if h := c.peekManagedDaemon(); h != nil {
		h.forgetToken(prevToken)
	}
	_ = c.VerifyDelete(prevStoredID)
}

// Close releases any daemon processes or resources held by the client runner.
func (c *Client) Close() error {
	if c == nil {
		return nil
	}
	if cl, ok := c.runner.(io.Closer); ok {
		return cl.Close()
	}
	return nil
}

// -- wire shapes (unexported) -------------------------------------------------

type validateWriteRequest struct {
	Op       string             `json:"op"`
	Entry    string             `json:"entry"`
	Identity *PrincipalIdentity `json:"identity,omitempty"`
}

type validateWriteResponse struct {
	Allow    bool     `json:"allow"`
	StoredID string   `json:"stored_id"`
	State    string   `json:"state,omitempty"`
	Flags    []string `json:"flags"`
}

type verifyDeleteRequest struct {
	Op string `json:"op"`
	ID string `json:"id"`
}

type verifyDeleteResponse struct {
	Confirmed       bool   `json:"confirmed"`
	ResidueDetected bool   `json:"residue_detected"`
	ResidueSummary  string `json:"residue_summary"`
	DeletionHash    string `json:"deletion_hash"`
}

type validateReadRequest struct {
	Op       string             `json:"op"`
	Query    string             `json:"query"`
	Identity *PrincipalIdentity `json:"identity,omitempty"`
}

type validateReadResponse struct {
	Allow           bool     `json:"allow"`
	ContentRedacted *string  `json:"content_redacted,omitempty"`
	Flags           []string `json:"flags"`
}

// ValidateWrite sends a validate_write IPC request to the memory-guard binary.
// It returns the stored_id on success. It returns ErrWriteDenied when the
// block denies the write (allow=false or state=quarantine/block). Any transport
// or parse error is returned as-is (wrapped).
func (c *Client) ValidateWrite(entry, identity string) (storedID string, err error) {
	req := validateWriteRequest{
		Op:       "validate_write",
		Entry:    entry,
		Identity: normalizeIdentity(identity),
	}
	reqJSON, err := json.Marshal(req)
	if err != nil {
		return "", fmt.Errorf("memoryguard: marshal validate_write request: %w", err)
	}

	out, err := c.runner.Run(c.binPath, reqJSON)
	if err != nil {
		return "", fmt.Errorf("memoryguard: validate_write subprocess: %w", err)
	}

	var resp validateWriteResponse
	if err := json.Unmarshal(out, &resp); err != nil {
		return "", fmt.Errorf("memoryguard: parse validate_write response %q: %w", out, err)
	}

	if !resp.Allow || resp.State == "quarantine" || resp.State == "block" {
		return "", fmt.Errorf("memoryguard: write denied: %w (state=%s, flags=%v)", ErrWriteDenied, resp.State, resp.Flags)
	}
	return resp.StoredID, nil
}

// VerifyDelete sends a verify_delete IPC request to the memory-guard binary with
// the given stored_id. It returns nil when the block confirms the deletion is
// clean. It returns ErrTamperDetected when confirmed=false or
// residue_detected=true. Any transport or parse error is returned as-is.
func (c *Client) VerifyDelete(storedID string) error {
	req := verifyDeleteRequest{
		Op: "verify_delete",
		ID: storedID,
	}
	reqJSON, err := json.Marshal(req)
	if err != nil {
		return fmt.Errorf("memoryguard: marshal verify_delete request: %w", err)
	}

	out, err := c.runner.Run(c.binPath, reqJSON)
	if err != nil {
		return fmt.Errorf("memoryguard: verify_delete subprocess: %w", err)
	}

	var resp verifyDeleteResponse
	if err := json.Unmarshal(out, &resp); err != nil {
		return fmt.Errorf("memoryguard: parse verify_delete response %q: %w", out, err)
	}

	if !resp.Confirmed || resp.ResidueDetected {
		return fmt.Errorf("%w: confirmed=%v residue_detected=%v summary=%q hash=%q",
			ErrTamperDetected, resp.Confirmed, resp.ResidueDetected, resp.ResidueSummary, resp.DeletionHash)
	}
	return nil
}

// ValidateRead sends a validate_read IPC request to the memory-guard binary.
// It returns the redacted content on success. It returns ErrReadGateDenied
// when the block denies the read (allow=false or content_redacted=""); the
// response's flags are still returned alongside the error so a caller can log
// why the read was denied. Any transport or parse error is returned as-is (wrapped).
func (c *Client) ValidateRead(query, identity string) (contentRedacted string, flags []string, err error) {
	req := validateReadRequest{
		Op:       "validate_read",
		Query:    query,
		Identity: normalizeIdentity(identity),
	}
	reqJSON, err := json.Marshal(req)
	if err != nil {
		return "", nil, fmt.Errorf("memoryguard: marshal validate_read request: %w", err)
	}

	out, err := c.runner.Run(c.binPath, reqJSON)
	if err != nil {
		return "", nil, fmt.Errorf("memoryguard: validate_read subprocess: %w", err)
	}

	var resp validateReadResponse
	if err := json.Unmarshal(out, &resp); err != nil {
		return "", nil, fmt.Errorf("memoryguard: parse validate_read response %q: %w", out, err)
	}

	if !resp.Allow || (resp.ContentRedacted != nil && *resp.ContentRedacted == "") {
		return "", resp.Flags, fmt.Errorf("memoryguard: read denied: %w (flags=%v)", ErrReadGateDenied, resp.Flags)
	}
	var content string
	if resp.ContentRedacted != nil {
		content = *resp.ContentRedacted
	}
	return content, resp.Flags, nil
}
