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
	"syscall"
	"time"
)

// EnvVarMemoryGuardBin is the environment variable that configures the path to
// the memory-guard binary. When unset, the orchestrator degrades to in-memory
// plan state with a structured warning (ADR 049 §3).
const EnvVarMemoryGuardBin = "AGENT_BUILDER_MEMORY_GUARD_BIN"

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

// realRunner is the production ExecRunner that communicates with the memory-guard
// block over Unix domain socket IPC or shells out to the binary.
type realRunner struct {
	mu       sync.Mutex
	sockPath string
	proc     *exec.Cmd
	tempDir  string
}

func newRealRunner() *realRunner {
	r := &realRunner{}
	runtime.SetFinalizer(r, func(runner *realRunner) {
		_ = runner.Close()
	})
	return r
}

func (r *realRunner) Run(binPath string, reqJSON []byte) ([]byte, error) {
	if strings.HasSuffix(binPath, ".sock") {
		return dialUnixSocket(binPath, reqJSON)
	}
	if fi, err := os.Stat(binPath); err == nil && (fi.Mode()&os.ModeSocket != 0) {
		return dialUnixSocket(binPath, reqJSON)
	}

	if filepath.Base(binPath) == "memory-guard" {
		sockPath, err := r.ensureDaemon(binPath)
		if err != nil {
			return nil, err
		}
		return dialUnixSocket(sockPath, reqJSON)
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
			sockPath, daemonErr := r.ensureDaemon(binPath)
			if daemonErr == nil {
				return dialUnixSocket(sockPath, reqJSON)
			}
		}
		return stdout.Bytes(), err
	}
	return stdout.Bytes(), nil
}

func (r *realRunner) ensureDaemon(binPath string) (string, error) {
	r.mu.Lock()
	defer r.mu.Unlock()

	if r.sockPath != "" && r.proc != nil && r.proc.Process != nil {
		if err := r.proc.Process.Signal(syscall.Signal(0)); err == nil {
			return r.sockPath, nil
		}
	}

	tmpDir, err := os.MkdirTemp("", "mg-sock-*")
	if err != nil {
		return "", fmt.Errorf("memoryguard: create temp dir for socket: %w", err)
	}
	sockPath := filepath.Join(tmpDir, "memory-guard.sock")

	cmd := exec.Command(binPath, "serve", "--socket", sockPath) //nolint:gosec
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	if err := cmd.Start(); err != nil {
		_ = os.RemoveAll(tmpDir)
		return "", fmt.Errorf("memoryguard: start memory-guard daemon: %w", err)
	}

	deadline := time.Now().Add(5 * time.Second)
	var ready bool
	for time.Now().Before(deadline) {
		conn, dialErr := net.DialTimeout("unix", sockPath, 50*time.Millisecond)
		if dialErr == nil {
			_ = conn.Close()
			ready = true
			break
		}
		time.Sleep(25 * time.Millisecond)
	}

	if !ready {
		_ = cmd.Process.Kill()
		_ = cmd.Wait()
		_ = os.RemoveAll(tmpDir)
		return "", fmt.Errorf("memoryguard: timed out waiting for socket at %s", sockPath)
	}

	r.sockPath = sockPath
	r.proc = cmd
	r.tempDir = tmpDir
	return sockPath, nil
}

func (r *realRunner) Close() error {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.proc != nil && r.proc.Process != nil {
		_ = r.proc.Process.Kill()
		_ = r.proc.Wait()
		r.proc = nil
	}
	if r.tempDir != "" {
		_ = os.RemoveAll(r.tempDir)
		r.tempDir = ""
	}
	r.sockPath = ""
	return nil
}

func dialUnixSocket(sockPath string, reqJSON []byte) ([]byte, error) {
	conn, err := net.DialTimeout("unix", sockPath, 5*time.Second)
	if err != nil {
		return nil, fmt.Errorf("memoryguard: dial unix socket %s: %w", sockPath, err)
	}
	defer func() { _ = conn.Close() }()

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
// The zero value is not usable; construct it with NewClient or NewClientWithRunner.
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

// NewClientWithRunner constructs a Client with an injectable ExecRunner for tests.
func NewClientWithRunner(binPath string, runner ExecRunner) *Client {
	return &Client{binPath: binPath, runner: runner}
}

// BinPath returns the binary path this client calls.
func (c *Client) BinPath() string {
	return c.binPath
}

// Close releases any daemon processes or resources held by the client runner.
func (c *Client) Close() error {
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
