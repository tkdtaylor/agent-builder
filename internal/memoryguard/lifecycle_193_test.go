package memoryguard_test

import (
	"encoding/json"
	"errors"
	"go/parser"
	"go/token"
	"net"
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/tkdtaylor/agent-builder/internal/memoryguard"
)

const fakeMemoryGuardDaemonScript = `#!/usr/bin/env python3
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
        sys.stderr.write("  -socket string\n        unix socket path\n  -data-dir string\n        persistent store directory\n")
        sys.exit(0)
    elif args[i] == "--socket" and i + 1 < len(args):
        sock_path = args[i + 1]
        i += 2
    elif args[i] == "--data-dir" and i + 1 < len(args):
        data_dir = args[i + 1]
        i += 2
    else:
        i += 1

if not sock_path:
    sys.stderr.write("missing --socket\n")
    sys.exit(2)

meta_file = os.environ.get("FAKE_MG_META_FILE", "")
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

exit_once_flag = os.environ.get("FAKE_MG_EXIT_ONCE_MARKER", "")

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
        sid = f"fake-sid-{os.getpid()}-{seq}"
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
            resp = {"confirmed": True, "residue_detected": False, "deletion_hash": "ok"}
        else:
            resp = {"confirmed": False, "residue_detected": True, "residue_summary": "unknown id", "deletion_hash": "bad"}
    else:
        resp = {"allow": False}
    f.write((json.dumps(resp) + "\n").encode("utf-8"))
    f.flush()
    f.close()
    conn.close()
    if exit_once_flag and not os.path.exists(exit_once_flag):
        with open(exit_once_flag, "w", encoding="utf-8") as ef:
            ef.write(str(os.getpid()))
        srv.close()
        os._exit(1)
`

type fakeDaemonMeta struct {
	PID     int    `json:"pid"`
	Sock    string `json:"sock"`
	DataDir string `json:"data_dir"`
}

func writeFakeMemoryGuardBin(t *testing.T) string {
	t.Helper()
	binDir := t.TempDir()
	binPath := filepath.Join(binDir, "memory-guard")
	if err := os.WriteFile(binPath, []byte(fakeMemoryGuardDaemonScript), 0o755); err != nil {
		t.Fatalf("write fake memory-guard binary: %v", err)
	}
	return binPath
}

func readDaemonMetaLines(t *testing.T, metaPath string) []fakeDaemonMeta {
	t.Helper()
	raw, err := os.ReadFile(metaPath)
	if err != nil {
		t.Fatalf("read daemon meta %q: %v", metaPath, err)
	}
	lines := strings.Split(strings.TrimSpace(string(raw)), "\n")
	out := make([]fakeDaemonMeta, 0, len(lines))
	for _, line := range lines {
		if strings.TrimSpace(line) == "" {
			continue
		}
		var m fakeDaemonMeta
		if err := json.Unmarshal([]byte(line), &m); err != nil {
			t.Fatalf("unmarshal daemon meta %q: %v", line, err)
		}
		out = append(out, m)
	}
	return out
}

// TC-193-01: memory-guard daemon is cleanly terminated on Close(), reaps crashed
// children without zombie Signal(0) false positives, and bounds wedged socket hangs.
func TestTC193_01_DaemonLifecycleReapAndSocketDeadline(t *testing.T) {
	t.Run("close_terminates_daemon_and_removes_socket_dir", func(t *testing.T) {
		binPath := writeFakeMemoryGuardBin(t)
		metaPath := filepath.Join(t.TempDir(), "daemon-meta.jsonl")
		t.Setenv("FAKE_MG_META_FILE", metaPath)

		storeDir := t.TempDir()
		client := memoryguard.NewClientWithStoreDir(binPath, storeDir)
		store, err := memoryguard.NewDurableStore[string](client, "agent-builder/orchestrator", storeDir)
		if err != nil {
			t.Fatalf("NewDurableStore: %v", err)
		}

		if err := store.Put("k1", "v1"); err != nil {
			t.Fatalf("store.Put: %v", err)
		}

		metas := readDaemonMetaLines(t, metaPath)
		if len(metas) != 1 {
			t.Fatalf("want 1 daemon spawn, got %d", len(metas))
		}
		pid := metas[0].PID
		sockDir := filepath.Dir(metas[0].Sock)

		if err := syscall.Kill(pid, 0); err != nil {
			t.Fatalf("expected daemon pid %d alive before Close, got: %v", pid, err)
		}
		if _, err := os.Stat(sockDir); err != nil {
			t.Fatalf("expected socket dir %q present before Close: %v", sockDir, err)
		}

		if err := store.Close(); err != nil {
			t.Fatalf("store.Close: %v", err)
		}

		if err := syscall.Kill(pid, 0); !errors.Is(err, syscall.ESRCH) {
			t.Fatalf("TC-193-01(a): expected daemon pid %d dead (ESRCH) immediately after Close, got: %v", pid, err)
		}
		if _, err := os.Stat(sockDir); !os.IsNotExist(err) {
			t.Fatalf("TC-193-01(a): expected socket dir %q removed immediately after Close, stat err=%v", sockDir, err)
		}
	})

	t.Run("crashed_child_reaped_and_respawned", func(t *testing.T) {
		binPath := writeFakeMemoryGuardBin(t)
		metaPath := filepath.Join(t.TempDir(), "daemon-meta-crash.jsonl")
		exitOnceMarker := filepath.Join(t.TempDir(), "exited-once.marker")
		t.Setenv("FAKE_MG_META_FILE", metaPath)
		t.Setenv("FAKE_MG_EXIT_ONCE_MARKER", exitOnceMarker)

		storeDir := t.TempDir()
		client := memoryguard.NewClientWithStoreDir(binPath, storeDir)
		store, err := memoryguard.NewDurableStore[string](client, "agent-builder/orchestrator", storeDir)
		if err != nil {
			t.Fatalf("NewDurableStore: %v", err)
		}
		defer func() { _ = store.Close() }()

		if err := store.Put("k-crash", "survives-crash"); err != nil {
			t.Fatalf("first Put: %v", err)
		}

		// Wait briefly for the first daemon's post-response exit to be reaped by cmd.Wait().
		metas1 := readDaemonMetaLines(t, metaPath)
		if len(metas1) != 1 {
			t.Fatalf("want 1 daemon meta after first Put, got %d", len(metas1))
		}
		firstPID := metas1[0].PID
		firstSockDir := filepath.Dir(metas1[0].Sock)

		deadline := time.Now().Add(2 * time.Second)
		reaped := false
		for time.Now().Before(deadline) {
			if errors.Is(syscall.Kill(firstPID, 0), syscall.ESRCH) {
				reaped = true
				break
			}
			time.Sleep(15 * time.Millisecond)
		}
		if !reaped {
			t.Fatalf("TC-193-01(b): crashed child pid %d was not reaped (zombie left unwaited)", firstPID)
		}

		// Issue a second request: must respawn a fresh daemon cleanly and read back data.
		got, ok, err := store.Get("k-crash")
		if err != nil || !ok || got != "survives-crash" {
			t.Fatalf("TC-193-01(b): Get after respawn = (%q, %v, %v), want (survives-crash, true, nil)", got, ok, err)
		}

		metas2 := readDaemonMetaLines(t, metaPath)
		if len(metas2) != 2 {
			t.Fatalf("TC-193-01(b): want 2 daemon spawns after crash+respawn, got %d", len(metas2))
		}
		if metas2[1].PID == firstPID {
			t.Fatalf("TC-193-01(b): expected distinct respawned PID, got same PID %d", firstPID)
		}
		if _, err := os.Stat(firstSockDir); !os.IsNotExist(err) {
			t.Fatalf("TC-193-01(b): expected old socket dir %q cleaned up before respawn, stat err=%v", firstSockDir, err)
		}
	})

	t.Run("wedged_socket_fails_closed_within_deadline", func(t *testing.T) {
		sockPath := filepath.Join(t.TempDir(), "wedged.sock")
		ln, err := net.Listen("unix", sockPath)
		if err != nil {
			t.Fatalf("net.Listen unix: %v", err)
		}
		unblock := make(chan struct{})
		defer func() {
			close(unblock)
			_ = ln.Close()
		}()

		go func() {
			for {
				conn, aerr := ln.Accept()
				if aerr != nil {
					return
				}
				go func(c net.Conn) {
					defer func() { _ = c.Close() }()
					<-unblock
				}(conn)
			}
		}()

		client := memoryguard.NewClient(sockPath).WithSocketTimeout(150 * time.Millisecond)
		defer func() { _ = client.Close() }()

		start := time.Now()
		_, _, rerr := client.ValidateRead("query-key", "agent-builder/orchestrator")
		elapsed := time.Since(start)

		if rerr == nil {
			t.Fatal("TC-193-01(c): expected ValidateRead on wedged socket to fail closed, got nil error")
		}
		if elapsed >= time.Second {
			t.Fatalf("TC-193-01(c): ValidateRead took %s, want < 1s with 150ms socket timeout", elapsed)
		}
	})
}

// TC-193-06: Leaf isolation check for internal/memoryguard (F-012) and internal/runstore (F-015).
func TestTC193_06_LeafIsolationImports(t *testing.T) {
	for _, pkgDir := range []string{".", "../runstore"} {
		entries, err := os.ReadDir(pkgDir)
		if err != nil {
			t.Fatalf("ReadDir(%q): %v", pkgDir, err)
		}
		fset := token.NewFileSet()
		for _, entry := range entries {
			name := entry.Name()
			if entry.IsDir() || !strings.HasSuffix(name, ".go") || strings.HasSuffix(name, "_test.go") {
				continue
			}
			fullPath := filepath.Join(pkgDir, name)
			astFile, perr := parser.ParseFile(fset, fullPath, nil, parser.ImportsOnly)
			if perr != nil {
				t.Fatalf("ParseFile(%q): %v", fullPath, perr)
			}
			for _, imp := range astFile.Imports {
				impPath := strings.Trim(imp.Path.Value, `"`)
				if strings.Contains(impPath, "github.com/tkdtaylor/agent-builder/internal/") {
					t.Errorf("TC-193-06: leaf file %s imports forbidden internal package %q", fullPath, impPath)
				}
			}
		}
	}
}
