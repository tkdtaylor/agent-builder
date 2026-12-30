package execsandbox

import (
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/tkdtaylor/agent-builder/internal/sandbox"
)

// TestTC185_01_ExecSandboxQuotesAllMetacharacters verifies that execsandbox
// single-quotes every command argument unconditionally (escaping internal
// single quotes as '\'') so whitespace-free metacharacters cannot inject
// shell operators into /payload.sh.
// TC-185-01 (REQ-185-01).
func TestTC185_01_ExecSandboxQuotesAllMetacharacters(t *testing.T) {
	workDir := t.TempDir()
	pwnPath := filepath.Join(workDir, "pwn")
	redirPath := filepath.Join(workDir, "x")

	// Include whitespace-free arguments containing ;, |, &, >, <, (, ), *, ?, [, ], #, ~, \r, and ',
	// as well as the spec example argument with spaces.
	cmdArgs := []string{
		"printf",
		"%s\n",
		"safe;touch " + pwnPath,
		"safe;date>" + pwnPath,
		"a|b",
		"a&b",
		"c>" + redirPath,
		"d</dev/null",
		"(sub)",
		"glob*?[a]",
		"#comment",
		"~root",
		"cr\rval",
		"it's",
	}

	recorded := recordRunRequest(t, sandbox.Request{
		Command:  cmdArgs,
		Worktree: workDir,
	})

	expectedParts := make([]string, len(cmdArgs))
	for i, arg := range cmdArgs {
		expectedParts[i] = "'" + strings.ReplaceAll(arg, "'", "'\\''") + "'"
		if !strings.HasPrefix(expectedParts[i], "'") || !strings.HasSuffix(expectedParts[i], "'") {
			t.Fatalf("TC-185-01: expected single-quoted token for %q, got %q", arg, expectedParts[i])
		}
	}
	wantPayload := strings.Join(expectedParts, " ")
	if recorded.Run.Payload != wantPayload {
		t.Fatalf("TC-185-01: payload mismatch:\n got: %q\nwant: %q", recorded.Run.Payload, wantPayload)
	}

	// Execute the generated payload under /bin/sh -c inside workDir and confirm
	// literal output with zero side-effect files created.
	shCmd := exec.Command("/bin/sh", "-c", recorded.Run.Payload)
	shCmd.Dir = workDir
	out, err := shCmd.CombinedOutput()
	if err != nil {
		t.Fatalf("TC-185-01: executing rendered payload failed: %v (output: %q)", err, string(out))
	}

	wantStdout := strings.Join(cmdArgs[2:], "\n") + "\n"
	if string(out) != wantStdout {
		t.Fatalf("TC-185-01: rendered payload stdout = %q, want %q", string(out), wantStdout)
	}

	if _, statErr := os.Stat(pwnPath); !os.IsNotExist(statErr) {
		t.Fatalf("TC-185-01: side-effect file %q should not exist (err=%v)", pwnPath, statErr)
	}
	if _, statErr := os.Stat(redirPath); !os.IsNotExist(statErr) {
		t.Fatalf("TC-185-01: redirect file %q should not exist (err=%v)", redirPath, statErr)
	}
}

// TestTC185_02_ExecSandboxPreservesPositionalArgsAndCeilingsSubUnitLimits
// verifies (a) sh -c positional parameters ($0, $1, ...) are preserved and
// single-quoted rather than dropped, and (b) positive sub-1MiB MemoryBytes and
// sub-1s WallClockTimeout values ceiling-round to 1 rather than truncating to 0.
// TC-185-02 (REQ-185-01).
func TestTC185_02_ExecSandboxPreservesPositionalArgsAndCeilingsSubUnitLimits(t *testing.T) {
	t.Run("preserves_sh_c_positional_arguments", func(t *testing.T) {
		workDir := t.TempDir()
		pwnPath := filepath.Join(workDir, "injected")

		for _, tc := range []struct {
			name string
			cmd  []string
			want string
		}{
			{
				name: "sh -c with positional args",
				cmd:  []string{"sh", "-c", "printf '%s:%s' \"$0\" \"$1\"", "arg0", "arg1;id"},
				want: "arg0:arg1;id",
			},
			{
				name: "bare -c probe form with positional args and metacharacters",
				cmd:  []string{"-c", "printf '%s:%s' \"$0\" \"$1\"", "arg0", "arg1;date>" + pwnPath},
				want: "arg0:arg1;date>" + pwnPath,
			},
		} {
			t.Run(tc.name, func(t *testing.T) {
				recorded := recordRunRequest(t, sandbox.Request{
					Command:  tc.cmd,
					Worktree: workDir,
				})
				if !strings.Contains(recorded.Run.Payload, "'arg0'") {
					t.Fatalf("TC-185-02: expected quoted 'arg0' in payload %q", recorded.Run.Payload)
				}

				shCmd := exec.Command("/bin/sh", "-c", recorded.Run.Payload)
				shCmd.Dir = workDir
				out, err := shCmd.CombinedOutput()
				if err != nil {
					t.Fatalf("TC-185-02: payload execution failed: %v (output: %q)", err, string(out))
				}
				if string(out) != tc.want {
					t.Fatalf("TC-185-02: stdout = %q, want %q", string(out), tc.want)
				}
				if _, statErr := os.Stat(pwnPath); !os.IsNotExist(statErr) {
					t.Fatalf("TC-185-02: positional arg metacharacter executed side effect at %q", pwnPath)
				}
			})
		}
	})

	t.Run("ceiling_rounds_sub_unit_limits", func(t *testing.T) {
		workDir := t.TempDir()
		recorded := recordRunRequest(t, sandbox.Request{
			Command:  []string{"echo", "limits"},
			Worktree: workDir,
			Limits: sandbox.Limits{
				MemoryBytes:      512 * 1024,
				WallClockTimeout: 500 * time.Millisecond,
			},
		})

		if recorded.Run.Profile.Limits.MemoryMB != 1 {
			t.Fatalf("TC-185-02: memory_mb = %d, want 1 (must not truncate sub-1MiB to 0)", recorded.Run.Profile.Limits.MemoryMB)
		}
		if recorded.Run.Profile.Limits.TimeoutSec != 1 {
			t.Fatalf("TC-185-02: timeout_sec = %d, want 1 (must not truncate sub-1s to 0)", recorded.Run.Profile.Limits.TimeoutSec)
		}
	})

	t.Run("allowlist_comments_and_multi_port_hosts", func(t *testing.T) {
		workDir := t.TempDir()
		recorded := recordRunRequest(t, sandbox.Request{
			Command:  []string{"-c", "true"},
			Worktree: workDir,
			Limits: sandbox.Limits{
				EgressAllowlist: []string{
					"# comment line",
					"   ",
					"api.github.com:443 # github https",
					"api.github.com:8443 # github alt https",
				},
			},
		})

		netCap := findCapability(recorded, "NetConnect")
		if netCap == nil {
			t.Fatalf("TC-185-02: expected NetConnect capability")
		}
		if len(netCap.Allowlist) != 2 || netCap.Allowlist[0] != "api.github.com:443" || netCap.Allowlist[1] != "api.github.com:8443" {
			t.Fatalf("TC-185-02: unexpected NetConnect allowlist: %v", netCap.Allowlist)
		}
		if got, ok := recorded.Wiring.OriginMap["api.github.com"]; !ok || got != ([2]string{"api.github.com", "443"}) {
			t.Fatalf("TC-185-02: primary origin_map entry missing or wrong: %v", recorded.Wiring.OriginMap)
		}
		if got, ok := recorded.Wiring.OriginMap["api.github.com:8443"]; !ok || got != ([2]string{"api.github.com", "8443"}) {
			t.Fatalf("TC-185-02: secondary port origin_map entry missing or wrong: %v", recorded.Wiring.OriginMap)
		}
	})
}

// TestTC185_03_ExecSandboxTerminatesHungBlockBinaryOnTimeout verifies that a
// hung exec-sandbox block binary (and any child in its process group) is
// terminated and reaped promptly when WallClockTimeout expires.
// TC-185-03 (REQ-185-01).
func TestTC185_03_ExecSandboxTerminatesHungBlockBinaryOnTimeout(t *testing.T) {
	tempDir := t.TempDir()
	workDir := filepath.Join(tempDir, "work")
	if err := os.MkdirAll(workDir, 0o755); err != nil {
		t.Fatalf("failed to create workDir: %v", err)
	}

	pidFile := filepath.Join(tempDir, "pids.txt")
	hungBin := filepath.Join(tempDir, "hung-exec-sandbox")
	script := fmt.Sprintf(`#!/bin/sh
sleep 30 &
child_pid=$!
printf '%%d %%d\n' "$$" "$child_pid" > %q
wait "$child_pid"
`, pidFile)
	if err := os.WriteFile(hungBin, []byte(script), 0o755); err != nil {
		t.Fatalf("failed to write hung block binary: %v", err)
	}

	runner := New(hungBin)
	start := time.Now()
	_, exitCode, err := runner.Run(sandbox.Request{
		Command:  []string{"echo", "hi"},
		Worktree: workDir,
		Limits: sandbox.Limits{
			WallClockTimeout: 100 * time.Millisecond,
		},
	})
	elapsed := time.Since(start)

	if err == nil {
		t.Fatalf("TC-185-03: expected non-nil timeout error, got nil")
	}
	if !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("TC-185-03: expected error wrapping context.DeadlineExceeded, got: %v", err)
	}
	if exitCode != -1 {
		t.Fatalf("TC-185-03: expected exit code -1 on timeout, got %d", exitCode)
	}
	if elapsed >= 2*time.Second {
		t.Fatalf("TC-185-03: Run took %v, expected < 2s", elapsed)
	}

	pidBytes, readErr := os.ReadFile(pidFile)
	if readErr != nil {
		t.Fatalf("TC-185-03: expected pid file %q to be written before timeout: %v", pidFile, readErr)
	}
	fields := strings.Fields(string(pidBytes))
	if len(fields) != 2 {
		t.Fatalf("TC-185-03: unexpected pid file contents: %q", string(pidBytes))
	}
	for _, field := range fields {
		pid, parseErr := strconv.Atoi(field)
		if parseErr != nil {
			t.Fatalf("TC-185-03: invalid pid %q: %v", field, parseErr)
		}
		waitForProcessGone185(t, pid)
	}
}

// TestTC185_08_ExecSandboxRegressionContracts verifies newline allowlist
// rejection and nonexistent fallback gate-tools stat handling under -race.
// TC-185-08 (REQ-185-04).
func TestTC185_08_ExecSandboxRegressionContracts(t *testing.T) {
	tempDir := t.TempDir()
	stubBin := filepath.Join(tempDir, "stub-exec-sandbox")
	recordPath := filepath.Join(tempDir, "request.json")
	createStubBinary(t, stubBin, recordPath, "")

	runner := New(stubBin)
	for _, badEntry := range []string{
		"api.github.com:443\nevil.example.com:80",
		"api.github.com:443\revil.example.com:80",
	} {
		_, _, err := runner.Run(sandbox.Request{
			Command:  []string{"-c", "true"},
			Worktree: tempDir,
			Limits: sandbox.Limits{
				EgressAllowlist: []string{badEntry},
			},
		})
		if err == nil {
			t.Fatalf("TC-185-08: expected newline allowlist entry %q to fail closed", badEntry)
		}
	}

	// discoverGateTools must fail rather than returning a nonexistent fallback path
	// when AGENT_BUILDER_GATE_TOOLS is unset and repoRoot has no gate-tools directory.
	t.Setenv("AGENT_BUILDER_GATE_TOOLS", "")
	if got, err := discoverGateTools(tempDir); err == nil {
		t.Fatalf("TC-185-08: expected error for missing fallback gate-tools dir, got path %q", got)
	}
}

func waitForProcessGone185(t *testing.T, pid int) {
	t.Helper()
	deadline := time.Now().Add(1 * time.Second)
	for time.Now().Before(deadline) {
		err := syscall.Kill(pid, 0)
		if errors.Is(err, syscall.ESRCH) {
			return
		}
		time.Sleep(10 * time.Millisecond)
	}
	t.Fatalf("process %d is still alive after timeout teardown", pid)
}
