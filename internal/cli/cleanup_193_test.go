package cli

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"testing"

	"github.com/tkdtaylor/agent-builder/internal/orchestrator"
	"github.com/tkdtaylor/agent-builder/internal/policy"
	"github.com/tkdtaylor/agent-builder/internal/supervisor"
)

const fakeCLIMemoryGuardScript = `#!/usr/bin/env python3
import json
import os
import socket
import sys

args = sys.argv[1:]
if not args or args[0] != "serve":
    sys.stderr.write("usage: memory-guard <serve|write|read>\n")
    sys.exit(2)

sock_path = ""
data_dir = os.environ.get("MEMORY_GUARD_STORE_DIR", "")
i = 1
while i < len(args):
    if args[i] in ("-h", "--help"):
        sys.stderr.write("  -socket string\n  -data-dir string\n")
        sys.exit(0)
    elif args[i] == "--socket" and i + 1 < len(args):
        sock_path = args[i + 1]
        i += 2
    elif args[i] == "--data-dir" and i + 1 < len(args):
        data_dir = args[i + 1]
        i += 2
    else:
        i += 1

meta_file = os.environ.get("FAKE_CLI_MG_META", "")
if meta_file:
    with open(meta_file, "a", encoding="utf-8") as mf:
        mf.write(json.dumps({"pid": os.getpid(), "sock": sock_path, "data_dir": data_dir}) + "\n")

srv = socket.socket(socket.AF_UNIX, socket.SOCK_STREAM)
srv.bind(sock_path)
srv.listen(16)

items = {}
seq = 0
while True:
    conn, _ = srv.accept()
    f = conn.makefile("rwb")
    line = f.readline()
    if not line:
        f.close()
        conn.close()
        continue
    req = json.loads(line.decode("utf-8"))
    op = req.get("op", "")
    if op == "validate_write":
        seq += 1
        sid = f"cli-sid-{seq}"
        items[sid] = req.get("entry", "")
        resp = {"allow": True, "stored_id": sid, "state": "allow", "flags": []}
    elif op == "validate_read":
        q = req.get("query", "")
        matched = ""
        for val in items.values():
            if q in val:
                matched = val
                break
        resp = {"allow": True, "content_redacted": matched, "flags": []}
    elif op == "verify_delete":
        items.pop(req.get("id", ""), None)
        resp = {"confirmed": True, "residue_detected": False, "deletion_hash": "h"}
    else:
        resp = {"allow": False}
    f.write((json.dumps(resp) + "\n").encode("utf-8"))
    f.flush()
    f.close()
    conn.close()
`

type cliDaemonMeta struct {
	PID  int    `json:"pid"`
	Sock string `json:"sock"`
}

func setupCLIFakeMemoryGuard(t *testing.T) (binPath string, metaPath string) {
	t.Helper()
	binDir := t.TempDir()
	binPath = filepath.Join(binDir, "memory-guard")
	if err := os.WriteFile(binPath, []byte(fakeCLIMemoryGuardScript), 0o755); err != nil {
		t.Fatalf("write fake memory-guard script: %v", err)
	}
	metaPath = filepath.Join(t.TempDir(), "cli-mg-meta.jsonl")
	t.Setenv("FAKE_CLI_MG_META", metaPath)
	return binPath, metaPath
}

func readSingleCLIDaemonMeta(t *testing.T, metaPath string) cliDaemonMeta {
	t.Helper()
	raw, err := os.ReadFile(metaPath)
	if err != nil {
		t.Fatalf("read meta %q: %v", metaPath, err)
	}
	lines := strings.Split(strings.TrimSpace(string(raw)), "\n")
	if len(lines) == 0 || strings.TrimSpace(lines[0]) == "" {
		t.Fatalf("empty meta file %q", metaPath)
	}
	var m cliDaemonMeta
	if err := json.Unmarshal([]byte(lines[len(lines)-1]), &m); err != nil {
		t.Fatalf("unmarshal meta: %v", err)
	}
	return m
}

// TC-193-01: assembleOrchestrate cleanup terminates memory-guard daemon and removes
// /tmp/mg-sock-* on normal completion and on every assembly error return.
func TestTC193_01_AssembleOrchestrateCleanupClosesPlanStore(t *testing.T) {
	t.Run("normal_env_assembled_cleanup", func(t *testing.T) {
		setBaseConfigEnv(t)
		binPath, metaPath := setupCLIFakeMemoryGuard(t)
		planDir := t.TempDir()
		t.Setenv(orchestrator.EnvVarMemoryGuardBin, binPath)
		t.Setenv(orchestrator.EnvVarPlanStoreDir, planDir)

		var out, errbuf bytes.Buffer
		oc, cleanup, err := assembleOrchestrate(Config{Stdout: &out, Stderr: &errbuf}, assembleOverrides{
			signingKey:   testSigningKey(t),
			policyClient: &perActionPolicy{spawnPlan: policy.DecisionRequireApproval},
			source:       &stubGoalSource{},
		})
		if err != nil {
			t.Fatalf("assembleOrchestrate: %v", err)
		}

		// Trigger PlanStore Put through the live Orchestrator Handle path.
		if _, herr := oc.orch.Handle(context.Background(), supervisor.Task{
			ID:   "g-193",
			Repo: "github.com/example/target",
			Spec: "coding-agent: update widget in github.com/example/target",
		}); herr != nil {
			t.Fatalf("oc.orch.Handle: %v", herr)
		}

		meta := readSingleCLIDaemonMeta(t, metaPath)
		sockDir := filepath.Dir(meta.Sock)
		if err := syscall.Kill(meta.PID, 0); err != nil {
			t.Fatalf("daemon pid %d should be alive before cleanup: %v", meta.PID, err)
		}
		if _, err := os.Stat(sockDir); err != nil {
			t.Fatalf("socket dir %q should exist before cleanup: %v", sockDir, err)
		}

		cleanup()

		if err := syscall.Kill(meta.PID, 0); !errors.Is(err, syscall.ESRCH) {
			t.Fatalf("TC-193-01: expected daemon pid %d dead after cleanup, got: %v", meta.PID, err)
		}
		if _, err := os.Stat(sockDir); !os.IsNotExist(err) {
			t.Fatalf("TC-193-01: expected socket dir %q removed after cleanup, stat err=%v", sockDir, err)
		}
	})

	t.Run("goal_max_attempts_assembly_error_runs_cleanup", func(t *testing.T) {
		setBaseConfigEnv(t)
		binPath, metaPath := setupCLIFakeMemoryGuard(t)
		mgStore, err := orchestrator.NewMemoryGuardPlanStore(binPath, "agent-builder/orchestrator", t.TempDir())
		if err != nil {
			t.Fatalf("NewMemoryGuardPlanStore: %v", err)
		}
		if perr := mgStore.TryPut(orchestrator.Plan{GoalID: "g-err-1", Goal: "test"}); perr != nil {
			t.Fatalf("TryPut: %v", perr)
		}

		meta := readSingleCLIDaemonMeta(t, metaPath)
		sockDir := filepath.Dir(meta.Sock)

		var out, errbuf bytes.Buffer
		_, _, aerr := assembleOrchestrate(Config{Stdout: &out, Stderr: &errbuf}, assembleOverrides{
			signingKey:   testSigningKey(t),
			policyClient: &perActionPolicy{spawnPlan: policy.DecisionAllow},
			planStore:    mgStore,
			getenv: func(k string) string {
				if k == EnvGoalMaxAttempts {
					return "invalid-int"
				}
				return os.Getenv(k)
			},
		})
		if aerr == nil {
			t.Fatal("expected parseGoalMaxAttempts assembly error, got nil")
		}

		if err := syscall.Kill(meta.PID, 0); !errors.Is(err, syscall.ESRCH) {
			t.Fatalf("TC-193-01: expected daemon pid %d dead after goalMaxAttempts error, got: %v", meta.PID, err)
		}
		if _, err := os.Stat(sockDir); !os.IsNotExist(err) {
			t.Fatalf("TC-193-01: expected socket dir %q removed after goalMaxAttempts error, stat err=%v", sockDir, err)
		}
	})

	t.Run("runstore_assembly_error_runs_cleanup", func(t *testing.T) {
		setBaseConfigEnv(t)
		binPath, metaPath := setupCLIFakeMemoryGuard(t)
		mgStore, err := orchestrator.NewMemoryGuardPlanStore(binPath, "agent-builder/orchestrator", t.TempDir())
		if err != nil {
			t.Fatalf("NewMemoryGuardPlanStore: %v", err)
		}
		if perr := mgStore.TryPut(orchestrator.Plan{GoalID: "g-err-2", Goal: "test"}); perr != nil {
			t.Fatalf("TryPut: %v", perr)
		}

		meta := readSingleCLIDaemonMeta(t, metaPath)
		sockDir := filepath.Dir(meta.Sock)

		// Point EnvRunStoreDir at an existing regular file so NewFileStore fails.
		notADir := filepath.Join(t.TempDir(), "file-not-dir")
		if err := os.WriteFile(notADir, []byte("x"), 0o600); err != nil {
			t.Fatalf("write file: %v", err)
		}

		var out, errbuf bytes.Buffer
		_, _, aerr := assembleOrchestrate(Config{Stdout: &out, Stderr: &errbuf}, assembleOverrides{
			signingKey:   testSigningKey(t),
			policyClient: &perActionPolicy{spawnPlan: policy.DecisionAllow},
			planStore:    mgStore,
			getenv: func(k string) string {
				if k == EnvRunStoreDir {
					return notADir
				}
				return os.Getenv(k)
			},
		})
		if aerr == nil {
			t.Fatal("expected runstore assembly error, got nil")
		}

		if err := syscall.Kill(meta.PID, 0); !errors.Is(err, syscall.ESRCH) {
			t.Fatalf("TC-193-01: expected daemon pid %d dead after runstore error, got: %v", meta.PID, err)
		}
		if _, err := os.Stat(sockDir); !os.IsNotExist(err) {
			t.Fatalf("TC-193-01: expected socket dir %q removed after runstore error, stat err=%v", sockDir, err)
		}
	})

	t.Run("early_planner_error_runs_cleanup", func(t *testing.T) {
		setBaseConfigEnv(t)
		t.Setenv(EnvPlanner, "unknown-planner-193")
		binPath, metaPath := setupCLIFakeMemoryGuard(t)
		mgStore, err := orchestrator.NewMemoryGuardPlanStore(binPath, "agent-builder/orchestrator", t.TempDir())
		if err != nil {
			t.Fatalf("NewMemoryGuardPlanStore: %v", err)
		}
		if perr := mgStore.TryPut(orchestrator.Plan{GoalID: "g-err-3", Goal: "test"}); perr != nil {
			t.Fatalf("TryPut: %v", perr)
		}

		meta := readSingleCLIDaemonMeta(t, metaPath)
		sockDir := filepath.Dir(meta.Sock)

		var out, errbuf bytes.Buffer
		_, _, aerr := assembleOrchestrate(Config{Stdout: &out, Stderr: &errbuf}, assembleOverrides{
			signingKey: testSigningKey(t),
			planStore:  mgStore,
		})
		if aerr == nil {
			t.Fatal("expected planner assembly error, got nil")
		}

		if err := syscall.Kill(meta.PID, 0); !errors.Is(err, syscall.ESRCH) {
			t.Fatalf("TC-193-01: expected daemon pid %d dead after planner error, got: %v", meta.PID, err)
		}
		if _, err := os.Stat(sockDir); !os.IsNotExist(err) {
			t.Fatalf("TC-193-01: expected socket dir %q removed after planner error, stat err=%v", sockDir, err)
		}
	})
}
