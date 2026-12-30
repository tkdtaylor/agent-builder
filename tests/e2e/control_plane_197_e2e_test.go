package e2e_test

import (
	"bytes"
	"crypto/ed25519"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"

	"github.com/tkdtaylor/agent-builder/internal/runstore"
)

type tc197SyncBuffer struct {
	mu  sync.Mutex
	buf bytes.Buffer
}

func (b *tc197SyncBuffer) Write(p []byte) (int, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.buf.Write(p)
}

func (b *tc197SyncBuffer) String() string {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.buf.String()
}

type tc197TelegramPost struct {
	ChatID    string
	WireText  string
	MessageID int64
}

type tc197TelegramServer struct {
	srv    *httptest.Server
	postCh chan tc197TelegramPost

	mu           sync.Mutex
	updates      []map[string]any
	nextUpdateID int64
	nextMsgID    int64
}

func newTC197TelegramServer(t *testing.T) *tc197TelegramServer {
	t.Helper()
	b := &tc197TelegramServer{
		postCh:       make(chan tc197TelegramPost, 64),
		nextUpdateID: 2000,
		nextMsgID:    700,
	}
	b.srv = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case strings.HasSuffix(r.URL.Path, "/getUpdates"):
			offsetStr := r.URL.Query().Get("offset")
			var offset int64
			if offsetStr != "" {
				offset, _ = strconv.ParseInt(offsetStr, 10, 64)
			}
			b.mu.Lock()
			var batch []map[string]any
			kept := b.updates[:0]
			for _, u := range b.updates {
				uid := u["update_id"].(int64)
				if uid >= offset {
					batch = append(batch, u)
				} else {
					kept = append(kept, u)
				}
			}
			b.updates = kept
			b.mu.Unlock()

			w.Header().Set("Content-Type", "application/json")
			_ = json.NewEncoder(w).Encode(map[string]any{
				"ok":     true,
				"result": batch,
			})

		case strings.HasSuffix(r.URL.Path, "/sendMessage"):
			var body struct {
				ChatID string `json:"chat_id"`
				Text   string `json:"text"`
			}
			if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
				http.Error(w, err.Error(), http.StatusBadRequest)
				return
			}
			b.mu.Lock()
			b.nextMsgID++
			msgID := b.nextMsgID
			b.mu.Unlock()

			rec := tc197TelegramPost{
				ChatID:    body.ChatID,
				WireText:  body.Text,
				MessageID: msgID,
			}
			b.postCh <- rec

			w.Header().Set("Content-Type", "application/json")
			_ = json.NewEncoder(w).Encode(map[string]any{
				"ok": true,
				"result": map[string]any{
					"message_id": msgID,
				},
			})

		default:
			http.NotFound(w, r)
		}
	}))
	t.Cleanup(b.srv.Close)
	return b
}

func (b *tc197TelegramServer) enqueuePlaintext(msgID, chatID, replyToMsgID int64, text string) {
	b.mu.Lock()
	defer b.mu.Unlock()
	b.nextUpdateID++
	msg := map[string]any{
		"message_id": msgID,
		"text":       text,
		"chat":       map[string]any{"id": chatID},
		"from":       map[string]any{"id": chatID},
	}
	if replyToMsgID > 0 {
		msg["reply_to_message"] = map[string]any{
			"message_id": replyToMsgID,
			"chat":       map[string]any{"id": chatID},
		}
	}
	b.updates = append(b.updates, map[string]any{
		"update_id": b.nextUpdateID,
		"message":   msg,
	})
}

func (b *tc197TelegramServer) awaitPost(t *testing.T, desc string) tc197TelegramPost {
	t.Helper()
	select {
	case p := <-b.postCh:
		return p
	case <-time.After(10 * time.Second):
		t.Fatalf("TC-197-04: timed out waiting for Telegram /sendMessage (%s)", desc)
		return tc197TelegramPost{}
	}
}

func newTC197OllamaServer(t *testing.T, answer string) *httptest.Server {
	t.Helper()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodPost || r.URL.Path != "/api/chat" {
			http.NotFound(w, r)
			return
		}
		var req struct {
			Model    string `json:"model"`
			Messages []struct {
				Role    string `json:"role"`
				Content string `json:"content"`
			} `json:"messages"`
		}
		if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
			http.Error(w, err.Error(), http.StatusBadRequest)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]any{
			"message": map[string]any{
				"role":    "assistant",
				"content": answer,
			},
		})
	}))
	t.Cleanup(srv.Close)
	return srv
}

func tc197WriteSigningKey(t *testing.T, dir string) string {
	t.Helper()
	_, priv, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatalf("generate ed25519 key: %v", err)
	}
	path := filepath.Join(dir, "worker-signing.key")
	if err := os.WriteFile(path, []byte(hex.EncodeToString(priv)), 0o600); err != nil {
		t.Fatalf("write signing key: %v", err)
	}
	return path
}

func tc197BuildFakePolicyEngine(t *testing.T) string {
	t.Helper()
	srcDir := t.TempDir()
	srcPath := filepath.Join(srcDir, "main.go")
	policyBin := filepath.Join(srcDir, "fake-policy-engine")
	if runtime.GOOS == "windows" {
		policyBin += ".exe"
	}
	source := `package main

import (
	"bufio"
	"encoding/json"
	"flag"
	"net"
	"os"
	"os/signal"
	"syscall"
)

func main() {
	if len(os.Args) < 2 || os.Args[1] != "serve" {
		os.Exit(2)
	}
	fs := flag.NewFlagSet("serve", flag.ExitOnError)
	sock := fs.String("socket", "", "")
	_ = fs.String("allow", "", "")
	_ = fs.Parse(os.Args[2:])
	if *sock == "" {
		os.Exit(2)
	}
	_ = os.Remove(*sock)
	ln, err := net.Listen("unix", *sock)
	if err != nil {
		os.Exit(1)
	}
	sigCh := make(chan os.Signal, 1)
	signal.Notify(sigCh, syscall.SIGINT, syscall.SIGTERM)
	go func() {
		<-sigCh
		_ = ln.Close()
		_ = os.Remove(*sock)
		os.Exit(0)
	}()
	for {
		conn, err := ln.Accept()
		if err != nil {
			return
		}
		go func(c net.Conn) {
			defer func() { _ = c.Close() }()
			line, err := bufio.NewReader(c).ReadBytes('\n')
			if err != nil && len(line) == 0 {
				return
			}
			var req struct {
				Op string ` + "`json:\"op\"`" + `
			}
			_ = json.Unmarshal(line, &req)
			if req.Op == "ping" {
				_, _ = c.Write([]byte("{\"ok\":true}\n"))
				return
			}
			_, _ = c.Write([]byte("{\"decision\":\"allow\",\"context\":{\"reason\":\"tc197 allow\"}}\n"))
		}(conn)
	}
}
`
	writeFile(t, srcPath, source)
	cmd := exec.Command("go", "build", "-o", policyBin, srcPath)
	cmd.Dir = projectRoot(t)
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("build fake policy engine: %v\n%s", err, out)
	}
	return policyBin
}

func tc197WaitUntil(t *testing.T, timeout time.Duration, desc string, cond func() bool) {
	t.Helper()
	deadline := time.Now().Add(timeout)
	for time.Now().Before(deadline) {
		if cond() {
			return
		}
		time.Sleep(25 * time.Millisecond)
	}
	t.Fatalf("TC-197-04: timed out after %s waiting for %s", timeout, desc)
}

// TC-197-04: Compiled cmd/agent-builder binary E2E suite across ask, run
// (general-task), orchestrate (stdin + Telegram plaintext), and daemon
// (scheduler + RunStore rehydration + SIGTERM lock cleanup) with zero ambient
// AGENT_BUILDER_* or provider-key leakage.
func TestTC197_04_ControlPlaneBinaryE2E(t *testing.T) {
	// Export poison ambient env vars in the parent test process to prove
	// filteredEnv() strips all AGENT_BUILDER_* and provider API keys.
	t.Setenv("AGENT_BUILDER_EXEC_SANDBOX_BIN", "/nonexistent/ambient-sandbox-197")
	t.Setenv("AGENT_BUILDER_POLICY_BIN", "/nonexistent/ambient-policy-197")
	t.Setenv("ANTHROPIC_API_KEY", "ambient-anthropic-secret")
	t.Setenv("OPENAI_API_KEY", "ambient-openai-secret")
	t.Setenv("GEMINI_API_KEY", "ambient-gemini-secret")

	for _, entry := range filteredEnv() {
		key, _, _ := strings.Cut(entry, "=")
		if strings.HasPrefix(key, "AGENT_BUILDER_") {
			t.Fatalf("TC-197-04: filteredEnv leaked %q", key)
		}
		switch key {
		case "ANTHROPIC_API_KEY", "CLAUDE_CODE_OAUTH_TOKEN", "OPENAI_API_KEY", "GEMINI_API_KEY":
			t.Fatalf("TC-197-04: filteredEnv leaked provider credential %q", key)
		}
	}

	binary := buildAgentBuilder(t)
	policyBin := tc197BuildFakePolicyEngine(t)

	ollamaAnswer := "tc197-verified-ollama-response"
	ollamaSrv := newTC197OllamaServer(t, ollamaAnswer)

	ollamaRegistryEnv := map[string]string{
		"AGENT_BUILDER_REGISTRY_LOCAL_OLLAMA_ENABLED":         "true",
		"AGENT_BUILDER_REGISTRY_LOCAL_OLLAMA_HARNESS":         "ollama-native",
		"AGENT_BUILDER_REGISTRY_LOCAL_OLLAMA_ENDPOINT":        ollamaSrv.URL,
		"AGENT_BUILDER_REGISTRY_LOCAL_OLLAMA_MODEL":           "qwen3:8b",
		"AGENT_BUILDER_REGISTRY_LOCAL_OLLAMA_CAPABILITY_TIER": "2",
		"AGENT_BUILDER_REGISTRY_LOCAL_OLLAMA_COST_WEIGHT":     "1",
	}

	buildEnvSlice := func(extra map[string]string) []string {
		env := filteredEnv()
		for k, v := range ollamaRegistryEnv {
			env = append(env, k+"="+v)
		}
		for k, v := range extra {
			env = append(env, k+"="+v)
		}
		return env
	}

	t.Run("1_ask_local_ollama", func(t *testing.T) {
		envMap := map[string]string{}
		for k, v := range ollamaRegistryEnv {
			envMap[k] = v
		}
		stdout, stderr, code := runAgentBuilder(t, binary, envMap, "ask", "--entry", "local-ollama", "ping")
		if code != 0 {
			t.Fatalf("TC-197-04 (ask): exit code = %d, want 0; stdout=%q stderr=%q", code, stdout, stderr)
		}
		if strings.TrimSpace(stdout) != ollamaAnswer {
			t.Fatalf("TC-197-04 (ask): stdout = %q, want %q", strings.TrimSpace(stdout), ollamaAnswer)
		}
	})

	t.Run("2_run_general_task_artifact", func(t *testing.T) {
		outFile := filepath.Join(t.TempDir(), "general-task-out.md")
		envMap := map[string]string{
			"AGENT_BUILDER_RECIPE":       "general-task",
			"AGENT_BUILDER_GOAL_SPEC":    "Summarize platform telemetry status.",
			"AGENT_BUILDER_OUTPUT_FILE":  outFile,
			"AGENT_BUILDER_RUN_TIMEOUT":  "30s",
			"AGENT_BUILDER_MAX_ATTEMPTS": "1",
		}
		for k, v := range ollamaRegistryEnv {
			envMap[k] = v
		}
		stdout, stderr, code := runAgentBuilder(t, binary, envMap, "run")
		if code != 0 {
			t.Fatalf("TC-197-04 (run general-task): exit code = %d, want 0; stdout=%q stderr=%q", code, stdout, stderr)
		}
		info, err := os.Stat(outFile)
		if err != nil {
			t.Fatalf("TC-197-04 (run general-task): stat output file: %v", err)
		}
		if runtime.GOOS != "windows" && info.Mode().Perm() != 0o600 {
			t.Fatalf("TC-197-04 (run general-task): output file mode = %o, want 0600", info.Mode().Perm())
		}
		content := strings.TrimSpace(readFile(t, outFile))
		if content != ollamaAnswer {
			t.Fatalf("TC-197-04 (run general-task): artifact content = %q, want %q", content, ollamaAnswer)
		}
	})

	t.Run("3a_orchestrate_stdin_clarify_confirm_approve_complete", func(t *testing.T) {
		tmp := t.TempDir()
		keyPath := tc197WriteSigningKey(t, tmp)
		outFile := filepath.Join(tmp, "orch-stdin-out.md")

		cmd := exec.Command(binary, "orchestrate")
		cmd.Env = buildEnvSlice(map[string]string{
			"AGENT_BUILDER_INBOUND":            "env",
			"AGENT_BUILDER_GOAL_ID":            "goal-1",
			"AGENT_BUILDER_GOAL_SPEC":          "general-task: summarize",
			"AGENT_BUILDER_REQUIRE_APPROVAL":   "true",
			"AGENT_BUILDER_POLICY_BIN":         policyBin,
			"AGENT_BUILDER_WORKER_SIGNING_KEY": keyPath,
			"AGENT_BUILDER_OUTPUT_FILE":        outFile,
			"AGENT_BUILDER_RUN_TIMEOUT":        "30s",
			"AGENT_BUILDER_MAX_ATTEMPTS":       "1",
		})

		stdinPipe, err := cmd.StdinPipe()
		if err != nil {
			t.Fatalf("stdin pipe: %v", err)
		}
		var stdoutBuf, stderrBuf tc197SyncBuffer
		cmd.Stdout = &stdoutBuf
		cmd.Stderr = &stderrBuf

		if err := cmd.Start(); err != nil {
			t.Fatalf("start orchestrate stdin: %v", err)
		}

		tc197WaitUntil(t, 8*time.Second, "clarification prompt", func() bool {
			return strings.Contains(stdoutBuf.String(), "What would you like me to work on?")
		})

		if _, err := io.WriteString(stdinPipe, "info goal-1 summarize the nightly control-plane health digest\n"); err != nil {
			t.Fatalf("write info: %v", err)
		}
		tc197WaitUntil(t, 8*time.Second, "confirm goal-1 prompt", func() bool {
			return strings.Contains(stdoutBuf.String(), "confirm goal-1")
		})

		if _, err := io.WriteString(stdinPipe, "confirm goal-1\n"); err != nil {
			t.Fatalf("write confirm: %v", err)
		}
		tc197WaitUntil(t, 8*time.Second, "plan approval prompt", func() bool {
			return strings.Contains(stdoutBuf.String(), "Approve?")
		})

		if _, err := io.WriteString(stdinPipe, "approve goal-1\n"); err != nil {
			t.Fatalf("write approve: %v", err)
		}
		tc197WaitUntil(t, 10*time.Second, "worker completion and output artifact", func() bool {
			_, statErr := os.Stat(outFile)
			return statErr == nil && strings.Contains(stdoutBuf.String(), "worker completed sub-goal")
		})

		_ = stdinPipe.Close()

		waitDone := make(chan error, 1)
		go func() { waitDone <- cmd.Wait() }()
		select {
		case err := <-waitDone:
			if err != nil {
				t.Fatalf("TC-197-04 (orchestrate stdin): exit err = %v\nstdout:\n%s\nstderr:\n%s", err, stdoutBuf.String(), stderrBuf.String())
			}
		case <-time.After(8 * time.Second):
			_ = cmd.Process.Kill()
			t.Fatalf("TC-197-04 (orchestrate stdin): timed out waiting for exit")
		}

		if got := strings.TrimSpace(readFile(t, outFile)); got != ollamaAnswer {
			t.Fatalf("TC-197-04 (orchestrate stdin): artifact = %q, want %q", got, ollamaAnswer)
		}
	})

	t.Run("3b_orchestrate_telegram_plaintext_round_trip", func(t *testing.T) {
		tmp := t.TempDir()
		keyPath := tc197WriteSigningKey(t, tmp)
		outFile := filepath.Join(tmp, "orch-tg-out.md")
		approvedStore := filepath.Join(tmp, "approved-senders.json")
		armorBin := filepath.Join(tmp, "armor-allow")
		writeFile(t, armorBin, "#!/bin/sh\nprintf '{\"decision\":\"allow\"}\\n'\nexit 0\n")
		chmodExecutable(t, armorBin)

		tg := newTC197TelegramServer(t)

		cmd := exec.Command(binary, "orchestrate")
		cmd.Env = buildEnvSlice(map[string]string{
			"AGENT_BUILDER_INBOUND":                 "telegram",
			"AGENT_BUILDER_TELEGRAM_AUTH_MODE":      "allowlist",
			"AGENT_BUILDER_TELEGRAM_APPROVED_STORE": approvedStore,
			"AGENT_BUILDER_TELEGRAM_APPROVED_IDS":   "42",
			"AGENT_BUILDER_TELEGRAM_BOT_TOKEN":      "197001:TEST_BOT_TOKEN",
			"AGENT_BUILDER_TELEGRAM_BASE_URL":       tg.srv.URL,
			"AGENT_BUILDER_TELEGRAM_ARMOR_BIN":      armorBin,
			"AGENT_BUILDER_TELEGRAM_POLL_BACKOFF":   "15ms",
			"AGENT_BUILDER_REQUIRE_APPROVAL":        "true",
			"AGENT_BUILDER_POLICY_BIN":              policyBin,
			"AGENT_BUILDER_WORKER_SIGNING_KEY":      keyPath,
			"AGENT_BUILDER_OUTPUT_FILE":             outFile,
			"AGENT_BUILDER_RUN_TIMEOUT":             "30s",
			"AGENT_BUILDER_MAX_ATTEMPTS":            "1",
		})

		var stdoutBuf, stderrBuf tc197SyncBuffer
		cmd.Stdout = &stdoutBuf
		cmd.Stderr = &stderrBuf

		if err := cmd.Start(); err != nil {
			t.Fatalf("start orchestrate telegram: %v", err)
		}
		t.Cleanup(func() {
			if cmd.Process != nil {
				_ = cmd.Process.Kill()
			}
		})

		tg.enqueuePlaintext(10, 42, 0, "general-task: summarize telegram fleet health")
		confirmPost := tg.awaitPost(t, "telegram confirm prompt")
		if confirmPost.ChatID != "42" || !strings.Contains(confirmPost.WireText, "confirm ") {
			t.Fatalf("TC-197-04 (orchestrate telegram): unexpected confirm post %+v", confirmPost)
		}

		tg.enqueuePlaintext(11, 42, confirmPost.MessageID, "confirm")
		approvalPost := tg.awaitPost(t, "telegram plan approval prompt")
		if approvalPost.ChatID != "42" || !strings.Contains(approvalPost.WireText, "Approve?") {
			t.Fatalf("TC-197-04 (orchestrate telegram): unexpected approval post %+v", approvalPost)
		}

		tg.enqueuePlaintext(12, 42, approvalPost.MessageID, "approve")
		postA := tg.awaitPost(t, "telegram completion post #1")
		postB := tg.awaitPost(t, "telegram completion post #2")
		combined := postA.WireText + "\n" + postB.WireText
		if !strings.Contains(combined, "worker completed sub-goal") || !strings.Contains(combined, ollamaAnswer) {
			t.Fatalf("TC-197-04 (orchestrate telegram): completion posts missing expected answer:\n%s", combined)
		}

		if got := strings.TrimSpace(readFile(t, outFile)); got != ollamaAnswer {
			t.Fatalf("TC-197-04 (orchestrate telegram): artifact = %q, want %q", got, ollamaAnswer)
		}
		if stdoutBuf.String() != "" {
			t.Fatalf("TC-197-04 (orchestrate telegram): expected empty stdout on Telegram channel, got %q", stdoutBuf.String())
		}

		if err := cmd.Process.Signal(syscall.SIGTERM); err != nil {
			t.Fatalf("signal SIGTERM to orchestrate telegram: %v", err)
		}
		waitDone := make(chan error, 1)
		go func() { waitDone <- cmd.Wait() }()
		select {
		case err := <-waitDone:
			if err != nil {
				t.Fatalf("TC-197-04 (orchestrate telegram): SIGTERM exit err = %v\nstderr:\n%s", err, stderrBuf.String())
			}
		case <-time.After(8 * time.Second):
			_ = cmd.Process.Kill()
			t.Fatalf("TC-197-04 (orchestrate telegram): timed out waiting for SIGTERM shutdown")
		}
	})

	t.Run("4_daemon_schedule_rehydration_and_sigterm_lock_cleanup", func(t *testing.T) {
		tmp := t.TempDir()
		keyPath := tc197WriteSigningKey(t, tmp)
		lockPath := filepath.Join(tmp, "daemon.lock")
		runStoreDir := filepath.Join(tmp, "runstore")
		outFile := filepath.Join(tmp, "daemon-sched-out.md")
		schedulePath := filepath.Join(tmp, "schedule.json")

		store, err := runstore.NewFileStore(runStoreDir)
		if err != nil {
			t.Fatalf("create pre-seeded FileStore: %v", err)
		}
		if err := store.Save(runstore.Record{
			GoalID: "rehydrated-197",
			Goal:   "inspect prior run",
			Status: runstore.StatusNeedsHuman,
		}); err != nil {
			t.Fatalf("seed RunStore record: %v", err)
		}

		writeFile(t, schedulePath, `{"entries":[{"goal":"general-task: synthesize scheduled daemon report","every":"60ms"}]}`)

		cmd := exec.Command(binary, "daemon")
		cmd.Env = buildEnvSlice(map[string]string{
			"AGENT_BUILDER_INBOUND":            "env",
			"AGENT_BUILDER_INTAKE":             "auto",
			"AGENT_BUILDER_REQUIRE_APPROVAL":   "false",
			"AGENT_BUILDER_DAEMON_LOCK":        lockPath,
			"AGENT_BUILDER_RUN_STORE_DIR":      runStoreDir,
			"AGENT_BUILDER_SCHEDULE_PATH":      schedulePath,
			"AGENT_BUILDER_POLICY_BIN":         policyBin,
			"AGENT_BUILDER_WORKER_SIGNING_KEY": keyPath,
			"AGENT_BUILDER_OUTPUT_FILE":        outFile,
			"AGENT_BUILDER_RUN_TIMEOUT":        "30s",
			"AGENT_BUILDER_MAX_ATTEMPTS":       "1",
		})
		cmd.Stdin = strings.NewReader("")

		var stdoutBuf, stderrBuf tc197SyncBuffer
		cmd.Stdout = &stdoutBuf
		cmd.Stderr = &stderrBuf

		if err := cmd.Start(); err != nil {
			t.Fatalf("start daemon: %v", err)
		}
		t.Cleanup(func() {
			if cmd.Process != nil {
				_ = cmd.Process.Kill()
			}
		})

		tc197WaitUntil(t, 10*time.Second, "rehydration report, active lock file, and scheduled goal artifact", func() bool {
			_, lockErr := os.Stat(lockPath)
			info, outErr := os.Stat(outFile)
			return lockErr == nil &&
				outErr == nil &&
				info.Size() > 0 &&
				strings.Contains(stdoutBuf.String(), "rehydrated-197") &&
				strings.Contains(stdoutBuf.String(), "worker completed sub-goal")
		})

		info, err := os.Stat(outFile)
		if err != nil {
			t.Fatalf("stat daemon scheduled artifact: %v", err)
		}
		if runtime.GOOS != "windows" && info.Mode().Perm() != 0o600 {
			t.Fatalf("TC-197-04 (daemon): scheduled artifact mode = %o, want 0600", info.Mode().Perm())
		}
		if got := strings.TrimSpace(readFile(t, outFile)); got != ollamaAnswer {
			t.Fatalf("TC-197-04 (daemon): scheduled artifact = %q, want %q", got, ollamaAnswer)
		}

		if err := cmd.Process.Signal(syscall.SIGTERM); err != nil {
			t.Fatalf("signal SIGTERM to daemon: %v", err)
		}
		waitDone := make(chan error, 1)
		go func() { waitDone <- cmd.Wait() }()
		select {
		case err := <-waitDone:
			if err != nil {
				t.Fatalf("TC-197-04 (daemon): SIGTERM exit err = %v\nstdout:\n%s\nstderr:\n%s", err, stdoutBuf.String(), stderrBuf.String())
			}
		case <-time.After(8 * time.Second):
			_ = cmd.Process.Kill()
			t.Fatalf("TC-197-04 (daemon): timed out waiting for SIGTERM shutdown")
		}

		if !strings.Contains(stdoutBuf.String(), "daemon: graceful shutdown complete") {
			t.Fatalf("TC-197-04 (daemon): missing graceful shutdown message in stdout:\n%s", stdoutBuf.String())
		}
		if _, err := os.Stat(lockPath); !errors.Is(err, os.ErrNotExist) {
			t.Fatalf("TC-197-04 (daemon): expected lock file %q removed on SIGTERM, stat err = %v", lockPath, err)
		}
	})
}
