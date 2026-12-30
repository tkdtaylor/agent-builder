package runstore_test

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/tkdtaylor/agent-builder/internal/runstore"
)

// TC-193-05: Automatic journal compaction bounds journal.jsonl size in FileStore
// and recovers exact latest state of all keys on reopen.
func TestTC193_05_FileStoreAutoCompaction(t *testing.T) {
	dir := t.TempDir()
	store, err := runstore.NewFileStore(dir)
	if err != nil {
		t.Fatalf("NewFileStore: %v", err)
	}
	store.SetCompactThreshold(16)

	keys := []string{"goal-a", "goal-b", "goal-c"}
	wantGoalText := make(map[string]string, len(keys))
	wantAttempt := make(map[string]int, len(keys))

	for i := 0; i < 40; i++ {
		k := keys[i%len(keys)]
		text := fmt.Sprintf("spec-for-%s-update-%d", k, i)
		att := i + 1
		if err := store.Save(runstore.Record{
			GoalID:  k,
			Goal:    text,
			Status:  runstore.StatusRunning,
			Attempt: att,
		}); err != nil {
			t.Fatalf("Save(%d, %s): %v", i, k, err)
		}
		wantGoalText[k] = text
		wantAttempt[k] = att
	}

	snapPath := filepath.Join(dir, "snapshot.json")
	fi, err := os.Stat(snapPath)
	if err != nil {
		t.Fatalf("TC-193-05: expected snapshot.json after auto-compaction: %v", err)
	}
	if perm := fi.Mode().Perm(); perm != 0o600 {
		t.Errorf("TC-193-05: snapshot.json perm = %o, want 600", perm)
	}

	journalData, err := os.ReadFile(filepath.Join(dir, "journal.jsonl"))
	if err != nil {
		t.Fatalf("read journal.jsonl: %v", err)
	}
	lineCount := strings.Count(string(journalData), "\n")
	if lineCount >= 40 {
		t.Fatalf("TC-193-05: journal.jsonl has %d lines, want < 40 (compacted)", lineCount)
	}
	if lineCount != 8 {
		t.Fatalf("TC-193-05: journal.jsonl has %d lines after 40 ops at threshold 16, want 8", lineCount)
	}

	reopened, err := runstore.NewFileStore(dir)
	if err != nil {
		t.Fatalf("reopen NewFileStore: %v", err)
	}
	for _, k := range keys {
		rec, ok, lerr := reopened.Load(k)
		if lerr != nil || !ok {
			t.Fatalf("reopened.Load(%s) = (ok=%v, err=%v)", k, ok, lerr)
		}
		if rec.Goal != wantGoalText[k] || rec.Attempt != wantAttempt[k] {
			t.Fatalf("TC-193-05: reopened.Load(%s) = (Goal=%q, Attempt=%d), want (%q, %d)",
				k, rec.Goal, rec.Attempt, wantGoalText[k], wantAttempt[k])
		}
	}
}
