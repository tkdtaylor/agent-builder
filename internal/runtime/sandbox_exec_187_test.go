package runtime

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/tkdtaylor/agent-builder/internal/registry"
	"github.com/tkdtaylor/agent-builder/internal/supervisor"
)

type loggedExecSandboxReq187 struct {
	Run struct {
		Payload    string            `json:"payload"`
		Workdir    string            `json:"workdir"`
		Env        map[string]string `json:"env"`
		Tier       string            `json:"tier"`
		SecretRefs []string          `json:"secret_refs"`
		Profile    struct {
			Capabilities []struct {
				Type      string   `json:"type"`
				Allowlist []string `json:"allowlist"`
			} `json:"capabilities"`
			Limits struct {
				TimeoutSec int `json:"timeout_sec"`
			} `json:"limits"`
		} `json:"profile"`
	} `json:"run"`
	Wiring struct {
		VaultSocket   string `json:"vault_socket"`
		InjectionMode string `json:"injection_mode"`
	} `json:"wiring"`
}

const recordingExecSandboxSrc187 = `package main

import (
	"encoding/json"
	"io"
	"os"
	"path/filepath"
	"strings"
)

type incomingReq struct {
	Run struct {
		Payload string ` + "`json:\"payload\"`" + `
		Workdir string ` + "`json:\"workdir\"`" + `
		Tier    string ` + "`json:\"tier\"`" + `
	} ` + "`json:\"run\"`" + `
}

func main() {
	data, _ := io.ReadAll(os.Stdin)
	if logPath := os.Getenv("FAKE_EXEC_SANDBOX_LOG_187"); logPath != "" {
		if f, err := os.OpenFile(logPath, os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0o600); err == nil {
			_, _ = f.Write(data)
			_, _ = f.WriteString("\n")
			_ = f.Close()
		}
	}

	var req incomingReq
	_ = json.Unmarshal(data, &req)
	tier := req.Run.Tier
	if tier == "" {
		tier = "bubblewrap"
	}

	stdout := ""
	payload := req.Run.Payload

	// Simulate claude -p writing produced-branch.txt at the path named in its prompt.
	if strings.Contains(payload, "exec claude -p ") {
		marker := "When finished, write only the produced branch name to this file:\n"
		if idx := strings.Index(payload, marker); idx >= 0 {
			rest := payload[idx+len(marker):]
			if nl := strings.IndexByte(rest, '\n'); nl >= 0 {
				branchPath := strings.Trim(rest[:nl], "' ")
				_ = os.MkdirAll(filepath.Dir(branchPath), 0o755)
				_ = os.WriteFile(branchPath, []byte("task/187-claude\n"), 0o644)
			}
		}
	}

	// Simulate agy --print modifying the worktree and emitting BRANCH: on stdout.
	if strings.Contains(payload, "exec agy --print ") {
		if req.Run.Workdir != "" {
			_ = os.WriteFile(filepath.Join(req.Run.Workdir, "agy_edit.go"), []byte("package fixture\n\nconst Edited = true\n"), 0o644)
		}
		stdout = "Implemented change.\nBRANCH: task/187-agy\n"
	}

	resp := map[string]any{
		"exit_code": 0,
		"stdout":    stdout,
		"stderr":    "",
		"sandbox_status": map[string]any{
			"sandbox_id":       "sbx-187",
			"tier":             tier,
			"status":           "clean",
			"duration_ms":      2,
			"secrets_injected": []string{},
			"limits": map[string]any{
				"degraded": []string{},
			},
		},
	}
	_ = json.NewEncoder(os.Stdout).Encode(resp)
}
`

const fakePolicyAndVaultDaemonSrc187 = `package main

import (
	"bufio"
	"encoding/json"
	"flag"
	"net"
	"os"
	"strings"
)

func main() {
	if len(os.Args) < 2 || os.Args[1] != "serve" {
		os.Exit(2)
	}
	fs := flag.NewFlagSet("serve", flag.ExitOnError)
	sock := fs.String("socket", "", "")
	_ = fs.String("allow", "", "")
	_ = fs.String("store-path", "", "")
	_ = fs.Parse(os.Args[2:])
	if *sock == "" {
		os.Exit(2)
	}

	ln, err := net.Listen("unix", *sock)
	if err != nil {
		os.Exit(1)
	}
	defer func() { _ = ln.Close() }()

	for {
		conn, err := ln.Accept()
		if err != nil {
			return
		}
		go handle(conn)
	}
}

func handle(c net.Conn) {
	defer func() { _ = c.Close() }()
	line, err := bufio.NewReader(c).ReadBytes('\n')
	if err != nil && len(line) == 0 {
		return
	}
	var req map[string]any
	if err := json.Unmarshal(line, &req); err != nil {
		return
	}
	op, _ := req["op"].(string)
	var resp any
	switch strings.TrimSpace(op) {
	case "ping":
		resp = map[string]any{"ok": true}
	case "put":
		resp = map[string]any{"ok": true}
	case "resolve":
		resp = map[string]any{
			"handle":         "vault:handle:187-brokered",
			"ttl":            60,
			"injection_mode": "proxy",
		}
	case "decide":
		resp = map[string]any{
			"decision": "allow",
			"context": map[string]any{
				"reason": "policy allow with gvisor",
				"obligations": []map[string]any{
					{"type": "tier_select", "value": "gvisor"},
				},
			},
		}
	default:
		resp = map[string]any{"ok": true}
	}
	out, _ := json.Marshal(resp)
	out = append(out, '\n')
	_, _ = c.Write(out)
}
`

func compileHelperBin187(t *testing.T, name, src string) string {
	t.Helper()
	dir := t.TempDir()
	srcPath := filepath.Join(dir, "main.go")
	if err := os.WriteFile(srcPath, []byte(src), 0o600); err != nil {
		t.Fatalf("write %s source: %v", name, err)
	}
	binPath := filepath.Join(dir, name)
	if out, err := exec.Command("go", "build", "-o", binPath, srcPath).CombinedOutput(); err != nil {
		t.Fatalf("compile %s: %v\n%s", name, err, string(out))
	}
	return binPath
}

func newGitGoFixtureWorktree187(t *testing.T) (taskRoot, worktree, gitShim, ghShim string) {
	t.Helper()
	taskRoot = t.TempDir()
	for _, rel := range []string{"docs/plans", "docs/tasks/backlog", "docs/tasks/active", "docs/tasks/completed"} {
		if err := os.MkdirAll(filepath.Join(taskRoot, rel), 0o755); err != nil {
			t.Fatalf("mkdir %s: %v", rel, err)
		}
	}
	if err := os.WriteFile(filepath.Join(taskRoot, "docs/plans/roadmap.md"), []byte("# Roadmap\n"), 0o644); err != nil {
		t.Fatalf("write roadmap.md: %v", err)
	}

	worktree = t.TempDir()
	if err := os.WriteFile(filepath.Join(worktree, "go.mod"), []byte("module example.com/fixture187\n\ngo 1.22\n"), 0o644); err != nil {
		t.Fatalf("write go.mod: %v", err)
	}
	if err := os.WriteFile(filepath.Join(worktree, "go.sum"), []byte("example.com/dep v1.0.0 h1:fakehash=\n"), 0o644); err != nil {
		t.Fatalf("write go.sum: %v", err)
	}
	if err := os.WriteFile(filepath.Join(worktree, "fixture.go"), []byte("package fixture\n\nfunc Add(a, b int) int { return a + b }\n"), 0o644); err != nil {
		t.Fatalf("write fixture.go: %v", err)
	}

	runGit := func(args ...string) {
		cmd := exec.Command("git", args...)
		cmd.Dir = worktree
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("git %v: %v\n%s", args, err, string(out))
		}
	}
	runGit("init", "--initial-branch=main", ".")
	runGit("add", "-A")
	runGit("-c", "user.name=test", "-c", "user.email=test@local", "commit", "-m", "initial")

	shimDir := t.TempDir()
	gitShim = filepath.Join(shimDir, "fake-git")
	if err := os.WriteFile(gitShim, []byte("#!/bin/sh\nexit 0\n"), 0o755); err != nil {
		t.Fatalf("write fake git: %v", err)
	}
	ghShim = filepath.Join(shimDir, "fake-gh")
	ghScript := "#!/bin/sh\nif [ \"$1\" = \"pr\" ] && [ \"$2\" = \"view\" ]; then exit 1; fi\nprintf 'https://github.com/acme/fixture187/pull/1\\n'\n"
	if err := os.WriteFile(ghShim, []byte(ghScript), 0o755); err != nil {
		t.Fatalf("write fake gh: %v", err)
	}
	return taskRoot, worktree, gitShim, ghShim
}

func readLoggedSandboxRequests187(t *testing.T, logPath string) []loggedExecSandboxReq187 {
	t.Helper()
	raw, err := os.ReadFile(logPath)
	if err != nil {
		t.Fatalf("read exec-sandbox log %s: %v", logPath, err)
	}
	var out []loggedExecSandboxReq187
	for _, line := range strings.Split(strings.TrimSpace(string(raw)), "\n") {
		if strings.TrimSpace(line) == "" {
			continue
		}
		var req loggedExecSandboxReq187
		if err := json.Unmarshal([]byte(line), &req); err != nil {
			t.Fatalf("unmarshal logged RunRequest %q: %v", line, err)
		}
		out = append(out, req)
	}
	return out
}

func hasOutboundCapability187(req loggedExecSandboxReq187, hostPort string) bool {
	for _, c := range req.Run.Profile.Capabilities {
		if c.Type == "NetConnect" {
			for _, allowed := range c.Allowlist {
				if allowed == hostPort {
					return true
				}
			}
		}
	}
	return false
}

// TC-187-01: runtime.Run executes CLI executors (claude-cli and antigravity-cli)
// inside sandbox.Runner with populated Limits (WallClockTimeout and egress
// allowlist), policy Tier ("gvisor"), and Vault RunWiring ("proxy" + brokered handles).
func TestTC187_01_RuntimeExecutesCLIExecutorsInsideSandboxRunner(t *testing.T) {
	t.Setenv("VAULT_MASTER_KEY", strings.Repeat("cd", 32))
	t.Setenv("ANTHROPIC_API_KEY", "sk-real-secret-187")

	execSandboxBin := compileHelperBin187(t, "exec-sandbox", recordingExecSandboxSrc187)
	daemonBin := compileHelperBin187(t, "fake-daemon-187", fakePolicyAndVaultDaemonSrc187)

	t.Run("claude_cli_entry", func(t *testing.T) {
		taskRoot, worktree, gitShim, ghShim := newGitGoFixtureWorktree187(t)
		logPath := filepath.Join(t.TempDir(), "claude-requests.jsonl")
		t.Setenv("FAKE_EXEC_SANDBOX_LOG_187", logPath)

		origCatalog := buildCatalog
		t.Cleanup(func() { buildCatalog = origCatalog })
		buildCatalog = func(_ Config) (*registry.Catalog, error) {
			cat := registry.NewCatalog()
			cat.RegisterEntry(registry.RegistryEntry{
				ID:             "claude-cloud-187",
				Harness:        registry.HarnessClaudeCLI,
				ModelID:        "claude-sonnet-4-5",
				CapabilityTier: 2,
				CostWeight:     1,
				SecretRef:      "anthropic-secret",
				Availability:   registry.Availability{Status: registry.AvailStatusAvailable},
			})
			return cat, nil
		}

		cfg := Config{
			TaskRoot:        taskRoot,
			Worktree:        worktree,
			ExecSandboxBin:  execSandboxBin,
			PolicyBin:       daemonBin,
			VaultBin:        daemonBin,
			ClaudeToken:     "sk-real-secret-187",
			GitToken:        "ghp-git-secret-187",
			RunTimeout:      12 * time.Second,
			MaxAttempts:     1,
			EgressAllowlist: []string{"api.anthropic.com:443", "api.github.com:443"},
			PublishRemote:   "origin",
			GitCLI:          gitShim,
			GitHubCLI:       ghShim,
			DispatchedTask: &supervisor.Task{
				ID:   "187-claude",
				Repo: "acme/fixture187",
				Spec: "implement Add",
			},
		}

		var out bytes.Buffer
		if err := Run(context.Background(), cfg, &out); err != nil {
			t.Fatalf("TC-187-01 (claude-cli): runtime.Run failed: %v (stdout=%q)", err, out.String())
		}

		reqs := readLoggedSandboxRequests187(t, logPath)
		var claudeReq *loggedExecSandboxReq187
		for i := range reqs {
			if strings.Contains(reqs[i].Run.Payload, "exec claude -p ") {
				claudeReq = &reqs[i]
				break
			}
		}
		if claudeReq == nil {
			t.Fatalf("TC-187-01: exec-sandbox did not receive `claude -p ...` RunRequest; logged %d requests", len(reqs))
		}
		if strings.Contains(claudeReq.Run.Payload, "ghp-git-secret-187") || strings.Contains(claudeReq.Run.Payload, strings.Repeat("cd", 32)) {
			t.Fatalf("TC-187-01: Vault-brokered publication token or VAULT_MASTER_KEY leaked into claude sandbox payload: %q", claudeReq.Run.Payload)
		}
		if !strings.Contains(claudeReq.Run.Payload, "ANTHROPIC_API_KEY=sk-real-secret-187") || strings.Contains(claudeReq.Run.Payload, "vault-proxy-managed") {
			t.Fatalf("TC-187-01: claude sandbox payload missing working provider credential ANTHROPIC_API_KEY: %q", claudeReq.Run.Payload)
		}
		if claudeReq.Run.Tier != "gvisor" {
			t.Fatalf("TC-187-01: claude RunRequest tier = %q, want gvisor", claudeReq.Run.Tier)
		}
		if claudeReq.Wiring.VaultSocket == "" || claudeReq.Wiring.InjectionMode != "proxy" || len(claudeReq.Run.SecretRefs) == 0 {
			t.Fatalf("TC-187-01: claude RunRequest wiring=%+v secret_refs=%v, want active proxy socket + brokered handles", claudeReq.Wiring, claudeReq.Run.SecretRefs)
		}
		if claudeReq.Run.Profile.Limits.TimeoutSec != 12 {
			t.Fatalf("TC-187-01: claude RunRequest timeout_sec = %d, want 12", claudeReq.Run.Profile.Limits.TimeoutSec)
		}
		if !hasOutboundCapability187(*claudeReq, "api.anthropic.com:443") || !hasOutboundCapability187(*claudeReq, "api.github.com:443") {
			t.Fatalf("TC-187-01: claude RunRequest capabilities missing egress allowlist: %+v", claudeReq.Run.Profile.Capabilities)
		}
	})

	t.Run("antigravity_cli_entry", func(t *testing.T) {
		taskRoot, worktree, gitShim, ghShim := newGitGoFixtureWorktree187(t)
		logPath := filepath.Join(t.TempDir(), "agy-requests.jsonl")
		t.Setenv("FAKE_EXEC_SANDBOX_LOG_187", logPath)

		origCatalog := buildCatalog
		t.Cleanup(func() { buildCatalog = origCatalog })
		buildCatalog = func(_ Config) (*registry.Catalog, error) {
			cat := registry.NewCatalog()
			cat.RegisterEntry(registry.RegistryEntry{
				ID:             "agy-sub-187",
				Harness:        registry.HarnessAntigravityCLI,
				ModelID:        "gemini-2.5-pro",
				CapabilityTier: 2,
				CostWeight:     1,
				SecretRef:      "",
				Availability:   registry.Availability{Status: registry.AvailStatusAvailable},
			})
			return cat, nil
		}

		cfg := Config{
			TaskRoot:        taskRoot,
			Worktree:        worktree,
			ExecSandboxBin:  execSandboxBin,
			PolicyBin:       daemonBin,
			VaultBin:        daemonBin,
			GitToken:        "ghp-git-secret-187",
			RunTimeout:      15 * time.Second,
			MaxAttempts:     1,
			EgressAllowlist: []string{"generativelanguage.googleapis.com:443", "api.github.com:443"},
			PublishRemote:   "origin",
			GitCLI:          gitShim,
			GitHubCLI:       ghShim,
			DispatchedTask: &supervisor.Task{
				ID:   "187-agy",
				Repo: "acme/fixture187",
				Spec: "implement Edited",
			},
		}

		var out bytes.Buffer
		if err := Run(context.Background(), cfg, &out); err != nil {
			t.Fatalf("TC-187-01 (antigravity-cli): runtime.Run failed: %v (stdout=%q)", err, out.String())
		}

		reqs := readLoggedSandboxRequests187(t, logPath)
		var agyReq *loggedExecSandboxReq187
		for i := range reqs {
			if strings.Contains(reqs[i].Run.Payload, "exec agy --print ") {
				agyReq = &reqs[i]
				break
			}
		}
		if agyReq == nil {
			t.Fatalf("TC-187-01: exec-sandbox did not receive `agy --print ...` RunRequest; logged %d requests", len(reqs))
		}
		if strings.Contains(agyReq.Run.Payload, "ghp-git-secret-187") || strings.Contains(agyReq.Run.Payload, strings.Repeat("cd", 32)) || strings.Contains(agyReq.Run.Payload, "sk-real-secret-187") {
			t.Fatalf("TC-187-01: publication token, VAULT_MASTER_KEY, or unrelated provider secret leaked into agy sandbox payload: %q", agyReq.Run.Payload)
		}
		if !strings.Contains(agyReq.Run.Payload, "--dangerously-skip-permissions") {
			t.Fatalf("TC-187-01: sandboxed agy RunRequest missing --dangerously-skip-permissions: %q", agyReq.Run.Payload)
		}
		if agyReq.Run.Tier != "gvisor" {
			t.Fatalf("TC-187-01: agy RunRequest tier = %q, want gvisor", agyReq.Run.Tier)
		}
		if agyReq.Wiring.VaultSocket == "" || agyReq.Wiring.InjectionMode != "proxy" || len(agyReq.Run.SecretRefs) == 0 {
			t.Fatalf("TC-187-01: agy RunRequest wiring=%+v secret_refs=%v, want active proxy socket + brokered handles", agyReq.Wiring, agyReq.Run.SecretRefs)
		}
		if agyReq.Run.Profile.Limits.TimeoutSec != 15 {
			t.Fatalf("TC-187-01: agy RunRequest timeout_sec = %d, want 15", agyReq.Run.Profile.Limits.TimeoutSec)
		}
		if !hasOutboundCapability187(*agyReq, "generativelanguage.googleapis.com:443") || !hasOutboundCapability187(*agyReq, "api.github.com:443") {
			t.Fatalf("TC-187-01: agy RunRequest capabilities missing egress allowlist: %+v", agyReq.Run.Profile.Capabilities)
		}
	})
}

// TC-187-03 & TC-187-07: Gate verification steps execute inside fresh
// sandbox.Runner invocations after the executor invocation while preserving
// F-003 supervisor import-graph isolation.
func TestTC187_03_GateStepsExecuteAsFreshSandboxInvocations(t *testing.T) {
	t.Setenv("VAULT_MASTER_KEY", strings.Repeat("ef", 32))

	execSandboxBin := compileHelperBin187(t, "exec-sandbox", recordingExecSandboxSrc187)
	daemonBin := compileHelperBin187(t, "fake-daemon-187", fakePolicyAndVaultDaemonSrc187)
	taskRoot, worktree, gitShim, ghShim := newGitGoFixtureWorktree187(t)
	logPath := filepath.Join(t.TempDir(), "gate-requests.jsonl")
	t.Setenv("FAKE_EXEC_SANDBOX_LOG_187", logPath)

	cfg := Config{
		TaskRoot:        taskRoot,
		Worktree:        worktree,
		ExecSandboxBin:  execSandboxBin,
		PolicyBin:       daemonBin,
		VaultBin:        daemonBin,
		ClaudeCLI:       "claude",
		ClaudeToken:     "sk-gate-187",
		GitToken:        "ghp-gate-187",
		RunTimeout:      20 * time.Second,
		MaxAttempts:     1,
		EgressAllowlist: []string{"api.anthropic.com:443", "proxy.golang.org:443"},
		PublishRemote:   "origin",
		GitCLI:          gitShim,
		GitHubCLI:       ghShim,
		DispatchedTask: &supervisor.Task{
			ID:   "187-gate",
			Repo: "acme/fixture187",
			Spec: "verify sandboxed gate steps",
		},
	}

	var out bytes.Buffer
	if err := Run(context.Background(), cfg, &out); err != nil {
		t.Fatalf("TC-187-03: runtime.Run failed: %v (stdout=%q)", err, out.String())
	}

	reqs := readLoggedSandboxRequests187(t, logPath)
	execIdx := -1
	for i, r := range reqs {
		if strings.Contains(r.Run.Payload, "exec claude -p ") {
			execIdx = i
			break
		}
	}
	if execIdx < 0 {
		t.Fatalf("TC-187-03: executor RunRequest not found in %d logged requests", len(reqs))
	}

	expectedGatePayloads := []string{
		"exec code-scanner",
		"exec dep-scan check",
		"exec gofmt -l .",
		"exec go build ./...",
		"exec go vet ./...",
		"exec go test ./...",
		"exec golangci-lint run",
	}

	postExec := reqs[execIdx+1:]
	realWorktree, err := filepath.EvalSymlinks(worktree)
	if err != nil {
		realWorktree = worktree
	}
	for _, want := range expectedGatePayloads {
		found := false
		for _, r := range postExec {
			if strings.Contains(r.Run.Payload, want) {
				found = true
				if filepath.Clean(r.Run.Workdir) != filepath.Clean(worktree) && filepath.Clean(r.Run.Workdir) != filepath.Clean(realWorktree) {
					t.Fatalf("TC-187-03: gate step %q workdir = %q, want %q", want, r.Run.Workdir, worktree)
				}
				if r.Run.Tier != "gvisor" {
					t.Fatalf("TC-187-03: gate step %q tier = %q, want gvisor", want, r.Run.Tier)
				}
				break
			}
		}
		if !found {
			var payloads []string
			for _, r := range postExec {
				payloads = append(payloads, fmt.Sprintf("%q", r.Run.Payload))
			}
			t.Fatalf("TC-187-03: expected gate step %q as a post-executor sandbox RunRequest; post-executor payloads=[%s]", want, strings.Join(payloads, ", "))
		}
	}

	// TC-187-07: Verify F-003 supervisor import isolation directly via go list -deps.
	depsOut, err := exec.Command("go", "list", "-deps", "github.com/tkdtaylor/agent-builder/internal/supervisor/...").CombinedOutput()
	if err != nil {
		t.Fatalf("TC-187-07: go list -deps internal/supervisor: %v\n%s", err, string(depsOut))
	}
	for _, dep := range strings.Fields(string(depsOut)) {
		if strings.Contains(dep, "/internal/executor") ||
			strings.Contains(dep, "/internal/runtime") ||
			strings.Contains(dep, "/internal/sandbox/execsandbox") ||
			strings.Contains(dep, "/internal/sandbox/podman") {
			t.Fatalf("TC-187-07 (F-003): internal/supervisor transitively imports forbidden package %q", dep)
		}
	}
}
