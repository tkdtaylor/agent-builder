package memoryguard_test

import (
	"bufio"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/tkdtaylor/agent-builder/internal/memoryguard"
)

type mockMGItem struct {
	content  string
	spiffeID string
}

type mockMGServer struct {
	mu           sync.Mutex
	items        map[string]mockMGItem
	seq          int
	lastStoredID string
	lastEntry    string
	deletedIDs   []string
	redactFrom   string
	redactTo     string
}

func newMockMGServer() *mockMGServer {
	return &mockMGServer{
		items: make(map[string]mockMGItem),
	}
}

func (m *mockMGServer) startListener(t *testing.T, sockPath string) net.Listener {
	t.Helper()
	_ = os.Remove(sockPath)
	ln, err := net.Listen("unix", sockPath)
	if err != nil {
		t.Fatalf("net.Listen(%q): %v", sockPath, err)
	}
	go func() {
		for {
			conn, aerr := ln.Accept()
			if aerr != nil {
				return
			}
			go m.handleConn(conn)
		}
	}()
	return ln
}

func (m *mockMGServer) handleConn(c net.Conn) {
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
	var delay time.Duration

	m.mu.Lock()
	switch op {
	case "validate_write":
		m.seq++
		sid := fmt.Sprintf("srv-sid-%d", m.seq)
		entry, _ := req["entry"].(string)
		m.items[sid] = mockMGItem{content: entry, spiffeID: spiffeID}
		m.lastStoredID = sid
		m.lastEntry = entry
		delay = time.Duration(m.seq%3) * time.Millisecond
		resp = map[string]any{
			"allow":     true,
			"stored_id": sid,
			"state":     "allow",
			"flags":     []string{},
		}
	case "validate_read":
		query, _ := req["query"].(string)
		matched := ""
		for _, item := range m.items {
			if strings.Contains(item.content, query) && item.spiffeID == spiffeID {
				matched = item.content
				break
			}
		}
		if matched != "" && m.redactFrom != "" {
			matched = strings.ReplaceAll(matched, m.redactFrom, m.redactTo)
		}
		resp = map[string]any{
			"allow":            true,
			"content_redacted": matched,
			"flags":            []string{},
		}
	case "verify_delete":
		did, _ := req["id"].(string)
		if _, ok := m.items[did]; ok {
			delete(m.items, did)
			m.deletedIDs = append(m.deletedIDs, did)
			resp = map[string]any{
				"confirmed":        true,
				"residue_detected": false,
				"deletion_hash":    "clean-hash",
			}
		} else {
			resp = map[string]any{
				"confirmed":        false,
				"residue_detected": true,
				"residue_summary":  "unknown stored_id",
				"deletion_hash":    "tamper-hash",
			}
		}
	default:
		resp = map[string]any{"allow": false}
	}
	m.mu.Unlock()

	if delay > 0 {
		time.Sleep(delay)
	}
	b, _ := json.Marshal(resp)
	_, _ = c.Write(append(b, '\n'))
}

// TC-193-03: DurableStore concurrent Put ordering, exact key scoping / redacted
// content enforcement, and non-destructive Delete on transient socket dial errors.
func TestTC193_03_DurableStoreConcurrencyRedactionAndDeleteRetry(t *testing.T) {
	t.Run("concurrent_put_ordering_matches_server_and_journal", func(t *testing.T) {
		sockPath := filepath.Join(t.TempDir(), "mg-193-03a.sock")
		srv := newMockMGServer()
		ln := srv.startListener(t, sockPath)
		defer func() { _ = ln.Close() }()

		dir := t.TempDir()
		client := memoryguard.NewClient(sockPath)
		defer func() { _ = client.Close() }()

		store, err := memoryguard.NewDurableStore[string](client, "agent-builder/orchestrator", dir)
		if err != nil {
			t.Fatalf("NewDurableStore: %v", err)
		}
		defer func() { _ = store.Close() }()

		const workers = 20
		var wg sync.WaitGroup
		for i := 0; i < workers; i++ {
			wg.Add(1)
			go func(idx int) {
				defer wg.Done()
				val := fmt.Sprintf("value-from-worker-%02d", idx)
				if perr := store.Put("same-key", val); perr != nil {
					t.Errorf("Put(%d): %v", idx, perr)
				}
			}(i)
		}
		wg.Wait()

		srv.mu.Lock()
		wantSID := srv.lastStoredID
		lastEntry := srv.lastEntry
		srv.mu.Unlock()

		// Extract winning value from server's lastEntry ("mgkey__...\n<json>").
		parts := strings.SplitN(lastEntry, "\n", 2)
		if len(parts) != 2 {
			t.Fatalf("unexpected server entry format: %q", lastEntry)
		}
		var wantVal string
		if err := json.Unmarshal([]byte(parts[1]), &wantVal); err != nil {
			t.Fatalf("unmarshal winning server JSON %q: %v", parts[1], err)
		}

		gotSID, ok := store.StoredID("same-key")
		if !ok || gotSID != wantSID {
			t.Fatalf("TC-193-03(a): DurableStore StoredID = (%q, %v), want (%q, true)", gotSID, ok, wantSID)
		}

		gotVal, ok, err := store.Get("same-key")
		if err != nil || !ok || gotVal != wantVal {
			t.Fatalf("TC-193-03(a): DurableStore Get = (%q, %v, %v), want (%q, true, nil)", gotVal, ok, err, wantVal)
		}

		// Verify journal tail matches the exact winning StoredID and value.
		lines := journalLines(t, dir)
		if len(lines) != workers {
			t.Fatalf("want %d journal lines, got %d", workers, len(lines))
		}
		var tail struct {
			Key      string `json:"key"`
			Value    string `json:"value"`
			StoredID string `json:"stored_id"`
		}
		if err := json.Unmarshal([]byte(lines[len(lines)-1]), &tail); err != nil {
			t.Fatalf("unmarshal journal tail: %v", err)
		}
		if tail.StoredID != wantSID || tail.Value != wantVal {
			t.Fatalf("TC-193-03(a): journal tail = (%q, %q), want (%q, %q)", tail.StoredID, tail.Value, wantSID, wantVal)
		}
	})

	t.Run("transient_delete_dial_error_preserves_stored_id_for_retry", func(t *testing.T) {
		sockPath := filepath.Join(t.TempDir(), "mg-193-03b.sock")
		srv := newMockMGServer()
		ln1 := srv.startListener(t, sockPath)

		dir := t.TempDir()
		client := memoryguard.NewClient(sockPath)
		defer func() { _ = client.Close() }()

		store, err := memoryguard.NewDurableStore[string](client, "agent-builder/orchestrator", dir)
		if err != nil {
			t.Fatalf("NewDurableStore: %v", err)
		}
		defer func() { _ = store.Close() }()

		if err := store.Put("k-retry", "keep-until-confirmed"); err != nil {
			t.Fatalf("Put: %v", err)
		}
		origSID, ok := store.StoredID("k-retry")
		if !ok || origSID == "" {
			t.Fatalf("StoredID before Delete = (%q, %v)", origSID, ok)
		}

		// Inject transient socket dial failure by tearing down listener 1.
		_ = ln1.Close()
		_ = os.Remove(sockPath)

		delErr := store.Delete("k-retry")
		if delErr == nil {
			t.Fatal("TC-193-03(b): expected Delete error while socket is down, got nil")
		}
		if errors.Is(delErr, memoryguard.ErrTamperDetected) {
			t.Fatalf("TC-193-03(b): transient socket failure must not masquerade as ErrTamperDetected: %v", delErr)
		}

		// StoredID must still be intact in memory and on disk.
		sidAfterFail, stillOK := store.StoredID("k-retry")
		if !stillOK || sidAfterFail != origSID {
			t.Fatalf("TC-193-03(b): StoredID after transient Delete error = (%q, %v), want (%q, true)", sidAfterFail, stillOK, origSID)
		}

		// Restore server on the same socket path and retry Delete.
		ln2 := srv.startListener(t, sockPath)
		defer func() { _ = ln2.Close() }()

		if err := store.Delete("k-retry"); err != nil {
			t.Fatalf("TC-193-03(b): retry Delete after socket recovery failed: %v", err)
		}
		if _, exists := store.StoredID("k-retry"); exists {
			t.Fatal("TC-193-03(b): expected entry removed after confirmed Delete retry")
		}

		srv.mu.Lock()
		deleted := append([]string(nil), srv.deletedIDs...)
		srv.mu.Unlock()
		if len(deleted) != 1 || deleted[0] != origSID {
			t.Fatalf("TC-193-03(b): server deletedIDs = %v, want [%s]", deleted, origSID)
		}
	})

	t.Run("exact_key_scoping_and_content_redacted_honored", func(t *testing.T) {
		sockPath := filepath.Join(t.TempDir(), "mg-193-03c.sock")
		srv := newMockMGServer()
		srv.redactFrom = "123-45-6789"
		srv.redactTo = "[REDACTED]"
		ln := srv.startListener(t, sockPath)
		defer func() { _ = ln.Close() }()

		dir := t.TempDir()
		client := memoryguard.NewClient(sockPath)
		defer func() { _ = client.Close() }()

		store, err := memoryguard.NewDurableStore[string](client, "agent-builder/orchestrator", dir)
		if err != nil {
			t.Fatalf("NewDurableStore: %v", err)
		}
		defer func() { _ = store.Close() }()

		if err := store.Put("plan-1", "SSN 123-45-6789"); err != nil {
			t.Fatalf("Put plan-1: %v", err)
		}
		if err := store.Put("plan-10", "other plan"); err != nil {
			t.Fatalf("Put plan-10: %v", err)
		}

		// Get("plan-1") must return the redacted content from memory-guard, never raw PII.
		got, ok, err := store.Get("plan-1")
		if err != nil || !ok {
			t.Fatalf("Get(plan-1) = (%q, %v, %v)", got, ok, err)
		}
		if got != "SSN [REDACTED]" {
			t.Fatalf("TC-193-03: Get(plan-1) = %q, want redacted %q", got, "SSN [REDACTED]")
		}

		// Evict plan-1 directly on the server while plan-10 remains: Get("plan-1")
		// must NOT accidentally substring-match plan-10.
		sid1, _ := store.StoredID("plan-1")
		srv.mu.Lock()
		delete(srv.items, sid1)
		srv.mu.Unlock()

		leaked, ok, err := store.Get("plan-1")
		if ok || leaked != "" || !errors.Is(err, memoryguard.ErrReadGateDenied) {
			t.Fatalf("TC-193-03: Get(plan-1) after server eviction = (%q, %v, %v), want (\"\", false, ErrReadGateDenied)", leaked, ok, err)
		}
	})

	t.Run("overwrite_and_shared_client_delete_no_residue_real_binary", func(t *testing.T) {
		const realBin = "/home/kevin/Code/Public/memory-guard/memory-guard"
		if _, err := os.Stat(realBin); err != nil {
			t.Skipf("real memory-guard binary not present at %s: %v", realBin, err)
		}

		dataDir := t.TempDir()
		client := memoryguard.NewClientWithStoreDir(realBin, dataDir)
		defer func() { _ = client.Close() }()

		store1, err := memoryguard.NewDurableStore[string](client, "worker-1", dataDir)
		if err != nil {
			t.Fatalf("NewDurableStore worker-1: %v", err)
		}
		if err := store1.Put("shared-key", "alpha release plan"); err != nil {
			t.Fatalf("first Put: %v", err)
		}
		if err := store1.Put("shared-key", "alpha release plan"); err != nil {
			t.Fatalf("overwrite Put with identical payload: %v", err)
		}

		store2, err := memoryguard.NewDurableStore[string](client, "worker-2", dataDir)
		if err != nil {
			t.Fatalf("NewDurableStore worker-2: %v", err)
		}
		if _, ok, rerr := store2.Get("shared-key"); ok || !errors.Is(rerr, memoryguard.ErrReadGateDenied) {
			t.Fatalf("worker-2 Get = (ok=%v, err=%v), want ErrReadGateDenied", ok, rerr)
		}

		if err := store1.Delete("shared-key"); err != nil {
			t.Fatalf("TC-193-03: store1.Delete after overwrite and shared-client read failed with false residue: %v", err)
		}
	})
}
