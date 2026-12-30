package executor

import (
	"errors"
	"fmt"
	"os/exec"
	"strings"
	"syscall"
	"time"

	"github.com/tkdtaylor/agent-builder/internal/sandbox"
)

// ErrSandboxRunnerRequired is returned when an autonomous CLI executor with
// dangerous permission-bypass capabilities (AntigravityCLI, CodexCLI) is
// invoked directly on the host without a configured sandbox.Runner or an
// explicit unsandboxed test seam.
var ErrSandboxRunnerRequired = errors.New("executor: sandbox runner required for autonomous CLI execution")

// scrubHostSecretsFromEnv removes ambient host secrets (Telegram tokens, GitHub
// and Git tokens, Vault master keys, signing keys, and unrelated provider API
// keys) from base so host credentials never leak into executor subprocesses.
func scrubHostSecretsFromEnv(base []string, extraBlockedNames ...string) []string {
	blockedExact := make(map[string]struct{}, len(sandbox.HostSecretEnvNames)+len(extraBlockedNames))
	for _, k := range sandbox.HostSecretEnvNames {
		blockedExact[k] = struct{}{}
	}
	for _, k := range extraBlockedNames {
		if k != "" {
			blockedExact[k] = struct{}{}
		}
	}

	out := make([]string, 0, len(base))
	for _, entry := range base {
		eq := strings.IndexByte(entry, '=')
		if eq <= 0 {
			continue
		}
		key := entry[:eq]
		if _, blocked := blockedExact[key]; blocked {
			continue
		}
		if strings.HasPrefix(key, "AGENT_BUILDER_TELEGRAM_") ||
			strings.HasPrefix(key, "AGENT_BUILDER_VAULT_") ||
			strings.HasPrefix(key, "AGENT_BUILDER_POLICY_") ||
			strings.HasPrefix(key, "AGENT_BUILDER_AUDIT_") ||
			strings.HasPrefix(key, "AGENT_BUILDER_REGISTRY_") {
			continue
		}
		out = append(out, entry)
	}
	return out
}

// configureHostCmdProcessGroup places a host-executed subprocess in its own
// process group so context cancellation terminates any grandchild processes.
func configureHostCmdProcessGroup(cmd *exec.Cmd) {
	if cmd == nil || cmd.SysProcAttr != nil {
		return
	}
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	cmd.WaitDelay = 200 * time.Millisecond
	cmd.Cancel = func() error {
		if cmd.Process == nil {
			return nil
		}
		return syscall.Kill(-cmd.Process.Pid, syscall.SIGKILL)
	}
}

func formatSandboxFailure(runErr error, exitCode int) error {
	if runErr != nil {
		return runErr
	}
	return fmt.Errorf("sandbox command exited with code %d", exitCode)
}
