package tasksource

import (
	"fmt"
	"os"
	"path/filepath"
	"sync"
	"sync/atomic"
	"testing"
)

// TestTC196_06_ConcurrentWriteStatusAndCandidatesNeverObserveTornReads tests TC-196-06:
// A writer goroutine toggling WriteStatus("001", ...) 200 times concurrently with
// 4 reader goroutines calling Source.Candidates() continuously never exposes a
// truncated or missing task file ("missing task heading" or "missing status").
func TestTC196_06_ConcurrentWriteStatusAndCandidatesNeverObserveTornReads(t *testing.T) {
	root := t.TempDir()
	roadmapPath := filepath.Join(root, filepath.FromSlash(DefaultRoadmapPath))
	if err := os.MkdirAll(filepath.Dir(roadmapPath), 0o755); err != nil {
		t.Fatalf("MkdirAll roadmap failed: %v", err)
	}
	if err := os.WriteFile(roadmapPath, []byte("# Roadmap\n"), 0o644); err != nil {
		t.Fatalf("WriteFile roadmap failed: %v", err)
	}

	backlogDir := filepath.Join(root, "docs", "tasks", "backlog")
	if err := os.MkdirAll(backlogDir, 0o755); err != nil {
		t.Fatalf("MkdirAll backlog failed: %v", err)
	}

	taskPath := filepath.Join(backlogDir, "001-atomic.md")
	if err := os.WriteFile(taskPath, []byte(taskFile("001", "agent-builder", "ready", "none")), 0o600); err != nil {
		t.Fatalf("WriteFile task failed: %v", err)
	}

	writer := NewStatusWriter(root, DefaultTaskDirs...)
	source := NewMarkdownSource(root)

	var stopReaders atomic.Bool
	errCh := make(chan error, 16)
	var readersWG sync.WaitGroup

	for r := 0; r < 4; r++ {
		readersWG.Add(1)
		go func(readerID int) {
			defer readersWG.Done()
			for !stopReaders.Load() {
				cands, err := source.Candidates()
				if err != nil {
					select {
					case errCh <- fmt.Errorf("reader %d Candidates() failed: %w", readerID, err):
					default:
					}
					return
				}
				if len(cands) != 1 || cands[0].Task.ID != "001" {
					select {
					case errCh <- fmt.Errorf("reader %d unexpected candidates: %+v", readerID, cands):
					default:
					}
					return
				}
			}
		}(r)
	}

	statuses := []WritableStatus{
		WritableStatusBlocked,
		WritableStatusNeedsHuman,
		WritableStatusDone,
	}
	for i := 0; i < 200; i++ {
		target := statuses[i%len(statuses)]
		if _, err := writer.WriteStatus("001", target); err != nil {
			stopReaders.Store(true)
			readersWG.Wait()
			t.Fatalf("TC-196-06 WriteStatus iteration %d failed: %v", i, err)
		}
	}

	stopReaders.Store(true)
	readersWG.Wait()
	close(errCh)

	for err := range errCh {
		t.Fatalf("TC-196-06 concurrent torn read detected: %v", err)
	}
}
