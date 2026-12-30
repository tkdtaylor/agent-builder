package ollamatoolset

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/tkdtaylor/agent-builder/internal/sandbox"
)

type ctxMarkerKey187 struct{}

type recordingContextRunner187 struct {
	requests []sandbox.Request
	ctxs     []context.Context
	result   sandbox.Result
	exitCode int
	err      error
}

func (r *recordingContextRunner187) Run(req sandbox.Request) (sandbox.Result, int, error) {
	return r.RunContext(context.Background(), req)
}

func (r *recordingContextRunner187) RunContext(ctx context.Context, req sandbox.Request) (sandbox.Result, int, error) {
	r.ctxs = append(r.ctxs, ctx)
	r.requests = append(r.requests, req)
	return r.result, r.exitCode, r.err
}

// TC-187-04: ollamatoolset blocks symlink-ancestor write_file escapes before
// os.MkdirAll creates any outside directory, blocks dangerous run_command
// subcommands and flags before execution, and routes allowed run_command
// calls through the configured sandbox.Runner with context propagation.
func TestTC187_04_SymlinkAncestorWriteBlockedAndRunCommandHardenedAndSandboxed(t *testing.T) {
	parent := t.TempDir()
	worktree := filepath.Join(parent, "worktree")
	outsideDir := filepath.Join(parent, "outside")
	if err := os.MkdirAll(worktree, 0o755); err != nil {
		t.Fatalf("mkdir worktree: %v", err)
	}
	if err := os.MkdirAll(outsideDir, 0o755); err != nil {
		t.Fatalf("mkdir outside: %v", err)
	}

	// Access worktree via a symlink alias to also prove NewToolSet normalizes
	// worktreeAbs with filepath.EvalSymlinks.
	worktreeAlias := filepath.Join(parent, "worktree-alias")
	if err := os.Symlink(worktree, worktreeAlias); err != nil {
		t.Fatalf("symlink worktree alias: %v", err)
	}

	ts, err := NewToolSet(worktreeAlias)
	if err != nil {
		t.Fatalf("NewToolSet: %v", err)
	}

	// Create <worktree>/escape -> <outsideDir> and attempt write_file to a
	// non-existent nested directory under that symlink.
	if err := os.Symlink(outsideDir, filepath.Join(worktree, "escape")); err != nil {
		t.Fatalf("create escape symlink: %v", err)
	}
	_, err = ts.Dispatch(context.Background(), "write_file", `{"path":"escape/newsubdir/pwn.txt","content":"x"}`)
	if err == nil {
		t.Fatal("TC-187-04: write_file through symlink ancestor succeeded, want confinement error")
	}
	if _, statErr := os.Stat(filepath.Join(outsideDir, "newsubdir")); !errors.Is(statErr, os.ErrNotExist) {
		t.Fatalf("TC-187-04: os.MkdirAll created outside directory %s before confinement check (stat err=%v)", filepath.Join(outsideDir, "newsubdir"), statErr)
	}

	// Configure a recording sandbox.Runner and assert all dangerous command shapes
	// are rejected BEFORE runner.Run is ever called.
	runner := &recordingContextRunner187{
		result:   sandbox.Result{Stdout: "ok\n"},
		exitCode: 0,
	}
	ts.SetSandboxRunner(runner)

	blockedCalls := []struct {
		name string
		json string
	}{
		{name: "go_run", json: `{"command":"go","args":["run","evil.go"]}`},
		{name: "go_test_exec", json: `{"command":"go","args":["test","-exec=sh","./..."]}`},
		{name: "go_generate", json: `{"command":"go","args":["generate","./..."]}`},
		{name: "git_glued_upper_C", json: `{"command":"git","args":["-C/tmp","status"]}`},
		{name: "git_glued_lower_c", json: `{"command":"git","args":["-ccore.sshCommand=id","fetch"]}`},
		{name: "git_git_dir", json: `{"command":"git","args":["--git-dir=/tmp/.git","status"]}`},
		{name: "golangci_lint_config", json: `{"command":"golangci-lint","args":["run","-c","/tmp/evil.yml"]}`},
	}

	for _, tc := range blockedCalls {
		t.Run("blocked_"+tc.name, func(t *testing.T) {
			if _, derr := ts.Dispatch(context.Background(), "run_command", tc.json); derr == nil {
				t.Fatalf("TC-187-04 (%s): expected error for dangerous run_command %s, got nil", tc.name, tc.json)
			}
		})
	}
	if len(runner.requests) != 0 {
		t.Fatalf("TC-187-04: blocked run_command calls reached sandbox.Runner %d times, want 0", len(runner.requests))
	}

	// Allowed command must dispatch through the configured sandbox.Runner with ctx threaded.
	ctx := context.WithValue(context.Background(), ctxMarkerKey187{}, "ctx-187-04")
	out, err := ts.Dispatch(ctx, "run_command", `{"command":"go","args":["test","./..."]}`)
	if err != nil {
		t.Fatalf("TC-187-04: allowed run_command failed: %v", err)
	}
	if out != "ok\n" {
		t.Fatalf("TC-187-04: run_command output = %q, want %q", out, "ok\n")
	}
	if len(runner.requests) != 1 {
		t.Fatalf("TC-187-04: sandbox.Runner request count = %d, want 1", len(runner.requests))
	}
	realWorktree, err := filepath.EvalSymlinks(worktree)
	if err != nil {
		t.Fatalf("EvalSymlinks(worktree): %v", err)
	}
	if runner.requests[0].Worktree != filepath.Clean(realWorktree) {
		t.Fatalf("TC-187-04: sandbox request Worktree = %q, want canonical %q", runner.requests[0].Worktree, filepath.Clean(realWorktree))
	}
	if len(runner.requests[0].Command) != 2 || !strings.Contains(runner.requests[0].Command[1], "exec go test ./...") {
		t.Fatalf("TC-187-04: sandbox request Command = %v, want exec go test ./...", runner.requests[0].Command)
	}
	if got, _ := runner.ctxs[0].Value(ctxMarkerKey187{}).(string); got != "ctx-187-04" {
		t.Fatalf("TC-187-04: ctx marker = %q, want %q", got, "ctx-187-04")
	}

	// Cancelled ctx must short-circuit before invoking sandbox.Runner again.
	cancelledCtx, cancel := context.WithCancel(context.Background())
	cancel()
	if _, err := ts.Dispatch(cancelledCtx, "run_command", `{"command":"git","args":["status"]}`); !errors.Is(err, context.Canceled) {
		t.Fatalf("TC-187-04: cancelled Dispatch err = %v, want context.Canceled", err)
	}
	if len(runner.requests) != 1 {
		t.Fatalf("TC-187-04: cancelled Dispatch invoked sandbox.Runner (%d calls, want 1)", len(runner.requests))
	}
}
