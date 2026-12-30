package runtime

import (
	"context"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/tkdtaylor/agent-builder/internal/registry"
	"github.com/tkdtaylor/agent-builder/internal/supervisor"

	_ "github.com/tkdtaylor/agent-builder/internal/recipe/generaltask"
)

const fakeSocketDaemonSrc = `package main

import (
	"bufio"
	"encoding/json"
	"flag"
	"net"
	"os"
	"strings"
	"time"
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

	if logFile := os.Getenv("FAKE_SOCKET_LOG"); logFile != "" {
		kind := os.Getenv("FAKE_DAEMON_KIND")
		if f, err := os.OpenFile(logFile, os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0o600); err == nil {
			_, _ = f.WriteString(kind + ":" + *sock + "\n")
			_ = f.Close()
		}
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
		go handleConn(conn)
	}
}

func handleConn(c net.Conn) {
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
		resp = map[string]any{"handle": "vault-handle-188", "ttl": 60, "injection_mode": "proxy"}
	case "decide":
		time.Sleep(40 * time.Millisecond)
		resp = map[string]any{
			"decision": "allow",
			"context":  map[string]any{"reason": "allowed"},
		}
	default:
		resp = map[string]any{"ok": true}
	}
	out, _ := json.Marshal(resp)
	out = append(out, '\n')
	_, _ = c.Write(out)
}
`

func buildFakeSocketDaemon(t *testing.T, name, kind, logPath string) string {
	t.Helper()
	srcDir := t.TempDir()
	srcPath := filepath.Join(srcDir, "main.go")
	if err := os.WriteFile(srcPath, []byte(fakeSocketDaemonSrc), 0o600); err != nil {
		t.Fatalf("write fake daemon source: %v", err)
	}
	rawBin := filepath.Join(srcDir, name+"-bin")
	if out, err := exec.Command("go", "build", "-o", rawBin, srcPath).CombinedOutput(); err != nil {
		t.Fatalf("compile fake daemon %s: %v\n%s", name, err, string(out))
	}
	wrapper := filepath.Join(srcDir, name)
	script := fmt.Sprintf("#!/bin/sh\nexport FAKE_DAEMON_KIND=%q\nexport FAKE_SOCKET_LOG=%q\nexec %q \"$@\"\n", kind, logPath, rawBin)
	if err := os.WriteFile(wrapper, []byte(script), 0o755); err != nil {
		t.Fatalf("write wrapper %s: %v", name, err)
	}
	return wrapper
}

type delayedCompleter188 struct {
	delay time.Duration
}

func (c delayedCompleter188) Complete(_ context.Context, _ registry.RegistryEntry, prompt string) (string, error) {
	if c.delay > 0 {
		time.Sleep(c.delay)
	}
	return "completed: " + prompt, nil
}

// TC-188-03: Parallel runtime.Run workers allocate distinct Vault and Policy
// socket paths without os.Getpid() collisions or premature socket unlinking,
// and clean up all temporary socket directories on return.
func TestTC188_03_ParallelRuntimeRunWorkersIsolatePolicyAndVaultSockets(t *testing.T) {
	t.Setenv("VAULT_MASTER_KEY", strings.Repeat("ab", 32))

	logPath := filepath.Join(t.TempDir(), "sockets.log")
	policyBin := buildFakeSocketDaemon(t, "fake-policy-engine", "policy", logPath)
	vaultBin := buildFakeSocketDaemon(t, "fake-vault", "vault", logPath)

	launcherPath := filepath.Join(t.TempDir(), "fake-launcher.sh")
	if err := os.WriteFile(launcherPath, []byte("#!/bin/sh\nexit 0\n"), 0o755); err != nil {
		t.Fatalf("write fake launcher: %v", err)
	}

	const workers = 4
	var wg sync.WaitGroup
	errs := make([]error, workers)
	wg.Add(workers)
	for i := 0; i < workers; i++ {
		go func(idx int) {
			defer wg.Done()
			// Worker 0 finishes quickly while workers 1..3 hold their daemons open
			// for 100ms, exercising teardown overlap across concurrent runs.
			delay := 100 * time.Millisecond
			if idx == 0 {
				delay = 0
			}
			cfg := Config{
				RecipeName:      "general-task",
				Completer:       delayedCompleter188{delay: delay},
				ExecBoxLauncher: launcherPath,
				RunTimeout:      15 * time.Second,
				MaxAttempts:     1,
				ClaudeToken:     "tok-claude",
				GitToken:        "tok-git",
				GitHubToken:     "tok-gh",
				PolicyBin:       policyBin,
				VaultBin:        vaultBin,
				DispatchedTask: &supervisor.Task{
					ID:   fmt.Sprintf("worker-%d", idx),
					Spec: fmt.Sprintf("synthesize artifact %d", idx),
				},
			}
			errs[idx] = Run(context.Background(), cfg, io.Discard)
		}(i)
	}
	wg.Wait()

	for i, err := range errs {
		if err != nil {
			t.Fatalf("worker %d failed: %v", i, err)
		}
	}

	raw, err := os.ReadFile(logPath)
	if err != nil {
		t.Fatalf("read socket log: %v", err)
	}
	policySocks := make(map[string]bool)
	vaultSocks := make(map[string]bool)
	pidStr := fmt.Sprintf("-%d.sock", os.Getpid())

	for _, line := range strings.Split(strings.TrimSpace(string(raw)), "\n") {
		line = strings.TrimSpace(line)
		if line == "" {
			continue
		}
		parts := strings.SplitN(line, ":", 2)
		if len(parts) != 2 {
			t.Fatalf("malformed socket log line %q", line)
		}
		kind, sockPath := parts[0], parts[1]
		if strings.Contains(sockPath, pidStr) {
			t.Errorf("%s socket %q still uses PID-derived path (%s)", kind, sockPath, pidStr)
		}
		switch kind {
		case "policy":
			policySocks[sockPath] = true
		case "vault":
			vaultSocks[sockPath] = true
		default:
			t.Fatalf("unexpected daemon kind %q", kind)
		}

		// Both the socket file and its dedicated MkdirTemp directory must be removed.
		if _, statErr := os.Stat(sockPath); !os.IsNotExist(statErr) {
			t.Errorf("%s socket %q was not cleaned up (stat err = %v)", kind, sockPath, statErr)
		}
		sockDir := filepath.Dir(sockPath)
		if _, dirErr := os.Stat(sockDir); !os.IsNotExist(dirErr) {
			t.Errorf("%s temp socket dir %q was not cleaned up (stat err = %v)", kind, sockDir, dirErr)
		}
	}

	if len(policySocks) != workers {
		t.Fatalf("distinct policy sockets = %d, want %d; got %v", len(policySocks), workers, policySocks)
	}
	if len(vaultSocks) != workers {
		t.Fatalf("distinct vault sockets = %d, want %d; got %v", len(vaultSocks), workers, vaultSocks)
	}
}
