package orchestrator_test

import (
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"syscall"
	"testing"

	"github.com/tkdtaylor/agent-builder/internal/orchestrator"
	"github.com/tkdtaylor/agent-builder/internal/supervisor"
)

const persistentFakeMemoryGuardScript = `#!/usr/bin/env python3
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

meta_file = os.environ.get("FAKE_RESTART_MG_META", "")
if meta_file:
    with open(meta_file, "a", encoding="utf-8") as mf:
        mf.write(json.dumps({"pid": os.getpid(), "sock": sock_path, "data_dir": data_dir}) + "\n")

store_file = os.path.join(data_dir, "items.json") if data_dir else ""
items = {}
seq = 0
if store_file and os.path.exists(store_file):
    with open(store_file, "r", encoding="utf-8") as sf:
        loaded = json.load(sf)
        items = loaded.get("items", {})
        seq = loaded.get("seq", 0)

def save_store():
    if not store_file:
        return
    os.makedirs(os.path.dirname(store_file), exist_ok=True)
    tmp = store_file + ".tmp"
    with open(tmp, "w", encoding="utf-8") as sf:
        json.dump({"items": items, "seq": seq}, sf)
    os.replace(tmp, store_file)

srv = socket.socket(socket.AF_UNIX, socket.SOCK_STREAM)
srv.bind(sock_path)
srv.listen(16)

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
    ident = req.get("identity") or {}
    spiffe_id = ident.get("spiffe_id", "")
    if op == "validate_write":
        seq += 1
        sid = f"restart-sid-{os.getpid()}-{seq}"
        items[sid] = {"content": req.get("entry", ""), "spiffe_id": spiffe_id}
        save_store()
        resp = {"allow": True, "stored_id": sid, "state": "allow", "flags": []}
    elif op == "validate_read":
        q = req.get("query", "")
        matched = ""
        for item in items.values():
            if q in item.get("content", "") and item.get("spiffe_id", "") == spiffe_id:
                matched = item.get("content", "")
                break
        resp = {"allow": True, "content_redacted": matched, "flags": []}
    elif op == "verify_delete":
        did = req.get("id", "")
        if did in items:
            del items[did]
            save_store()
            resp = {"confirmed": True, "residue_detected": False, "deletion_hash": "clean"}
        else:
            resp = {"confirmed": False, "residue_detected": True, "residue_summary": "missing stored_id", "deletion_hash": "tamper"}
    else:
        resp = {"allow": False}
    f.write((json.dumps(resp) + "\n").encode("utf-8"))
    f.flush()
    f.close()
    conn.close()
`

// TC-193-02: MemoryGuardPlanStore survives full process + daemon restart without
// false ErrReadGateDenied or ErrTamperDetected.
func TestTC193_02_MemoryGuardPlanStoreSurvivesDaemonRestart(t *testing.T) {
	samplePlan := orchestrator.Plan{
		GoalID: "goal-restart-193",
		Goal:   "coding-agent: harden plan persistence across daemon restarts",
		SubGoals: []orchestrator.SubGoal{
			{
				RecipeName: "coding-agent",
				Task: supervisor.Task{
					ID:   "goal-restart-193/1",
					Repo: "github.com/example/service",
					Spec: "harden plan persistence across daemon restarts",
				},
				TargetRepo: "github.com/example/service",
			},
		},
	}

	t.Run("persistent_dir_fake_daemon", func(t *testing.T) {
		binDir := t.TempDir()
		binPath := filepath.Join(binDir, "memory-guard")
		if err := os.WriteFile(binPath, []byte(persistentFakeMemoryGuardScript), 0o755); err != nil {
			t.Fatalf("write fake daemon: %v", err)
		}
		metaPath := filepath.Join(t.TempDir(), "restart-meta.jsonl")
		t.Setenv("FAKE_RESTART_MG_META", metaPath)

		planStoreDir := t.TempDir()

		store1, err := orchestrator.NewMemoryGuardPlanStore(binPath, "agent-builder/orchestrator", planStoreDir)
		if err != nil {
			t.Fatalf("store1 NewMemoryGuardPlanStore: %v", err)
		}
		if err := store1.TryPut(samplePlan); err != nil {
			t.Fatalf("store1.TryPut: %v", err)
		}
		sid1, ok := store1.StoredID(samplePlan.GoalID)
		if !ok || sid1 == "" {
			t.Fatalf("store1.StoredID = (%q, %v), want non-empty true", sid1, ok)
		}

		// Close store1, terminating daemon 1 completely.
		if err := store1.Close(); err != nil {
			t.Fatalf("store1.Close: %v", err)
		}

		rawMeta1, err := os.ReadFile(metaPath)
		if err != nil {
			t.Fatalf("read meta after store1: %v", err)
		}
		var meta1 struct {
			PID int `json:"pid"`
		}
		if err := json.Unmarshal([]byte(strings.TrimSpace(string(rawMeta1))), &meta1); err != nil {
			t.Fatalf("parse meta1: %v", err)
		}
		if err := syscall.Kill(meta1.PID, 0); !errors.Is(err, syscall.ESRCH) {
			t.Fatalf("daemon 1 pid %d still alive after store1.Close: %v", meta1.PID, err)
		}

		// Construct store2 on the same planStoreDir (spawning daemon 2).
		store2, err := orchestrator.NewMemoryGuardPlanStore(binPath, "agent-builder/orchestrator", planStoreDir)
		if err != nil {
			t.Fatalf("store2 NewMemoryGuardPlanStore: %v", err)
		}
		defer func() { _ = store2.Close() }()

		got, ok := store2.Get(samplePlan.GoalID)
		if !ok {
			t.Fatal("TC-193-02: store2.Get returned ok=false (false ErrReadGateDenied after daemon restart)")
		}
		if !reflect.DeepEqual(got, samplePlan) {
			t.Fatalf("TC-193-02: store2.Get = %+v, want %+v", got, samplePlan)
		}

		if err := store2.TryDelete(samplePlan.GoalID); err != nil {
			t.Fatalf("TC-193-02: store2.TryDelete returned false tamper/error after daemon restart: %v", err)
		}

		if _, stillThere := store2.Get(samplePlan.GoalID); stillThere {
			t.Fatal("TC-193-02: plan still present after store2.TryDelete")
		}

		rawMeta2, err := os.ReadFile(metaPath)
		if err != nil {
			t.Fatalf("read meta after store2: %v", err)
		}
		lines := strings.Split(strings.TrimSpace(string(rawMeta2)), "\n")
		if len(lines) != 2 {
			t.Fatalf("expected 2 distinct daemon spawns across restart, got %d", len(lines))
		}
	})

	t.Run("real_memory_guard_binary", func(t *testing.T) {
		const realBin = "/home/kevin/Code/Public/memory-guard/memory-guard"
		if _, err := os.Stat(realBin); err != nil {
			t.Skipf("real memory-guard binary not present at %s: %v", realBin, err)
		}

		planStoreDir := t.TempDir()

		store1, err := orchestrator.NewMemoryGuardPlanStore(realBin, "agent-builder/orchestrator", planStoreDir)
		if err != nil {
			t.Fatalf("store1 NewMemoryGuardPlanStore (real): %v", err)
		}
		if err := store1.TryPut(samplePlan); err != nil {
			_ = store1.Close()
			t.Fatalf("store1.TryPut (real): %v", err)
		}
		if err := store1.Close(); err != nil {
			t.Fatalf("store1.Close (real): %v", err)
		}

		store2, err := orchestrator.NewMemoryGuardPlanStore(realBin, "agent-builder/orchestrator", planStoreDir)
		if err != nil {
			t.Fatalf("store2 NewMemoryGuardPlanStore (real): %v", err)
		}
		defer func() { _ = store2.Close() }()

		got, ok := store2.Get(samplePlan.GoalID)
		if !ok {
			t.Fatal("TC-193-02 (real): store2.Get returned ok=false after daemon restart")
		}
		if !reflect.DeepEqual(got, samplePlan) {
			t.Fatalf("TC-193-02 (real): store2.Get = %+v, want %+v", got, samplePlan)
		}

		if err := store2.TryDelete(samplePlan.GoalID); err != nil {
			t.Fatalf("TC-193-02 (real): store2.TryDelete failed after daemon restart: %v", err)
		}
	})
}
