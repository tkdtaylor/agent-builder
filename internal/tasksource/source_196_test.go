package tasksource

import (
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
)

// TestTC196_05_StatusNormalizationNumericSortAndCaseInsensitiveWriter tests TC-196-05:
// (a) Emoji statuses ("🟡", "✅"), parenthetical qualifiers ("ready (was blocked)"),
// and negated status rejection ("not completed").
// (b) Numeric task ID ordering (099 < 101 < 1000).
// (c) Case-insensitive "**status:** ready" rewrite preserving file mode atomically.
func TestTC196_05_StatusNormalizationNumericSortAndCaseInsensitiveWriter(t *testing.T) {
	// Part (a): Valid statuses including 🟡, ✅, and "ready (was blocked)".
	src := New(fixtureFS(map[string]string{
		"docs/tasks/active/001-yellow.md":     taskFile("001", "agent-builder", "🟡", "none"),
		"docs/tasks/completed/002-check.md":   taskFile("002", "agent-builder", "✅", "none"),
		"docs/tasks/backlog/003-unblocked.md": taskFile("003", "agent-builder", "ready (was blocked)", "002"),
	}), DefaultRoadmapPath, DefaultTaskDirs...)

	cands, err := src.Candidates()
	if err != nil {
		t.Fatalf("TC-196-05(a) Candidates() error = %v", err)
	}
	if len(cands) != 3 {
		t.Fatalf("TC-196-05(a) len(cands) = %d, want 3", len(cands))
	}
	if cands[0].Status != StatusActive {
		t.Fatalf("TC-196-05(a) 🟡 status = %q, want %q", cands[0].Status, StatusActive)
	}
	if cands[1].Status != StatusCompleted {
		t.Fatalf("TC-196-05(a) ✅ status = %q, want %q", cands[1].Status, StatusCompleted)
	}
	if cands[2].Status != StatusReady {
		t.Fatalf("TC-196-05(a) 'ready (was blocked)' status = %q, want %q", cands[2].Status, StatusReady)
	}

	nextTask, ok, err := src.Next()
	if err != nil || !ok || nextTask.ID != "003" {
		t.Fatalf("TC-196-05(a) Next() = (%+v, %v, %v), want ID 003", nextTask, ok, err)
	}

	// Negated phrase "not completed" must be rejected and never mapped to StatusCompleted.
	negSrc := New(fixtureFS(map[string]string{
		"docs/tasks/backlog/004-neg.md": taskFile("004", "agent-builder", "not completed", "none"),
	}), DefaultRoadmapPath, DefaultTaskDirs...)
	if _, err := negSrc.Candidates(); err == nil {
		t.Fatal("TC-196-05(a) Candidates() accepted 'not completed', want error")
	} else if !strings.Contains(err.Error(), "unrecognized status") {
		t.Fatalf("TC-196-05(a) error = %v, want unrecognized status", err)
	}

	// Part (b): Numeric ID sorting (099, 101, 1000).
	numSrc := New(fixtureFS(map[string]string{
		"docs/tasks/backlog/1000-thousand.md": taskFile("1000", "agent-builder", "ready", "none"),
		"docs/tasks/backlog/101-hundred.md":   taskFile("101", "agent-builder", "ready", "none"),
		"docs/tasks/backlog/099-ninety.md":    taskFile("099", "agent-builder", "ready", "none"),
	}), DefaultRoadmapPath, DefaultTaskDirs...)

	numCands, err := numSrc.Candidates()
	if err != nil {
		t.Fatalf("TC-196-05(b) Candidates() error = %v", err)
	}
	gotIDs := candidateIDs(numCands)
	wantIDs := []string{"099", "101", "1000"}
	if !reflect.DeepEqual(gotIDs, wantIDs) {
		t.Fatalf("TC-196-05(b) sorted IDs = %v, want %v", gotIDs, wantIDs)
	}

	// Confirm 101 is selected ahead of 1000 when 099 is active.
	numSrcActive99 := New(fixtureFS(map[string]string{
		"docs/tasks/backlog/1000-thousand.md": taskFile("1000", "agent-builder", "ready", "none"),
		"docs/tasks/backlog/101-hundred.md":   taskFile("101", "agent-builder", "ready", "none"),
		"docs/tasks/active/099-ninety.md":     taskFile("099", "agent-builder", "🟡", "none"),
	}), DefaultRoadmapPath, DefaultTaskDirs...)
	picked, ok, err := numSrcActive99.Next()
	if err != nil || !ok || picked.ID != "101" {
		t.Fatalf("TC-196-05(b) Next() = (%+v, %v, %v), want ID 101 before 1000", picked, ok, err)
	}

	// Part (c): Case-insensitive "**status:** ready" rewrite via atomic StatusWriter preserving 0600 mode.
	root := t.TempDir()
	roadmapFile := filepath.Join(root, filepath.FromSlash(DefaultRoadmapPath))
	if err := os.MkdirAll(filepath.Dir(roadmapFile), 0o755); err != nil {
		t.Fatalf("MkdirAll roadmap failed: %v", err)
	}
	if err := os.WriteFile(roadmapFile, []byte("# Roadmap\n"), 0o644); err != nil {
		t.Fatalf("WriteFile roadmap failed: %v", err)
	}
	backlogDir := filepath.Join(root, "docs", "tasks", "backlog")
	if err := os.MkdirAll(backlogDir, 0o755); err != nil {
		t.Fatalf("MkdirAll backlog failed: %v", err)
	}

	taskPath := filepath.Join(backlogDir, "001-lowercase-status.md")
	initialBody := "# Task 001: Lowercase status\n\n**Project:** agent-builder\n**status:** ready\n\n## Context\n- Dependencies: none\n"
	if err := os.WriteFile(taskPath, []byte(initialBody), 0o600); err != nil {
		t.Fatalf("WriteFile task failed: %v", err)
	}

	writer := NewStatusWriter(root, DefaultTaskDirs...)
	res, err := writer.WriteStatus("001", WritableStatusDone)
	if err != nil {
		t.Fatalf("TC-196-05(c) WriteStatus error = %v", err)
	}
	if !res.Changed || res.Path != taskPath {
		t.Fatalf("TC-196-05(c) StatusWriteResult = %+v, want Changed=true Path=%q", res, taskPath)
	}

	info, err := os.Stat(taskPath)
	if err != nil {
		t.Fatalf("Stat failed: %v", err)
	}
	if info.Mode().Perm() != 0o600 {
		t.Fatalf("TC-196-05(c) file permissions = %04o, want 0600", info.Mode().Perm())
	}

	updatedBytes, err := os.ReadFile(taskPath)
	if err != nil {
		t.Fatalf("ReadFile failed: %v", err)
	}
	if !strings.Contains(string(updatedBytes), "**Status:** done\n") {
		t.Fatalf("TC-196-05(c) updated body missing '**Status:** done':\n%s", string(updatedBytes))
	}

	entries, err := os.ReadDir(backlogDir)
	if err != nil {
		t.Fatalf("ReadDir failed: %v", err)
	}
	if len(entries) != 1 {
		t.Fatalf("TC-196-05(c) expected no leftover temp files, got %d entries", len(entries))
	}

	diskCands, err := NewMarkdownSource(root).Candidates()
	if err != nil {
		t.Fatalf("TC-196-05(c) NewMarkdownSource.Candidates() error = %v", err)
	}
	if len(diskCands) != 1 || diskCands[0].Status != StatusCompleted {
		t.Fatalf("TC-196-05(c) parsed candidate after rewrite = %+v, want StatusCompleted", diskCands)
	}
}
