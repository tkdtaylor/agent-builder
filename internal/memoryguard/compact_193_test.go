package memoryguard_test

import (
	"fmt"
	"os"
	"path/filepath"
	"testing"

	"github.com/tkdtaylor/agent-builder/internal/memoryguard"
)

// TC-193-05: Automatic journal compaction bounds journal.jsonl size in DurableStore
// and preserves exact latest state across reopen.
func TestTC193_05_DurableStoreAutoCompaction(t *testing.T) {
	stub := newStubRunner()
	allowWrite(stub)
	allowRead(stub)
	client := memoryguard.NewClientWithRunner("/stub/memory-guard", stub)

	dir := t.TempDir()
	store, err := memoryguard.NewDurableStore[string](client, "agent-builder/orchestrator", dir)
	if err != nil {
		t.Fatalf("NewDurableStore: %v", err)
	}
	store.SetCompactThreshold(16)

	keys := []string{"k1", "k2", "k3"}
	wantLatest := make(map[string]string, len(keys))
	for i := 0; i < 40; i++ {
		k := keys[i%len(keys)]
		v := fmt.Sprintf("val-%s-iter-%d", k, i)
		if err := store.Put(k, v); err != nil {
			t.Fatalf("Put(%d, %s): %v", i, k, err)
		}
		wantLatest[k] = v
	}

	snapPath := filepath.Join(dir, "snapshot.json")
	fi, err := os.Stat(snapPath)
	if err != nil {
		t.Fatalf("TC-193-05: expected snapshot.json after auto-compaction: %v", err)
	}
	if perm := fi.Mode().Perm(); perm != 0o600 {
		t.Errorf("TC-193-05: snapshot.json perm = %o, want 600", perm)
	}

	lines := journalLines(t, dir)
	if len(lines) >= 40 {
		t.Fatalf("TC-193-05: journal.jsonl has %d lines, want < 40 (compacted)", len(lines))
	}
	if len(lines) != 8 {
		t.Fatalf("TC-193-05: journal.jsonl has %d lines after 40 ops at threshold 16, want 8", len(lines))
	}

	reopened, err := memoryguard.NewDurableStore[string](client, "agent-builder/orchestrator", dir)
	if err != nil {
		t.Fatalf("reopen NewDurableStore: %v", err)
	}
	for _, k := range keys {
		got, ok, gerr := reopened.Get(k)
		if gerr != nil || !ok || got != wantLatest[k] {
			t.Fatalf("TC-193-05: reopened.Get(%s) = (%q, %v, %v), want (%q, true, nil)", k, got, ok, gerr, wantLatest[k])
		}
	}
}
