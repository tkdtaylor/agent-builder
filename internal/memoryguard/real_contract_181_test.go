package memoryguard_test

import (
	"bufio"
	"encoding/json"
	"errors"
	"net"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"

	"github.com/tkdtaylor/agent-builder/internal/memoryguard"
)

// TC-181-01: Principal identity object serialization.
func TestTC181_01_PrincipalIdentitySerialization(t *testing.T) {
	stub := newStubRunner()
	stub.setResponse("validate_write", map[string]any{
		"allow":     true,
		"stored_id": "sid-181-01",
		"state":     "allow",
		"flags":     []string{},
	})
	stub.setResponse("validate_read", map[string]any{
		"allow":            true,
		"content_redacted": "result-181-01",
		"flags":            []string{},
	})

	client := memoryguard.NewClientWithRunner("/stub/memory-guard", stub)

	// ValidateWrite with plain caller identity "orchestrator".
	_, err := client.ValidateWrite("hello", "orchestrator")
	if err != nil {
		t.Fatalf("ValidateWrite: unexpected error: %v", err)
	}

	if len(stub.calls) != 1 {
		t.Fatalf("want 1 call, got %d", len(stub.calls))
	}
	writeCall := stub.calls[0]
	id1, ok := writeCall.req["identity"].(map[string]any)
	if !ok {
		t.Fatalf("identity wire shape must be a JSON object, got: %T (%v)", writeCall.req["identity"], writeCall.req["identity"])
	}
	if id1["spiffe_id"] != "spiffe://agent-builder.local/orchestrator" {
		t.Errorf("spiffe_id: want %q, got %q", "spiffe://agent-builder.local/orchestrator", id1["spiffe_id"])
	}
	if id1["trust_tier"] != "attested" {
		t.Errorf("trust_tier: want %q, got %q", "attested", id1["trust_tier"])
	}

	// ValidateRead with explicit spiffe URI "spiffe://custom.domain/worker-1".
	_, _, err = client.ValidateRead("q", "spiffe://custom.domain/worker-1")
	if err != nil {
		t.Fatalf("ValidateRead: unexpected error: %v", err)
	}

	if len(stub.calls) != 2 {
		t.Fatalf("want 2 calls, got %d", len(stub.calls))
	}
	readCall := stub.calls[1]
	id2, ok := readCall.req["identity"].(map[string]any)
	if !ok {
		t.Fatalf("identity wire shape must be a JSON object, got: %T (%v)", readCall.req["identity"], readCall.req["identity"])
	}
	if id2["spiffe_id"] != "spiffe://custom.domain/worker-1" {
		t.Errorf("spiffe_id: want %q, got %q", "spiffe://custom.domain/worker-1", id2["spiffe_id"])
	}
	if id2["trust_tier"] != "attested" {
		t.Errorf("trust_tier: want %q, got %q", "attested", id2["trust_tier"])
	}

	// Empty identity omits identity or sends nil.
	_, err = client.ValidateWrite("hello", "")
	if err != nil {
		t.Fatalf("ValidateWrite empty id: %v", err)
	}
	emptyCall := stub.calls[2]
	if emptyCall.req["identity"] != nil {
		t.Errorf("empty identity: want nil/omitted, got %v", emptyCall.req["identity"])
	}
}

// TC-181-02: Quarantine state on ValidateWrite fails closed.
func TestTC181_02_QuarantineStateFailsClosed(t *testing.T) {
	stub := newStubRunner()
	stub.setResponse("validate_write", map[string]any{
		"allow":     true,
		"state":     "quarantine",
		"stored_id": "m1",
		"flags":     []string{"borderline_injection"},
	})

	client := memoryguard.NewClientWithRunner("/stub/memory-guard", stub)

	// Direct ValidateWrite call.
	storedID, err := client.ValidateWrite("suspicious text", "agent-builder/worker")
	if err == nil {
		t.Fatalf("ValidateWrite on quarantine: want error, got nil (storedID=%q)", storedID)
	}
	if !errors.Is(err, memoryguard.ErrWriteDenied) {
		t.Errorf("ValidateWrite err: want errors.Is ErrWriteDenied, got: %v", err)
	}
	if !errors.Is(err, memoryguard.ErrWriteGateDenied) {
		t.Errorf("ValidateWrite err: want errors.Is ErrWriteGateDenied, got: %v", err)
	}

	// DurableStore.Put call must fail closed and write nothing to journal.
	dir := t.TempDir()
	store, err := memoryguard.NewDurableStore[string](client, "agent-builder/worker", dir)
	if err != nil {
		t.Fatalf("NewDurableStore: %v", err)
	}

	putErr := store.Put("quarantine-key", "suspicious text")
	if putErr == nil {
		t.Fatal("store.Put on quarantine: want error, got nil")
	}
	if !errors.Is(putErr, memoryguard.ErrWriteDenied) {
		t.Errorf("store.Put err: want errors.Is ErrWriteDenied, got: %v", putErr)
	}
	if lines := journalLines(t, dir); len(lines) != 0 {
		t.Fatalf("quarantined entry must not be persisted to journal, got %d lines", len(lines))
	}

	// Block state also fails closed.
	stub.setResponse("validate_write", map[string]any{
		"allow":     false,
		"state":     "block",
		"stored_id": "",
		"flags":     []string{"injection_blocked"},
	})
	_, blockErr := client.ValidateWrite("malicious text", "agent-builder/worker")
	if blockErr == nil || !errors.Is(blockErr, memoryguard.ErrWriteDenied) {
		t.Errorf("block state: want ErrWriteDenied, got: %v", blockErr)
	}
}

// TC-181-03: Empty content_redacted on ValidateRead fails closed.
func TestTC181_03_EmptyContentRedactedFailsClosed(t *testing.T) {
	stub := newStubRunner()
	allowWrite(stub)
	dir := t.TempDir()
	client := memoryguard.NewClientWithRunner("/stub/memory-guard", stub)

	store, err := memoryguard.NewDurableStore[string](client, "agent-builder/worker", dir)
	if err != nil {
		t.Fatalf("NewDurableStore: %v", err)
	}

	if err := store.Put("k1", "confidential-data"); err != nil {
		t.Fatalf("Put: %v", err)
	}

	// Configure runner to return allow=true with explicit empty content_redacted.
	stub.setResponse("validate_read", map[string]any{
		"allow":            true,
		"content_redacted": "",
		"flags":            []string{"read_restricted"},
	})

	val, ok, err := store.Get("k1")
	if ok || val != "" {
		t.Fatalf("store.Get on empty content_redacted: want (\"\", false), got (%q, %v)", val, ok)
	}
	if !errors.Is(err, memoryguard.ErrReadGateDenied) {
		t.Fatalf("store.Get err: want ErrReadGateDenied, got: %v", err)
	}

	// Direct ValidateRead call also fails closed.
	content, flags, rErr := client.ValidateRead("k1", "agent-builder/worker")
	if content != "" {
		t.Errorf("content: want empty, got %q", content)
	}
	if !errors.Is(rErr, memoryguard.ErrReadGateDenied) {
		t.Errorf("ValidateRead err: want ErrReadGateDenied, got: %v", rErr)
	}
	if len(flags) != 1 || flags[0] != "read_restricted" {
		t.Errorf("flags: want [read_restricted], got %v", flags)
	}

	// Legacy stub omitting content_redacted entirely allows the read.
	stub.setResponse("validate_read", map[string]any{
		"allow": true,
		"flags": []string{},
	})
	legacyVal, legacyOK, legacyErr := store.Get("k1")
	if legacyErr != nil || !legacyOK || legacyVal != "confidential-data" {
		t.Fatalf("legacy store.Get: want (confidential-data, true, nil), got (%q, %v, %v)", legacyVal, legacyOK, legacyErr)
	}
}

// TC-181-04: Unix domain socket IPC and cross-identity read isolation.
func TestTC181_04_UnixSocketTransportAndReadIsolation(t *testing.T) {
	// Start an in-process mock Unix domain socket server.
	sockDir := t.TempDir()
	sockPath := filepath.Join(sockDir, "mock-memoryguard.sock")

	ln, err := net.Listen("unix", sockPath)
	if err != nil {
		t.Fatalf("net.Listen unix: %v", err)
	}
	defer func() { _ = ln.Close() }()

	type storedItem struct {
		content  string
		spiffeID string
	}

	var mu sync.Mutex
	items := make(map[string]storedItem)
	idSeq := 0

	go func() {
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
				var req map[string]any
				if err := json.Unmarshal(line, &req); err != nil {
					return
				}
				op, _ := req["op"].(string)
				idObj, _ := req["identity"].(map[string]any)
				spiffeID, _ := idObj["spiffe_id"].(string)

				var resp map[string]any
				mu.Lock()
				switch op {
				case "validate_write":
					idSeq++
					storedID := "mock-sid-" + string(rune('0'+idSeq))
					entry, _ := req["entry"].(string)
					items[storedID] = storedItem{content: entry, spiffeID: spiffeID}
					resp = map[string]any{
						"allow":     true,
						"stored_id": storedID,
						"state":     "allow",
						"flags":     []string{},
					}
				case "validate_read":
					query, _ := req["query"].(string)
					var matchContent string
					found := false
					for _, item := range items {
						if strings.Contains(item.content, query) {
							if item.spiffeID == spiffeID {
								matchContent = item.content
								found = true
								break
							}
						}
					}
					if found {
						resp = map[string]any{
							"allow":            true,
							"content_redacted": matchContent,
							"flags":            []string{},
						}
					} else {
						resp = map[string]any{
							"allow":            true,
							"content_redacted": "",
							"flags":            []string{},
						}
					}
				case "verify_delete":
					deleteID, _ := req["id"].(string)
					delete(items, deleteID)
					resp = map[string]any{
						"confirmed":        true,
						"residue_detected": false,
						"deletion_hash":    "mock-hash",
					}
				default:
					resp = map[string]any{"allow": false}
				}
				mu.Unlock()

				b, _ := json.Marshal(resp)
				_, _ = c.Write(append(b, '\n'))
			}(conn)
		}
	}()

	client := memoryguard.NewClient(sockPath)
	defer func() { _ = client.Close() }()

	dataDir := t.TempDir()

	// 1. Write with identity worker-1.
	store1, err := memoryguard.NewDurableStore[string](client, "worker-1", dataDir)
	if err != nil {
		t.Fatalf("NewDurableStore worker-1: %v", err)
	}
	defer func() { _ = store1.Close() }()

	if err := store1.Put("doc-42", "payload-for-worker-1"); err != nil {
		t.Fatalf("store1.Put: %v", err)
	}

	// 2. Read matching identity with store1.
	val1, ok1, err1 := store1.Get("doc-42")
	if err1 != nil || !ok1 || val1 != "payload-for-worker-1" {
		t.Fatalf("store1.Get: want (payload-for-worker-1, true, nil), got (%q, %v, %v)", val1, ok1, err1)
	}

	// 3. Read mismatched identity with worker-2 (cross-identity read isolation).
	store2, err := memoryguard.NewDurableStore[string](client, "worker-2", dataDir)
	if err != nil {
		t.Fatalf("NewDurableStore worker-2: %v", err)
	}
	defer func() { _ = store2.Close() }()

	val2, ok2, err2 := store2.Get("doc-42")
	if ok2 || val2 != "" {
		t.Fatalf("store2.Get cross-identity: want (\"\", false), got (%q, %v)", val2, ok2)
	}
	if !errors.Is(err2, memoryguard.ErrReadGateDenied) {
		t.Fatalf("store2.Get cross-identity err: want ErrReadGateDenied, got: %v", err2)
	}

	// 4. Delete with worker-1.
	if err := store1.Delete("doc-42"); err != nil {
		t.Fatalf("store1.Delete: %v", err)
	}
}

// TC-181-04 (L5): End-to-end verification against real memory-guard daemon binary.
func TestTC181_04_RealMemoryGuardBinary_L5(t *testing.T) {
	realBin := "/home/kevin/Code/Public/memory-guard/memory-guard"
	if _, err := os.Stat(realBin); err != nil {
		t.Skipf("real memory-guard binary not present at %s, skipping L5 test: %v", realBin, err)
	}

	client := memoryguard.NewClient(realBin)
	defer func() { _ = client.Close() }()

	dataDir := t.TempDir()

	// 1. Put through DurableStore with worker-1.
	store1, err := memoryguard.NewDurableStore[string](client, "worker-1", dataDir)
	if err != nil {
		t.Fatalf("NewDurableStore worker-1: %v", err)
	}
	defer func() { _ = store1.Close() }()

	key := "l5-agent-plan"
	payload := "deploy release v2.0 safely"
	if err := store1.Put(key, payload); err != nil {
		t.Fatalf("store1.Put against real binary: %v", err)
	}

	// 2. Read with matching identity (worker-1).
	val1, ok1, err1 := store1.Get(key)
	if err1 != nil || !ok1 || val1 != payload {
		t.Fatalf("store1.Get matching identity: want (%q, true, nil), got (%q, %v, %v)", payload, val1, ok1, err1)
	}

	// 3. Read with mismatched identity (worker-2) fails closed with ErrReadGateDenied.
	store2, err := memoryguard.NewDurableStore[string](client, "worker-2", dataDir)
	if err != nil {
		t.Fatalf("NewDurableStore worker-2: %v", err)
	}
	defer func() { _ = store2.Close() }()

	val2, ok2, err2 := store2.Get(key)
	if ok2 || val2 != "" {
		t.Fatalf("store2.Get mismatched identity: want (\"\", false), got (%q, %v)", val2, ok2)
	}
	if !errors.Is(err2, memoryguard.ErrReadGateDenied) {
		t.Fatalf("store2.Get mismatched identity: want ErrReadGateDenied, got: %v", err2)
	}

	// 4. VerifyDelete through DurableStore.
	if err := store1.Delete(key); err != nil {
		t.Fatalf("store1.Delete: %v", err)
	}
}
